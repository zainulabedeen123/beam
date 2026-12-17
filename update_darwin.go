//go:build darwin

package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func launchLabelName() string { return launchLabel }

func currentBundle() string { return bundleOf(selfPath()) }

func (a *Agent) updateDir() string {
	if b := currentBundle(); b != "" {
		return filepath.Dir(b)
	}
	return filepath.Dir(selfPath())
}

// applyUpdate replaces the whole Beam.app (agent, menu-bar app, icon) with the new
// one. Renaming a bundle that is running is fine on macOS.
func (a *Agent) applyUpdate(ver string, f ManifestFile) (string, error) {
	app := currentBundle()
	if app == "" {
		return "", errors.New("Beam is not running from Beam.app")
	}
	work := filepath.Join(filepath.Dir(app), ".beam-update")
	os.RemoveAll(work)
	if err := os.MkdirAll(work, 0755); err != nil {
		return "", err
	}
	zip := filepath.Join(work, "Beam-mac.zip")
	if err := download(f, zip); err != nil {
		return "", err
	}
	a.setUpdate(func(s *UpdateState) { s.Status = "installing" })
	x := filepath.Join(work, "x")
	if out, err := exec.Command("ditto", "-x", "-k", zip, x).CombinedOutput(); err != nil {
		return "", fmt.Errorf("unpack the update: %v %s", err, out)
	}
	newApp := filepath.Join(x, "Beam.app")
	newExe := filepath.Join(newApp, "Contents", "MacOS", exeName)
	if !exists(newExe) {
		return "", errors.New("the update doesn't contain Beam.app")
	}
	exec.Command("xattr", "-dr", "com.apple.quarantine", newApp).Run()
	if err := reportsVersion(newExe, ver); err != nil {
		return "", err
	}
	if out, err := exec.Command("codesign", "--force", "--deep", "-s", "-", newApp).CombinedOutput(); err != nil {
		log.Printf("update: codesign: %v %s", err, out)
	}
	old := app + ".old"
	os.RemoveAll(old)
	if err := os.Rename(app, old); err != nil {
		return "", fmt.Errorf("could not replace %s: %v", app, err)
	}
	if err := os.Rename(newApp, app); err != nil {
		os.Rename(old, app)
		return "", fmt.Errorf("could not replace %s: %v", app, err)
	}
	return filepath.Join(app, "Contents", "MacOS", exeName), nil
}

// cleanupOldFiles removes the replaced version; downloads too when all is true (at start).
func cleanupOldFiles(all bool) {
	if app := currentBundle(); app != "" {
		os.RemoveAll(app + ".old")
		if all {
			os.RemoveAll(filepath.Join(filepath.Dir(app), ".beam-update"))
		}
	}
}

// closeUIForUpdate restarts the menu-bar app from the new bundle (launchd starts it
// again after it is stopped). The Mac window lives in that app, so nothing to reopen.
func closeUIForUpdate() bool {
	if exists(menuPlistPath()) {
		exec.Command("pkill", "-x", "BeamApp").Run()
	}
	return false
}

func detach(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
