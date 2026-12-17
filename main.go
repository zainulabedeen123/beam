package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// version is a var so test builds can pretend to be older or newer (-ldflags -X main.version=...).
var version = "1.4.0"

const defaultPort = 47800

func envInt(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

var (
	httpPort = envInt("BEAM_PORT", defaultPort)
	discPort = envInt("BEAM_DISC_PORT", 47801)
	bindAddr = os.Getenv("BEAM_BIND") // empty = all interfaces
)

func uiURL() string { return fmt.Sprintf("http://127.0.0.1:%d/", httpPort) }

func main() {
	var args []string
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-psn_") { // added by old macOS Finder launches
			continue
		}
		args = append(args, a)
	}
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	var err error
	switch cmd {
	case "":
		err = cmdDefault()
	case "run":
		waitForOldProcess() // right after an update: let the old version exit first
		if supervised() {
			err = superviseAgent()
		} else {
			err = runAgent(false)
		}
	case "open", "ui":
		if err = ensureRunning(); err == nil {
			openUI()
		}
	case "window":
		// The native window (Windows). Started by the agent / Start menu; one at a time.
		if err = ensureRunning(); err == nil {
			err = runWindow()
		}
	case "firewall-setup":
		// Run with admin rights by the installer or by "Fix" in the window.
		err = firewallSetup()
	case "send":
		err = cmdSend(args[1:])
	case "text":
		err = cmdText(args[1:])
	case "install":
		err = cmdInstall(args[1:])
	case "uninstall":
		err = doUninstall(hasFlag(args[1:], "--quiet"))
	case "status":
		err = cmdStatus()
	case "version", "--version":
		fmt.Println("beam", version)
	case "help", "-h", "--help":
		usage()
	default:
		// Files dropped onto beam.exe / its shortcut arrive as plain arguments.
		if allExist(args) {
			err = sendFiles("", args)
		} else {
			usage()
			os.Exit(2)
		}
	}
	if err != nil {
		if os.Getenv("BEAM_CHILD") != "" {
			// The supervisor restarts us; a message box would just pile up.
			setupLogging()
			log.Printf("agent stopped with an error: %v", err)
		} else {
			showError(err.Error())
		}
		os.Exit(1)
	}
}

// supervised: on Windows the autostart entry runs a small supervisor that keeps the
// agent running (macOS's launchd already does this). BEAM_NO_SUPERVISOR turns it off.
func supervised() bool {
	return runtime.GOOS == "windows" && os.Getenv("BEAM_CHILD") == "" && os.Getenv("BEAM_NO_SUPERVISOR") == ""
}

// superviseAgent runs the agent as a child process and starts it again if it stops
// unexpectedly. It ends when the agent quits normally (Quit Beam, an update).
func superviseAgent() error {
	if agentRunning() {
		return nil
	}
	setupLogging()
	backoff := time.Second
	for {
		c := exec.Command(selfPath(), "run")
		c.Env = append(os.Environ(), "BEAM_CHILD=1")
		hide(c)
		started := time.Now()
		if err := c.Start(); err != nil {
			return fmt.Errorf("could not start Beam: %v", err)
		}
		err := c.Wait()
		if err == nil {
			return nil // quit on purpose
		}
		if agentRunning() {
			return nil // another copy took over
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		log.Printf("agent stopped unexpectedly (%v); restarting in %v", err, backoff)
		time.Sleep(backoff)
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func usage() {
	fmt.Print(`Beam ` + version + ` - instant file transfer between your own computers

  beam                       first run: install; afterwards: open the Beam window
  beam install [--quiet]     install and start automatically at login
  beam send [--to DEVICE] FILE...
                             send files/folders (DEVICE = name or id; leave out
                             to use the only other device that is online)
  beam text [--to DEVICE] TEXT
                             send text or a link (lands on the other clipboard)
  beam status                show this device and the devices it can see
  beam open                  open the Beam window
  beam run                   run in the foreground (what autostart runs)
  beam uninstall             remove autostart and shortcuts
`)
}

func allExist(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			return false
		}
	}
	return true
}

func cmdDefault() error {
	if agentRunning() {
		openUI()
		return nil
	}
	if installSupported() && !isInstalled() {
		return doInstall("", "", false)
	}
	return runAgent(true)
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

// cmdInstall: beam install [--key CODE] [--seed HOST:PORT] [--quiet]
// --quiet (used by the Windows installer) skips the final message and the window.
func cmdInstall(args []string) error {
	var key, seed string
	quiet := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--quiet":
			quiet = true
		case "--key":
			if i+1 < len(args) {
				key = args[i+1]
				i++
			}
		case "--seed":
			if i+1 < len(args) {
				seed = args[i+1]
				i++
			}
		}
	}
	return doInstall(key, seed, quiet)
}

func cmdSend(args []string) error {
	peer := ""
	var paths []string
	for i := 0; i < len(args); i++ {
		if (args[i] == "--to" || args[i] == "-t") && i+1 < len(args) {
			peer = args[i+1]
			i++
			continue
		}
		paths = append(paths, args[i])
	}
	if len(paths) == 0 {
		return errors.New("nothing to send: give one or more files or folders")
	}
	return sendFiles(peer, paths)
}

// cmdText: beam text [--to DEVICE] TEXT...   (no TEXT: read it from standard input)
func cmdText(args []string) error {
	peer := ""
	var words []string
	for i := 0; i < len(args); i++ {
		if (args[i] == "--to" || args[i] == "-t") && i+1 < len(args) {
			peer = args[i+1]
			i++
			continue
		}
		words = append(words, args[i])
	}
	text := strings.Join(words, " ")
	if len(words) == 0 {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, maxText+1))
		if err != nil {
			return err
		}
		text = strings.TrimRight(string(b), "\r\n")
	}
	if err := ensureRunning(); err != nil {
		return err
	}
	var out TextMsg
	if err := localCall("POST", "/api/local/text", map[string]any{"peer": peer, "text": text}, &out); err != nil {
		return err
	}
	fmt.Println("sent to", out.PeerName)
	return nil
}

func sendFiles(peer string, paths []string) error {
	abs := make([]string, 0, len(paths))
	for _, p := range paths {
		a, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		abs = append(abs, a)
	}
	if err := ensureRunning(); err != nil {
		return err
	}
	var out struct {
		ID string `json:"id"`
	}
	return localCall("POST", "/api/local/send", map[string]any{"peer": peer, "paths": abs, "notify": true}, &out)
}

func cmdStatus() error {
	var st struct {
		Me struct {
			Name string   `json:"name"`
			Code string   `json:"code"`
			IPs  []string `json:"ips"`
			Dir  string   `json:"download_dir"`
		} `json:"me"`
		Peers []PeerView `json:"peers"`
	}
	if err := localCall("GET", "/api/local/state", nil, &st); err != nil {
		return fmt.Errorf("Beam is not running (%v)", err)
	}
	fmt.Printf("This device: %s  (%s)\nPairing code: %s\nReceived files go to: %s\n\n", st.Me.Name, strings.Join(st.Me.IPs, ", "), st.Me.Code, st.Me.Dir)
	if len(st.Peers) == 0 {
		fmt.Println("No other devices yet.")
	}
	for _, p := range st.Peers {
		state := "offline"
		if p.Online {
			state = "online  " + p.Addr
		}
		if !p.Paired {
			state += "  (not paired)"
		}
		fmt.Printf("  %-28s %-8s %s\n", p.Name, p.ID[:8], state)
	}
	return nil
}

// ---- talking to the local agent ----

var localClient = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{}}

func localCall(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", httpPort, path), body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Beam-Local", "1")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := localClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(data))
		if msg == "" {
			msg = resp.Status
		}
		return errors.New(msg)
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func agentRunning() bool {
	c := &http.Client{Timeout: 800 * time.Millisecond, Transport: &http.Transport{}}
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/api/local/ping", httpPort), nil)
	req.Header.Set("X-Beam-Local", "1")
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

func waitRunning(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if agentRunning() {
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}

func stopAgent() {
	localCall("POST", "/api/local/quit", map[string]any{}, nil)
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) && agentRunning() {
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond) // let the OS release the executable
}

func ensureRunning() error {
	if agentRunning() {
		return nil
	}
	exe := filepath.Join(installDir(), exeName)
	if _, err := os.Stat(exe); err != nil || !installSupported() {
		exe = selfPath()
	}
	if err := startDetached(exe); err != nil {
		return fmt.Errorf("could not start Beam: %v", err)
	}
	if !waitRunning(8 * time.Second) {
		return errors.New("Beam did not start (see beam.log in " + homeDir() + ")")
	}
	return nil
}
