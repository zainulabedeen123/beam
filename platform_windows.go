//go:build windows

package main

import (
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

const exeName = "beam.exe"

func installSupported() bool { return true }
func installDir() string    { return filepath.Join(os.Getenv("LOCALAPPDATA"), "Beam") }
func resourceDir() string   { return installDir() }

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
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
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

func firewallOK(exe string) bool {
	c := exec.Command("netsh", "advfirewall", "firewall", "show", "rule", "name=Beam", "verbose")
	hide(c)
	out, _ := c.Output()
	return strings.Contains(strings.ToLower(string(out)), strings.ToLower(exe))
}

// ensureFirewall adds an inbound allow rule for Beam (local subnet only). This needs
// admin rights once, so Windows shows a UAC prompt.
func ensureFirewall(exe string) bool {
	if firewallOK(exe) {
		return true
	}
	cmdFile := filepath.Join(os.TempDir(), "beam-firewall.cmd")
	content := "@echo off\r\n" +
		"netsh advfirewall firewall delete rule name=\"Beam\" >nul 2>&1\r\n" +
		"netsh advfirewall firewall add rule name=\"Beam\" dir=in action=allow program=\"" + exe + "\" enable=yes profile=any remoteip=localsubnet >nul\r\n"
	if err := os.WriteFile(cmdFile, []byte(content), 0644); err != nil {
		return false
	}
	defer os.Remove(cmdFile)
	err := runPS("try { Start-Process -FilePath " + psq(cmdFile) + " -Verb RunAs -WindowStyle Hidden -Wait; exit 0 } catch { exit 1 }")
	if err != nil {
		log.Printf("firewall: %v", err)
	}
	return firewallOK(exe)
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
$w = New-Object -ComObject WScript.Shell
$s = $w.CreateShortcut((Join-Path ([Environment]::GetFolderPath('Programs')) 'Beam.lnk'))
$s.TargetPath = ` + psq(exe) + `; $s.Arguments = 'open'; $s.WorkingDirectory = ` + psq(dir) + `; $s.IconLocation = ` + psq(iconFor(exe)) + `; $s.Description = 'Beam - send files between your computers'; $s.Save()`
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
		openURL(uiURL())
	}
	msg := "Beam now runs in the background and starts automatically when you log in.\n\n" +
		"Send files: right-click > Send to > Beam - <computer>, or drag them into the Beam window (Start menu > Beam)."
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
