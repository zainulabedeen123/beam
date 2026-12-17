package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func selfPath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}

func samePath(a, b string) bool {
	ca, err1 := filepath.Abs(a)
	cb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return false
	}
	ca, cb = filepath.Clean(ca), filepath.Clean(cb)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func isInstalled() bool {
	return installSupported() && samePath(filepath.Dir(selfPath()), installDir())
}

// copyFile writes to a temp name and renames, so a running copy or the macOS
// code-signing cache never sees a half-written binary.
func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	for i := 0; ; i++ {
		os.Remove(dst)
		err = os.Rename(tmp, dst)
		if err == nil || i >= 20 {
			return err
		}
		time.Sleep(250 * time.Millisecond) // Windows may hold the old exe briefly
	}
}

// installFiles copies this binary (and any sibling binaries for other systems,
// so this computer can hand Beam to new ones) into the install location.
func installFiles() (string, error) {
	self := selfPath()
	bin, res := installDir(), resourceDir()
	if err := os.MkdirAll(bin, 0755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(res, 0755); err != nil {
		return "", err
	}
	dst := filepath.Join(bin, exeName)
	if !samePath(self, dst) {
		if err := copyFile(self, dst, 0755); err != nil {
			return "", fmt.Errorf("copy to %s: %w", dst, err)
		}
	}
	for _, n := range bootstrapNames {
		target := filepath.Join(res, n)
		if samePath(target, dst) {
			continue
		}
		for _, d := range []string{filepath.Dir(self), filepath.Join(filepath.Dir(self), "..", "Resources")} {
			src := filepath.Join(d, n)
			if samePath(src, target) {
				break
			}
			if fi, err := os.Stat(src); err == nil && fi.Mode().IsRegular() {
				copyFile(src, target, 0755)
				break
			}
		}
	}
	return dst, nil
}

func doInstall(key, seed string, quiet bool) error {
	if !installSupported() {
		return errors.New("'install' works on Windows and macOS. On this system run: beam run")
	}
	platformPreInstall()
	if agentRunning() {
		stopAgent()
	}
	if key != "" || seed != "" {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if key != "" {
			k := normKey(key)
			if len(k) != 16 {
				return errors.New("invalid pairing code")
			}
			if cfg.Key != k {
				cfg.Key = k
				cfg.Peers = nil
			}
		}
		if seed != "" && hostRe.MatchString(seed) {
			cfg.Seeds = append(cfg.Seeds, seed)
		}
		if err := cfg.save(); err != nil {
			return err
		}
	}
	msg, err := platformInstall(quiet)
	if err != nil {
		return err
	}
	if !quiet {
		showInfo("Beam is installed", msg)
	}
	return nil
}

func doUninstall(quiet bool) error {
	if !installSupported() {
		return errors.New("nothing to uninstall on this system")
	}
	platformPreInstall()
	if agentRunning() {
		stopAgent()
	}
	msg, err := platformUninstall()
	if err != nil {
		return err
	}
	if !quiet {
		showInfo("Beam removed", msg)
	}
	return nil
}
