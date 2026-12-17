//go:build windows

package main

import (
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const exeName = "beam.exe"

func installSupported() bool { return true }

// programFilesDir is where the Windows installer (BeamSetup) puts Beam.
func programFilesDir() string { return filepath.Join(os.Getenv("ProgramFiles"), "Beam") }

// userInstallDir is where "beam install" (invite command, portable exe) puts Beam.
func userInstallDir() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), "Beam") }

func installDir() string {
	if exists(filepath.Join(programFilesDir(), exeName)) {
		return programFilesDir()
	}
	return userInstallDir()
}
func resourceDir() string { return installDir() }

func hide(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

func defaultName() string {
	h, _ := os.Hostname()
	if h == "" {
		h = "Windows PC"
	}
	return h
}

func psq(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func runPS(script string) error {
	_, err := runPSOut(script)
	return err
}

// psErrRe finds the error text in PowerShell's CLIXML stderr.
var psErrRe = regexp.MustCompile(`<S S="Error">([^<]*)</S>`)

// psClean turns PowerShell's CLIXML error output into plain text.
func psClean(out string) string {
	if !strings.Contains(out, "#< CLIXML") {
		return strings.TrimSpace(out)
	}
	var parts []string
	for _, m := range psErrRe.FindAllStringSubmatch(out, -1) {
		s := strings.NewReplacer("_x000D_", "", "_x000A_", " ", "&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", `"`, "&apos;", "'").Replace(m[1])
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// runPSOut runs a PowerShell script. A command that fails stops the script with an
// error, unless it says -ErrorAction SilentlyContinue (an expected, harmless failure
// such as deleting a file that is already gone); otherwise the script succeeds.
func runPSOut(script string) (string, error) {
	script = "$ProgressPreference = 'SilentlyContinue'\n$ErrorActionPreference = 'Stop'\n" + script + "\nexit 0\n"
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		b[2*i], b[2*i+1] = byte(v), byte(v>>8)
	}
	c := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-WindowStyle", "Hidden", "-EncodedCommand", base64.StdEncoding.EncodeToString(b))
	hide(c)
	out, err := c.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%v: %s", err, psClean(string(out)))
	}
	return string(out), nil
}

func notify(title, msg string) {
	script := `[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] > $null
$x = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)
$t = $x.GetElementsByTagName('text')
$t.Item(0).AppendChild($x.CreateTextNode(` + psq(title) + `)) > $null
$t.Item(1).AppendChild($x.CreateTextNode(` + psq(msg) + `)) > $null
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe').Show([Windows.UI.Notifications.ToastNotification]::new($x))`
	go runPS(script)
}

func openURL(u string) { exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start() }

func openFolder(p string) { exec.Command("explorer.exe", p).Start() }

func revealPath(p string) {
	c := exec.Command("explorer.exe")
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + p + `"`}
	c.Start()
}

func messageBox(title, msg string, flags uintptr) {
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(msg)
	syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW").Call(0,
		uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), flags|0x00010000)
}

func showError(msg string) {
	fmt.Fprintln(os.Stderr, "beam:", msg)
	messageBox("Beam", msg, 0x10)
}

func showInfo(title, msg string) {
	fmt.Println(title + "\n" + msg)
	messageBox(title, msg, 0x40)
}

func startDetached(exe string) error {
	c := exec.Command(exe, "run")
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000008 | 0x00000200} // DETACHED_PROCESS | NEW_PROCESS_GROUP
	if err := c.Start(); err != nil {
		return err
	}
	return c.Process.Release()
}

func platformPreInstall() {}

// ---- Windows Firewall ----
//
// Beam needs one inbound "allow" rule for beam.exe, covering every network type
// (home Wi-Fi is often marked "Public"), the local network and Tailscale
// (100.64.0.0/10). If someone ever clicked "Cancel" on Windows' "allow this app"
// prompt, Windows adds "block" rules that win over any allow rule; those must go.

// firewallCheck reports whether the firewall lets other computers reach beam.exe.
func firewallCheck(exe string) (bool, string) {
	out, err := runPSOut(`$exe = ` + psq(exe) + `
$rules = @(Get-NetFirewallApplicationFilter -Program $exe -ErrorAction SilentlyContinue | Get-NetFirewallRule -ErrorAction SilentlyContinue | Where-Object { $_.Enabled -eq 'True' -and $_.Direction -eq 'Inbound' })
$allow = @($rules | Where-Object { $_.Action -eq 'Allow' })
$block = @($rules | Where-Object { $_.Action -eq 'Block' }).Count
$ts = 0
foreach ($r in $allow) { $ra = @(($r | Get-NetFirewallAddressFilter).RemoteAddress) -join ','; if ($ra -match 'Any' -or $ra -match '100\.64\.0\.0') { $ts = 1 } }
"BEAMFW {0} {1} {2}" -f $allow.Count, $block, $ts`)
	if err != nil {
		return true, "" // can't tell; don't nag
	}
	var allow, block, ts int
	if i := strings.Index(out, "BEAMFW "); i >= 0 {
		fmt.Sscanf(out[i+7:], "%d %d %d", &allow, &block, &ts)
	} else {
		return true, ""
	}
	switch {
	case block > 0:
		return false, "Windows Firewall is blocking Beam, so your other computers can't reach this one."
	case allow == 0:
		return false, "Windows Firewall has no rule for Beam yet, so your other computers can't reach this one."
	case ts == 0:
		return false, "The firewall rule for Beam doesn't cover Tailscale connections yet."
	}
	return true, ""
}

// firewallSetup creates the rule and removes blocking ones. Needs admin rights:
// it runs from the installer, or elevated when you click "Fix" in the window.
func firewallSetup() error {
	exe := selfPath()
	run := func(args ...string) error {
		c := exec.Command("netsh", args...)
		hide(c)
		out, err := c.CombinedOutput()
		if err != nil {
			return fmt.Errorf("netsh %s: %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	run("advfirewall", "firewall", "delete", "rule", "name=Beam")
	if err := run("advfirewall", "firewall", "add", "rule", "name=Beam", "dir=in", "action=allow",
		"program="+exe, "enable=yes", "profile=any", "remoteip=localsubnet,100.64.0.0/10",
		"description=Lets your other computers send files to Beam (local network and Tailscale)"); err != nil {
		return err
	}
	runPS(`Get-NetFirewallApplicationFilter -Program ` + psq(exe) + ` -ErrorAction SilentlyContinue | Get-NetFirewallRule -ErrorAction SilentlyContinue | Where-Object { $_.Action -eq 'Block' } | Remove-NetFirewallRule -ErrorAction SilentlyContinue`)
	return nil
}

// elevateFirewallSetup runs "beam.exe firewall-setup" with admin rights (one UAC prompt).
func elevateFirewallSetup(exe string) {
	err := runPS("try { Start-Process -FilePath " + psq(exe) + " -ArgumentList 'firewall-setup' -Verb RunAs -WindowStyle Hidden -Wait; exit 0 } catch { exit 1 }")
	if err != nil {
		log.Printf("firewall: %v", err)
	}
}

// ensureFirewall makes sure the rule is in place, asking for admin rights only if needed.
func ensureFirewall(exe string) bool {
	if ok, _ := firewallCheck(exe); ok {
		return true
	}
	elevateFirewallSetup(exe)
	ok, _ := firewallCheck(exe)
	return ok
}

func (a *Agent) firewallWatch() {
	for {
		ok, problem := firewallCheck(selfPath())
		a.mu.Lock()
		fixing := a.fw != nil && a.fw.Fixing
		a.fw = &FWState{OK: ok, Problem: problem, Fixing: fixing}
		a.mu.Unlock()
		if !ok {
			log.Printf("firewall: %s", problem)
		}
		select {
		case <-time.After(10 * time.Minute):
		case <-a.quit:
			return
		}
	}
}

func (a *Agent) fixFirewall() {
	a.mu.Lock()
	if a.fw == nil {
		a.fw = &FWState{}
	}
	a.fw.Fixing = true
	a.mu.Unlock()
	exe := selfPath()
	elevateFirewallSetup(exe)
	ok, problem := firewallCheck(exe)
	a.mu.Lock()
	a.fw = &FWState{OK: ok, Problem: problem}
	a.mu.Unlock()
}

// iconFor returns the icon location for shortcuts: beam.ico next to the exe
// (shipped by the installer) or the exe itself.
func iconFor(exe string) string {
	ico := filepath.Join(filepath.Dir(exe), "beam.ico")
	if _, err := os.Stat(ico); err == nil {
		return ico + ",0"
	}
	return exe + ",0"
}

func platformInstall(quiet bool) (string, error) {
	exe, err := installFiles()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(exe)
	script := `Set-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name 'Beam' -Value ('"' + ` + psq(exe) + ` + '" run')
`
	userLnk := `(Join-Path ([Environment]::GetFolderPath('Programs')) 'Beam.lnk')`
	if samePath(dir, programFilesDir()) {
		// The installer made the Start menu entry; remove one left by an older per-user install.
		script += `Remove-Item -Force -ErrorAction SilentlyContinue ` + userLnk
	} else {
		script += `$w = New-Object -ComObject WScript.Shell
$s = $w.CreateShortcut(` + userLnk + `)
$s.TargetPath = ` + psq(exe) + `; $s.Arguments = 'open'; $s.WorkingDirectory = ` + psq(dir) + `; $s.IconLocation = ` + psq(iconFor(exe)) + `; $s.Description = 'Beam - send files between your computers'; $s.Save()`
	}
	if err := runPS(script); err != nil {
		return "", fmt.Errorf("could not set up autostart: %v", err)
	}
	fw := ensureFirewall(exe)
	if err := startDetached(exe); err != nil {
		return "", err
	}
	if !waitRunning(10 * 1e9) {
		return "", fmt.Errorf("Beam was installed but did not start; see %s", filepath.Join(homeDir(), "beam.log"))
	}
	if !quiet {
		openUI()
	}
	msg := "Beam now runs in the background (look for its icon next to the clock) and starts automatically when you log in.\n\n" +
		"Send files: drag them into the Beam window, or right-click > Send to > Beam - <computer>."
	if !fw {
		msg += "\n\nThe firewall rule wasn't added. If Windows asks whether Beam may use the network, click Allow."
	}
	return msg, nil
}

func platformUninstall() (string, error) {
	script := `Remove-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name 'Beam' -ErrorAction SilentlyContinue
Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path ([Environment]::GetFolderPath('Programs')) 'Beam.lnk')
Get-ChildItem -LiteralPath ([Environment]::GetFolderPath('SendTo')) -Filter 'Beam - *.lnk' -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue`
	if err := runPS(script); err != nil {
		return "", err
	}
	fw := exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name=Beam") // works only if elevated; harmless otherwise
	hide(fw)
	fw.Run()
	return "Autostart and shortcuts removed. You can delete " + installDir() + " and " + homeDir() + ".", nil
}

var badFileChars = strings.NewReplacer(`\`, "_", "/", "_", ":", "_", "*", "_", "?", "_", `"`, "_", "<", "_", ">", "_", "|", "_")

// updateSendTo maintains one "Send to" entry per paired computer.
func updateSendTo(exe string, peers []PeerRec) {
	var b strings.Builder
	b.WriteString("$d = [Environment]::GetFolderPath('SendTo')\n")
	b.WriteString("Get-ChildItem -LiteralPath $d -Filter 'Beam - *.lnk' -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue\n")
	b.WriteString("$w = New-Object -ComObject WScript.Shell\n")
	used := map[string]int{}
	for _, p := range peers {
		name := strings.TrimSpace(badFileChars.Replace(p.Name))
		if name == "" {
			name = p.ID[:8]
		}
		used[strings.ToLower(name)]++
		if n := used[strings.ToLower(name)]; n > 1 {
			name = fmt.Sprintf("%s %d", name, n)
		}
		fmt.Fprintf(&b, "$s = $w.CreateShortcut((Join-Path $d %s)); $s.TargetPath = %s; $s.Arguments = %s; $s.IconLocation = %s; $s.Description = %s; $s.Save()\n",
			psq("Beam - "+name+".lnk"), psq(exe), psq("send --to "+p.ID), psq(iconFor(exe)), psq("Send to "+p.Name+" with Beam"))
	}
	if err := runPS(b.String()); err != nil {
		log.Printf("send-to shortcuts: %v", err)
	}
}
