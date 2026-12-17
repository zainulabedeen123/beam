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

// menuApp is the Swift menu-bar app inside Beam.app (built by the GitHub Mac workflow).
func menuApp() string { return filepath.Join(appDir(), "Contents", "MacOS", "BeamApp") }

const menuLabel = "local.beam.menubar"

func menuPlistPath() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Library", "LaunchAgents", menuLabel+".plist")
}

// openUI shows the Beam window (the menu-bar app), or the browser page without it.
func openUI() {
	if exists(menuApp()) && os.Getenv("BEAM_NO_WINDOW") == "" {
		if exec.Command("open", appDir()).Run() == nil {
			return
		}
	}
	openURL(uiURL())
}

func (a *Agent) onPairRequest() {
	if os.Getenv("BEAM_NO_INTEGRATION") == "" {
		openUI()
	}
}

func init() {
	bundleZip = func() string {
		if !exists(menuApp()) {
			return ""
		}
		dir := filepath.Join(homeDir(), "bundle-"+version)
		p := filepath.Join(dir, "Beam-mac.zip")
		if exists(p) {
			return p
		}
		os.MkdirAll(dir, 0700)
		tmp := p + ".tmp"
		if exec.Command("ditto", "-c", "-k", "--keepParent", appDir(), tmp).Run() != nil {
			return ""
		}
		if os.Rename(tmp, p) != nil {
			return ""
		}
		return p
	}
}

// bundleOf returns the .app bundle that contains exe, if any.
func bundleOf(exe string) string {
	d := filepath.Dir(exe) // .../Beam.app/Contents/MacOS
	if filepath.Base(d) == "MacOS" && filepath.Base(filepath.Dir(d)) == "Contents" {
		b := filepath.Dir(filepath.Dir(d))
		if strings.HasSuffix(b, ".app") {
			return b
		}
	}
	return ""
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
	for _, p := range []string{menuPlistPath(), plistPath()} {
		if _, err := os.Stat(p); err == nil {
			exec.Command("launchctl", "unload", p).Run()
		}
	}
	exec.Command("pkill", "-x", "BeamApp").Run()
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
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>ProcessType</key><string>Interactive</string>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`

// The menu-bar app: started at login in the background; restarted if it crashes,
// not after you choose Quit.
const menuPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>--background</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>ProcessType</key><string>Interactive</string>
<key>LimitLoadToSessionType</key><string>Aqua</string>
</dict></plist>
`

// installBundle copies a whole Beam.app (the downloaded app, with its menu-bar
// app and icon) to ~/Applications.
func installBundle(src string) (string, error) {
	if samePath(src, appDir()) {
		return filepath.Join(installDir(), exeName), nil
	}
	os.MkdirAll(filepath.Dir(appDir()), 0755)
	tmp := appDir() + ".new"
	os.RemoveAll(tmp)
	if out, err := exec.Command("ditto", src, tmp).CombinedOutput(); err != nil {
		return "", fmt.Errorf("copy Beam.app: %v %s", err, out)
	}
	os.RemoveAll(appDir())
	if err := os.Rename(tmp, appDir()); err != nil {
		return "", err
	}
	exec.Command("xattr", "-dr", "com.apple.quarantine", appDir()).Run()
	return filepath.Join(installDir(), exeName), nil
}

func platformInstall(quiet bool) (string, error) {
	var exe string
	var err error
	if b := bundleOf(selfPath()); b != "" && exists(filepath.Join(b, "Contents", "MacOS", "BeamApp")) {
		exe, err = installBundle(b)
	} else {
		exe, err = installFiles()
		if err == nil && !exists(menuApp()) {
			err = os.WriteFile(filepath.Join(appDir(), "Contents", "Info.plist"), []byte(fmt.Sprintf(infoPlist, version, version)), 0644)
		}
	}
	if err != nil {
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
	if exists(menuApp()) {
		mp := fmt.Sprintf(menuPlist, menuLabel, menuApp())
		if err := os.WriteFile(menuPlistPath(), []byte(mp), 0644); err == nil {
			exec.Command("launchctl", "load", "-w", menuPlistPath()).Run()
		}
	}
	if !quiet {
		time.Sleep(800 * time.Millisecond)
		openUI()
	}
	return "Beam now runs in the background and starts at login (look for its icon in the menu bar).\n" +
		"If macOS asks whether Beam may find devices on your local network, click Allow.", nil
}

func platformUninstall() (string, error) {
	exec.Command("launchctl", "unload", menuPlistPath()).Run()
	os.Remove(menuPlistPath())
	exec.Command("pkill", "-x", "BeamApp").Run()
	os.Remove(plistPath())
	if l, err := os.Readlink("/usr/local/bin/beam"); err == nil && strings.Contains(l, "Beam.app") {
		os.Remove("/usr/local/bin/beam")
	}
	os.RemoveAll(appDir())
	return "Beam removed. Your settings are in " + homeDir() + ".", nil
}
