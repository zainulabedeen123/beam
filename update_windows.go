//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

func launchLabelName() string { return "" }

func (a *Agent) updateDir() string { return filepath.Dir(selfPath()) }

// applyUpdate puts the new beam.exe in place. A running exe can't be overwritten on
// Windows but it can be renamed, so the current one becomes beam.exe.old (removed
// by the new version once this one has exited).
func (a *Agent) applyUpdate(ver string, f ManifestFile) (string, error) {
	cur := selfPath()
	dir := filepath.Dir(cur)
	dl := filepath.Join(dir, "beam-update.exe")
	if err := download(f, dl); err != nil {
		return "", err
	}
	a.setUpdate(func(s *UpdateState) { s.Status = "installing" })
	if err := reportsVersion(dl, ver); err != nil {
		os.Remove(dl)
		return "", err
	}
	old := cur + ".old"
	os.Remove(old)
	if err := os.Rename(cur, old); err != nil {
		os.Remove(dl)
		return "", fmt.Errorf("could not replace %s: %v", cur, err)
	}
	if err := os.Rename(dl, cur); err != nil {
		os.Rename(old, cur)
		os.Remove(dl)
		return "", fmt.Errorf("could not replace %s: %v", cur, err)
	}
	return cur, nil
}

// cleanupOldFiles removes the replaced version; downloads too when all is true (at start).
func cleanupOldFiles(all bool) {
	dir := filepath.Dir(selfPath())
	os.Remove(filepath.Join(dir, exeName+".old"))
	if all {
		os.Remove(filepath.Join(dir, "beam-update.exe"))
	}
}

// closeUIForUpdate closes the window (it belongs to the old version) and reports
// whether it was open, so the new version can open it again.
func closeUIForUpdate() bool {
	if findBeamWindow() == 0 {
		return false
	}
	closeUI()
	return true
}

func detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000008 | 0x00000200} // DETACHED_PROCESS | NEW_PROCESS_GROUP
}

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, _ := windows.WaitForSingleObject(h, 0)
	return ev == uint32(windows.WAIT_TIMEOUT)
}
