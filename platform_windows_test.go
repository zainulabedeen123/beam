//go:build windows

package main

import (
	"strings"
	"testing"
)

func TestRunPSHarmlessFailureIsOK(t *testing.T) {
	// Deleting something already gone (what broke the 1.1.0 installer) must not count as a failure.
	if err := runPS(`Remove-Item -Force -ErrorAction SilentlyContinue 'C:\no\such\beam-test.lnk'`); err != nil {
		t.Fatalf("harmless failure reported as error: %v", err)
	}
}

func TestRunPSRealFailureIsReported(t *testing.T) {
	err := runPS("Get-Item 'C:\\no\\such\\beam-test-file'\nWrite-Output 'should not run'")
	if err == nil {
		t.Fatal("real failure not reported")
	}
	if strings.Contains(err.Error(), "CLIXML") || !strings.Contains(err.Error(), "beam-test-file") {
		t.Fatalf("error message not readable: %v", err)
	}
	t.Logf("error text: %v", err)
}

func TestRunPSOutput(t *testing.T) {
	out, err := runPSOut(`Write-Output "BEAMFW 1 0 1"`)
	if err != nil || !strings.Contains(out, "BEAMFW 1 0 1") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}
