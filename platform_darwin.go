//go:build darwin

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const exeName = "beam"
const launchLabel = "local.beam.agent"

func installSupported() bool { return true }
func appDir() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Applications", "Beam.app")
}
func installDir() string  { return filepath.Join(appDir(), "Contents", "MacOS") }
func resourceDir() string { return filepath.Join(appDir(), "Contents", "Resources") }
func plistPath() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Library", "LaunchAgents", launchLabel+".plist")
}

func defaultName() string {
	if out, err := exec.Command("scutil", "--get", "ComputerName").Output(); err == nil {
		if s := strings.TrimSpace(string(out)); s != "" {
			return s
		}
	}
	h, _ := os.Hostname()
	return strings.TrimSuffix(h, ".local")
}

func notify(title, msg string) {
	go exec.Command("osascript", "-e", "on run argv", "-e",
		"display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", title, msg).Run()
}

func openURL(u string)     { exec.Command("open", u).Start() }
func openFolder(p string)  { exec.Command("open", p).Start() }
func revealPath(p string)  { exec.Command("open", "-R", p).Start() }
func showError(msg string) { fmt.Fprintln(os.Stderr, "beam:", msg) }
func showInfo(t, m string) { fmt.Println(t + "\n" + m) }

func startDetached(exe string) error {
	c := exec.Command(exe, "run")
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	return c.Process.Release()
}

func updateSendTo(exe string, peers []PeerRec) {}

func platformPreInstall() {
	if _, err := os.Stat(plistPath()); err == nil {
		exec.Command("launchctl", "unload", plistPath()).Run()
	}
}

const infoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>local.beam.agent</string>
<key>CFBundleName</key><string>Beam</string>
<key>CFBundleDisplayName</key><string>Beam</string>
<key>CFBundleExecutable</key><string>beam</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>%s</string>
<key>CFBundleVersion</key><string>%s</string>
<key>LSUIElement</key><true/>
<key>NSLocalNetworkUsageDescription</key><string>Beam finds your other computers on the local network so you can send them files.</string>
</dict></plist>
`

const agentPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>run</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ProcessType</key><string>Interactive</string>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`

func platformInstall(quiet bool) (string, error) {
	exe, err := installFiles()
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(appDir(), "Contents", "Info.plist"), []byte(fmt.Sprintf(infoPlist, version, version)), 0644); err != nil {
		return "", err
	}
	// Ad-hoc sign the bundle so macOS ties the Local Network permission to "Beam".
	if out, err := exec.Command("codesign", "--force", "--deep", "-s", "-", appDir()).CombinedOutput(); err != nil {
		log.Printf("codesign: %v %s", err, out)
	}
	os.MkdirAll(filepath.Dir(plistPath()), 0755)
	os.MkdirAll(homeDir(), 0700)
	pl := fmt.Sprintf(agentPlist, launchLabel, exe, filepath.Join(homeDir(), "launchd.log"))
	if err := os.WriteFile(plistPath(), []byte(pl), 0644); err != nil {
		return "", err
	}
	if out, err := exec.Command("launchctl", "load", "-w", plistPath()).CombinedOutput(); err != nil {
		return "", fmt.Errorf("launchctl: %v %s", err, out)
	}
	// Convenience: `beam` on the command line, if /usr/local/bin is writable.
	if fi, err := os.Stat("/usr/local/bin"); err == nil && fi.IsDir() {
		os.Remove("/usr/local/bin/beam")
		os.Symlink(exe, "/usr/local/bin/beam")
	}
	if !waitRunning(10 * time.Second) {
		return "", fmt.Errorf("Beam was installed but did not start; see %s", filepath.Join(homeDir(), "beam.log"))
	}
	if !quiet {
		openURL(uiURL())
	}
	return "Beam now runs in the background and starts at login.\n" +
		"If macOS asks whether Beam may find devices on your local network, click Allow.\n" +
		"Open the Beam window any time from ~/Applications/Beam.app.", nil
}

func platformUninstall() (string, error) {
	os.Remove(plistPath())
	if l, err := os.Readlink("/usr/local/bin/beam"); err == nil && strings.Contains(l, "Beam.app") {
		os.Remove("/usr/local/bin/beam")
	}
	os.RemoveAll(appDir())
	return "Beam removed. Your settings are in " + homeDir() + ".", nil
}
