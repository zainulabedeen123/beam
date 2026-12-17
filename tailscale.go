package main

import (
	"bufio"
	"context"
	"encoding/json"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Tailscale support. Many Wi-Fi networks (apartment buildings, offices, hotels,
// "guest" networks, some mesh systems) block devices from talking to each other.
// Tailscale gives every computer a private 100.x.y.z address that works through
// such networks and across the internet. Beam finds your computers through it
// automatically: it asks the local Tailscale client for its peers and says hello
// to each of them on Beam's port.

type TSState struct {
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	State     string `json:"state"` // Tailscale's BackendState: Running, NeedsLogin, Stopped, ...
	IP        string `json:"ip"`
	Peers     int    `json:"peers"` // online devices in the tailnet
	Busy      string `json:"busy"`  // "installing" / "signing in" while an action runs
}

var tsCGNAT = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

func isTailscaleIP(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && tsCGNAT.Contains(ip.To4())
}

func tailscaleCLI() string {
	var cands []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
			if d := os.Getenv(env); d != "" {
				cands = append(cands, filepath.Join(d, "Tailscale", "tailscale.exe"))
			}
		}
	case "darwin":
		cands = []string{"/Applications/Tailscale.app/Contents/MacOS/Tailscale", "/usr/local/bin/tailscale", "/opt/homebrew/bin/tailscale"}
	}
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p
	}
	return ""
}

func tailscaleAppInstalled() bool {
	switch runtime.GOOS {
	case "windows":
		_, err := os.Stat(filepath.Join(os.Getenv("ProgramFiles"), "Tailscale", "tailscale-ipn.exe"))
		return err == nil
	case "darwin":
		_, err := os.Stat("/Applications/Tailscale.app")
		return err == nil
	}
	return false
}

// tailscaleInterfaceIP returns this machine's Tailscale address, if any interface has one.
func tailscaleInterfaceIP() string {
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, ad := range addrs {
			if n, ok := ad.(*net.IPNet); ok && n.IP.To4() != nil && tsCGNAT.Contains(n.IP.To4()) {
				return n.IP.To4().String()
			}
		}
	}
	return ""
}

type tsStatusJSON struct {
	BackendState string
	Self         struct {
		TailscaleIPs []string
	}
	Peer map[string]struct {
		HostName     string
		OS           string
		TailscaleIPs []string
		Online       bool
	}
}

// readTailscale returns the Tailscale state and the IPv4 addresses of online peers.
func readTailscale() (TSState, []string) {
	st := TSState{}
	cli := tailscaleCLI()
	st.Installed = cli != "" || tailscaleAppInstalled()
	if ip := tailscaleInterfaceIP(); ip != "" {
		st.Installed, st.Running, st.IP, st.State = true, true, ip, "Running"
	}
	if cli == "" {
		return st, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, cli, "status", "--json")
	hide(c)
	out, err := c.Output()
	if len(out) == 0 {
		if err != nil && st.State == "" {
			st.State = "Stopped"
		}
		return st, nil
	}
	var js tsStatusJSON
	if json.Unmarshal(out, &js) != nil {
		return st, nil
	}
	st.State = js.BackendState
	st.Running = js.BackendState == "Running"
	for _, ip := range js.Self.TailscaleIPs {
		if isTailscaleIP(ip) {
			st.IP = ip
		}
	}
	var peers []string
	for _, p := range js.Peer {
		if !p.Online {
			continue
		}
		for _, ip := range p.TailscaleIPs {
			if isTailscaleIP(ip) {
				peers = append(peers, ip)
				st.Peers++
				break
			}
		}
	}
	return st, peers
}

// tailscaleLoop keeps the Tailscale state fresh and says hello to every online
// Tailscale peer, which is how Beam finds computers on networks that block LAN traffic.
func (a *Agent) tailscaleLoop() {
	if os.Getenv("BEAM_NO_TAILSCALE") != "" {
		return
	}
	for {
		st, peers := readTailscale()
		a.mu.Lock()
		st.Busy = a.ts.Busy
		changed := a.ts.Running != st.Running || a.ts.IP != st.IP
		a.ts = st
		a.mu.Unlock()
		if changed {
			log.Printf("tailscale: state=%s ip=%s peers=%d", st.State, st.IP, st.Peers)
		}
		for _, ip := range peers {
			go a.hello(ip, defaultPort)
		}
		wait := 8 * time.Second
		if !st.Running {
			wait = 15 * time.Second
		}
		select {
		case <-time.After(wait):
		case <-a.tsKick:
		case <-a.quit:
			return
		}
	}
}

func (a *Agent) setTSBusy(s string) {
	a.mu.Lock()
	a.ts.Busy = s
	a.mu.Unlock()
	select {
	case a.tsKick <- struct{}{}:
	default:
	}
}

const tailscaleDownload = "https://tailscale.com/download"

// tsInstall installs Tailscale. On Windows it uses winget (Windows asks for
// permission once); anywhere else, or if that fails, it opens the download page.
func (a *Agent) tsInstall() {
	a.setTSBusy("installing")
	defer a.setTSBusy("")
	if runtime.GOOS == "windows" {
		if wg, err := exec.LookPath("winget"); err == nil {
			c := exec.Command(wg, "install", "--id", "Tailscale.Tailscale", "-e", "--silent",
				"--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity")
			hide(c)
			out, err := c.CombinedOutput()
			if err == nil || tailscaleCLI() != "" {
				log.Printf("tailscale installed with winget")
				// Start the Tailscale app so it can sign in.
				if gui := filepath.Join(os.Getenv("ProgramFiles"), "Tailscale", "tailscale-ipn.exe"); exists(gui) {
					exec.Command(gui).Start()
				}
				time.Sleep(3 * time.Second)
				a.tsLogin()
				return
			}
			log.Printf("winget install tailscale: %v %s", err, strings.TrimSpace(string(out)))
		}
	}
	openURL(tailscaleDownload)
}

var loginURLRe = regexp.MustCompile(`https://login\.tailscale\.com/\S+`)

// tsLogin starts Tailscale's sign-in and opens the sign-in page in the browser.
func (a *Agent) tsLogin() {
	a.setTSBusy("signing in")
	defer a.setTSBusy("")
	cli := tailscaleCLI()
	if cli == "" {
		openTailscaleApp()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, cli, "up")
	hide(c)
	pr, err := c.StdoutPipe()
	if err != nil {
		openTailscaleApp()
		return
	}
	c.Stderr = c.Stdout
	if err := c.Start(); err != nil {
		openTailscaleApp()
		return
	}
	opened := make(chan bool, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		sent := false
		for sc.Scan() {
			if m := loginURLRe.FindString(sc.Text()); m != "" && !sent {
				sent = true
				openURL(m)
				opened <- true
			}
		}
	}()
	select {
	case <-opened:
	case <-time.After(20 * time.Second):
		if st, _ := readTailscale(); !st.Running {
			openTailscaleApp()
		}
	}
	c.Wait()
}

func openTailscaleApp() {
	switch runtime.GOOS {
	case "windows":
		if gui := filepath.Join(os.Getenv("ProgramFiles"), "Tailscale", "tailscale-ipn.exe"); exists(gui) {
			exec.Command(gui).Start()
			return
		}
	case "darwin":
		if exec.Command("open", "-a", "Tailscale").Run() == nil {
			return
		}
	}
	openURL(tailscaleDownload)
}
