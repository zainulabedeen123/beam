//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

var errNoClipboard = errors.New("clipboard disabled")

func clipCmds() (set, get []string) {
	if runtime.GOOS == "darwin" {
		return []string{"pbcopy"}, []string{"pbpaste"}
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		return []string{"wl-copy"}, []string{"wl-paste", "-n"}
	}
	return []string{"xclip", "-selection", "clipboard"}, []string{"xclip", "-selection", "clipboard", "-o"}
}

func setClipboard(s string) error {
	if os.Getenv("BEAM_NO_CLIPBOARD") != "" {
		return errNoClipboard
	}
	set, _ := clipCmds()
	c := exec.Command(set[0], set[1:]...)
	c.Stdin = strings.NewReader(s)
	if runtime.GOOS == "darwin" {
		c.Env = append(os.Environ(), "LANG=en_US.UTF-8") // pbcopy needs a UTF-8 locale for non-ASCII text
	}
	return c.Run()
}

func getClipboard() (string, error) {
	if os.Getenv("BEAM_NO_CLIPBOARD") != "" {
		return "", errNoClipboard
	}
	_, get := clipCmds()
	c := exec.Command(get[0], get[1:]...)
	if runtime.GOOS == "darwin" {
		c.Env = append(os.Environ(), "LANG=en_US.UTF-8")
	}
	out, err := c.Output()
	return string(out), err
}
