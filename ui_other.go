//go:build !windows

package main

import (
	"errors"
	"os/exec"
)

// On the Mac the window and the menu-bar icon come from the Swift app
// (mac/BeamApp.swift), which shows this agent's page in a WKWebView.

func hide(*exec.Cmd) {}

func runWindow() error {
	openUI()
	return nil
}

func firewallSetup() error { return errors.New("only needed on Windows") }

func platformStart(*Agent) {}

func (a *Agent) fixFirewall() {}
