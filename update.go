package main

// Automatic updates.
//
// Every release carries beam-update.json (the version and the SHA-256 of each
// platform's file) and beam-update.json.sig, an Ed25519 signature over it made with
// the release key. Beam only installs a manifest signed by that key and a file whose
// size and hash match it, and only ever moves to a newer version.
//
// Beam checks shortly after it starts, whenever its window opens, every few hours,
// and when a paired computer reports a newer version. With automatic updates on (the
// default) it downloads the new version, waits for transfers to finish, swaps the
// files and restarts itself; the window reopens if it was open.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// updatePubKey is the release signing key (Ed25519, base64). Tests build with their
// own key: -ldflags "-X main.updatePubKey=...".
var updatePubKey = "uMPty+g+Big0PEcyxXBsTJQ9mZi7ASXjasln2p6IATk="

const defaultUpdateURL = "https://github.com/zainulabedeen123/beam/releases/latest/download/"

func updateBaseURL() string {
	if u := os.Getenv("BEAM_UPDATE_URL"); u != "" {
		return strings.TrimSuffix(u, "/") + "/"
	}
	return defaultUpdateURL
}

const (
	manifestName  = "beam-update.json"
	updateEvery   = 3 * time.Hour
	updateMinGap  = 10 * time.Minute // between checks that aren't forced
	updateExitMac = 75               // launchd restarts the agent (KeepAlive on unsuccessful exit)
)

type Manifest struct {
	Version string                  `json:"version"`
	Files   map[string]ManifestFile `json:"files"`
}

type ManifestFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// UpdateState is shown in the window.
type UpdateState struct {
	Auto        bool   `json:"auto"`
	Status      string `json:"status"` // idle, checking, current, available, waiting, downloading, installing, restarting, error, manual
	Latest      string `json:"latest,omitempty"`
	Error       string `json:"error,omitempty"`
	CheckedAt   int64  `json:"checked_at,omitempty"`
	UpdatedFrom string `json:"updated_from,omitempty"` // set for a while after an update
}

type updater struct {
	mu        sync.Mutex
	st        UpdateState
	lastCheck time.Time
	running   bool
	kick      chan bool // true = forced
}

// updateTarget names this platform's entry in the manifest ("" = no automatic updates).
func updateTarget() string {
	switch {
	case runtime.GOOS == "windows" && runtime.GOARCH == "amd64":
		return "windows-amd64"
	case runtime.GOOS == "darwin":
		return "darwin"
	}
	return ""
}

// parseVer turns "1.12.3" into comparable numbers.
func parseVer(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

// newerVersion reports whether a is a later version than b.
func newerVersion(a, b string) bool {
	x, y := parseVer(a), parseVer(b)
	if x == nil || y == nil {
		return false
	}
	for i := 0; i < len(x) || i < len(y); i++ {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p != q {
			return p > q
		}
	}
	return false
}

// verifyManifest checks the signature and parses the manifest.
func verifyManifest(body, sig []byte, pubB64 string) (*Manifest, error) {
	pub, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("no valid update key built in")
	}
	s, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || len(s) != ed25519.SignatureSize {
		return nil, errors.New("the update's signature is missing or malformed")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), body, s) {
		return nil, errors.New("the update's signature is not valid")
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("the update description is unreadable: %v", err)
	}
	if parseVer(m.Version) == nil {
		return nil, fmt.Errorf("the update has an invalid version %q", m.Version)
	}
	return &m, nil
}

var updateHTTP = &http.Client{Timeout: 30 * time.Minute}

func fetchSmall(url string) ([]byte, error) {
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		log.Printf("update: %v", err)
		return nil, errors.New("no connection to the update server")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Printf("update: %s: %s", url, resp.Status)
		return nil, fmt.Errorf("the update server answered %q", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<10))
}

func fetchManifest() (*Manifest, error) {
	base := updateBaseURL()
	body, err := fetchSmall(base + manifestName)
	if err != nil {
		return nil, err
	}
	sig, err := fetchSmall(base + manifestName + ".sig")
	if err != nil {
		return nil, err
	}
	return verifyManifest(body, sig, updatePubKey)
}

// download saves the file to dst, checking its size and SHA-256 against the manifest.
func download(f ManifestFile, dst string) error {
	if f.Name == "" || strings.ContainsAny(f.Name, `/\`) || f.Size <= 0 || len(f.SHA256) != 64 {
		return errors.New("the update description is incomplete")
	}
	resp, err := updateHTTP.Get(updateBaseURL() + f.Name)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download %s: %s", f.Name, resp.Status)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, f.Size+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != f.Size {
		err = fmt.Errorf("the download has the wrong size (%d bytes, expected %d)", n, f.Size)
	}
	if err == nil && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), f.SHA256) {
		err = errors.New("the download doesn't match the signed checksum")
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// reportsVersion runs "<exe> version" and checks it prints the expected version.
func reportsVersion(exe, want string) error {
	c := exec.Command(exe, "version")
	hide(c)
	var out bytes.Buffer
	c.Stdout = &out
	done := make(chan error, 1)
	if err := c.Start(); err != nil {
		return fmt.Errorf("the new version doesn't start: %v", err)
	}
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("the new version doesn't start: %v", err)
		}
	case <-time.After(20 * time.Second):
		c.Process.Kill()
		return errors.New("the new version doesn't respond")
	}
	if got := strings.TrimSpace(out.String()); got != "beam "+want {
		return fmt.Errorf("the new version reports %q instead of %q", got, "beam "+want)
	}
	return nil
}

// writable reports whether Beam can replace files in dir (Program Files needs the
// permission the installer grants since 1.3.0).
func writable(dir string) bool {
	p := filepath.Join(dir, ".beam-write-test")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return false
	}
	f.Close()
	return os.Remove(p) == nil
}

// selfUpdatable: an installed Beam (or a test run pointed at a test server).
func selfUpdatable() bool {
	if updateTarget() == "" {
		return false
	}
	return isInstalled() || os.Getenv("BEAM_UPDATE_URL") != ""
}

// ---- running in the agent ----

type updatedMarker struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Window bool   `json:"window"`
	At     int64  `json:"at"`
}

func markerPath() string { return filepath.Join(homeDir(), "updated.json") }

func (a *Agent) updateState() UpdateState {
	a.up.mu.Lock()
	defer a.up.mu.Unlock()
	s := a.up.st
	a.mu.Lock()
	s.Auto = !a.cfg.NoAutoUpdate
	a.mu.Unlock()
	return s
}

func (a *Agent) setUpdate(f func(s *UpdateState)) {
	a.up.mu.Lock()
	f(&a.up.st)
	a.up.mu.Unlock()
}

// checkUpdateSoon asks the update loop for a check (forced: ignore the minimum gap).
func (a *Agent) checkUpdateSoon(force bool) {
	select {
	case a.up.kick <- force:
	default:
	}
}

// peerVersion: another computer runs v; if it is newer, look for the update now.
func (a *Agent) peerVersion(v string) {
	if v != "" && newerVersion(v, version) {
		a.checkUpdateSoon(false)
	}
}

func (a *Agent) updateLoop() {
	a.afterUpdateCleanup()
	if updateTarget() == "" {
		a.setUpdate(func(s *UpdateState) { s.Status = "manual" })
		return
	}
	first := time.NewTimer(20 * time.Second)
	tick := time.NewTicker(updateEvery)
	defer tick.Stop()
	for {
		force := false
		select {
		case <-a.quit:
			return
		case <-first.C:
		case <-tick.C:
		case force = <-a.up.kick:
		}
		a.up.mu.Lock()
		skip := !force && time.Since(a.up.lastCheck) < updateMinGap
		a.up.mu.Unlock()
		if !skip {
			a.runUpdate(false)
		}
	}
}

// runUpdate checks for a newer version and, if automatic updates are on (or install
// is true), installs it.
func (a *Agent) runUpdate(install bool) {
	a.up.mu.Lock()
	if a.up.running {
		a.up.mu.Unlock()
		return
	}
	a.up.running = true
	a.up.lastCheck = time.Now()
	a.up.st.Status, a.up.st.Error = "checking", ""
	a.up.mu.Unlock()
	defer func() {
		a.up.mu.Lock()
		a.up.running = false
		a.up.mu.Unlock()
	}()

	m, err := fetchManifest()
	a.setUpdate(func(s *UpdateState) { s.CheckedAt = time.Now().Unix() })
	if err != nil {
		log.Printf("update check: %v", err)
		a.setUpdate(func(s *UpdateState) { s.Status, s.Error = "error", "Couldn't check for updates: "+err.Error() })
		return
	}
	if !newerVersion(m.Version, version) {
		a.setUpdate(func(s *UpdateState) { s.Status, s.Latest = "current", m.Version })
		return
	}
	a.setUpdate(func(s *UpdateState) { s.Latest = m.Version })
	f, ok := m.Files[updateTarget()]
	if !ok || !selfUpdatable() || !writable(a.updateDir()) {
		log.Printf("update: %s is available; install it from %s", m.Version, releasesURL)
		a.setUpdate(func(s *UpdateState) { s.Status = "manual" })
		return
	}
	a.mu.Lock()
	auto := !a.cfg.NoAutoUpdate
	a.mu.Unlock()
	if !auto && !install {
		a.setUpdate(func(s *UpdateState) { s.Status = "available" })
		return
	}
	// Never cut a transfer short: wait until nothing is moving.
	for a.busy() {
		a.setUpdate(func(s *UpdateState) { s.Status = "waiting" })
		select {
		case <-a.quit:
			return
		case <-time.After(15 * time.Second):
		}
	}
	log.Printf("update: installing %s (this is %s)", m.Version, version)
	a.setUpdate(func(s *UpdateState) { s.Status = "downloading" })
	exe, err := a.applyUpdate(m.Version, f)
	if err != nil {
		log.Printf("update to %s failed: %v", m.Version, err)
		a.setUpdate(func(s *UpdateState) { s.Status, s.Error = "error", "Update to "+m.Version+" failed: "+err.Error() })
		return
	}
	a.setUpdate(func(s *UpdateState) { s.Status = "restarting" })
	log.Printf("update: installed %s, restarting", m.Version)
	win := closeUIForUpdate()
	b, _ := json.Marshal(updatedMarker{From: version, To: m.Version, Window: win, At: time.Now().Unix()})
	os.WriteFile(markerPath(), b, 0600)
	a.restartExe = exe
	a.quitOnce.Do(func() { close(a.quit) })
}

// busy reports whether files are being sent or received.
func (a *Agent) busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.incoming) > 0 {
		return true
	}
	for _, t := range a.transfers {
		if !t.final() {
			return true
		}
	}
	return false
}

// afterUpdateCleanup removes what the last update left behind and, right after an
// update, notes it for the window (and reopens the window if it was open).
func (a *Agent) afterUpdateCleanup() {
	cleanupOldFiles(true)
	go func() {
		// The replaced version may still be exiting; try again (but never touch the
		// download of an update that is being installed right now).
		for _, d := range []time.Duration{20 * time.Second, 2 * time.Minute} {
			time.Sleep(d)
			cleanupOldFiles(false)
		}
	}()
	b, err := os.ReadFile(markerPath())
	if err != nil {
		return
	}
	var mk updatedMarker
	if json.Unmarshal(b, &mk) != nil || mk.To != version || time.Since(time.Unix(mk.At, 0)) > 15*time.Minute {
		os.Remove(markerPath())
		return
	}
	os.Remove(markerPath())
	log.Printf("updated from %s to %s", mk.From, mk.To)
	a.setUpdate(func(s *UpdateState) { s.UpdatedFrom, s.Status, s.Latest = mk.From, "current", version })
	if mk.Window && os.Getenv("BEAM_NO_INTEGRATION") == "" {
		go func() { time.Sleep(1500 * time.Millisecond); openUI() }()
	}
	go func() {
		time.Sleep(10 * time.Minute)
		a.setUpdate(func(s *UpdateState) { s.UpdatedFrom = "" })
	}()
}

// restartAfterUpdate starts the new version once this process has let go of its
// ports. (Under launchd on a Mac, exiting is enough: launchd starts it again.)
func restartAfterUpdate(exe string) {
	if runtime.GOOS == "darwin" && os.Getenv("XPC_SERVICE_NAME") == launchLabelName() {
		os.Exit(updateExitMac)
	}
	c := exec.Command(exe, "run")
	c.Env = append(filterEnv(os.Environ(), "BEAM_CHILD", "BEAM_WAIT_PID"), "BEAM_WAIT_PID="+strconv.Itoa(os.Getpid()))
	detach(c)
	if err := c.Start(); err != nil {
		log.Printf("update: could not start the new version: %v", err)
		return
	}
	c.Process.Release()
}

// waitForOldProcess: a freshly updated Beam waits for the one it replaced to exit.
func waitForOldProcess() {
	s := os.Getenv("BEAM_WAIT_PID")
	if s == "" {
		return
	}
	os.Unsetenv("BEAM_WAIT_PID")
	pid, err := strconv.Atoi(s)
	if err != nil {
		return
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && processAlive(pid) {
		time.Sleep(150 * time.Millisecond)
	}
}

func filterEnv(env []string, names ...string) []string {
	out := env[:0:0]
	for _, e := range env {
		keep := true
		for _, n := range names {
			if strings.HasPrefix(strings.ToUpper(e), strings.ToUpper(n)+"=") {
				keep = false
			}
		}
		if keep {
			out = append(out, e)
		}
	}
	return out
}
