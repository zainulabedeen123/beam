//go:build !windows && !darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

const exeName = "beam"

func installSupported() bool { return false }
func installDir() string     { return filepath.Dir(selfPath()) }
func resourceDir() string    { return installDir() }
func defaultName() string    { h, _ := os.Hostname(); return h }

func notify(title, msg string)             { go exec.Command("notify-send", title, msg).Run() }
func openURL(u string)                     { exec.Command("xdg-open", u).Start() }
func openUI()                              { openURL(uiURL()) }
func (a *Agent) onPairRequest()            {}
func openFolder(p string)                  { exec.Command("xdg-open", p).Start() }
func revealPath(p string)                  { exec.Command("xdg-open", filepath.Dir(p)).Start() }
func showError(msg string)                 { fmt.Fprintln(os.Stderr, "beam:", msg) }
func showInfo(t, m string)                 { fmt.Println(t + "\n" + m) }
func updateSendTo(string, []PeerRec)       {}
func platformPreInstall()                  {}
func platformInstall(bool) (string, error) { return "", errors.New("not supported") }
func platformUninstall() (string, error)   { return "", errors.New("not supported") }

func startDetached(exe string) error {
	c := exec.Command(exe, "run")
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	return c.Process.Release()
}
