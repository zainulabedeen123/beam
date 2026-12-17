//go:build !windows && !darwin

package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Linux: no automatic updates (updateTarget is empty); these keep the build whole.

func launchLabelName() string      { return "" }
func (a *Agent) updateDir() string { return filepath.Dir(selfPath()) }
func (a *Agent) applyUpdate(string, ManifestFile) (string, error) {
	return "", errors.New("automatic updates aren't available on this system")
}
func cleanupOldFiles(bool)      {}
func closeUIForUpdate() bool    { return false }
func detach(c *exec.Cmd)        { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
