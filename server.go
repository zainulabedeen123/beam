package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed ui.html
var uiHTML []byte

func (a *Agent) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", a.hIndex)

	// local API: only from this computer's browser / CLI
	m.HandleFunc("GET /api/local/ping", a.local(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"version": version})
	}))
	m.HandleFunc("GET /api/local/state", a.local(a.hState))
	m.HandleFunc("POST /api/local/send", a.local(a.hSend))
	m.HandleFunc("POST /api/local/relay/start", a.local(a.hRelayStart))
	m.HandleFunc("PUT /api/local/relay/file/{id}/{idx}", a.local(a.hRelayFile))
	m.HandleFunc("POST /api/local/relay/finish/{id}", a.local(a.hRelayFinish))
	m.HandleFunc("POST /api/local/cancel/{id}", a.local(a.hCancel))
	m.HandleFunc("POST /api/local/clear", a.local(a.hClear))
	m.HandleFunc("GET /api/local/history", a.local(a.hHistory))
	m.HandleFunc("POST /api/local/history/clear", a.local(a.hHistoryClear))
	m.HandleFunc("POST /api/local/settings", a.local(a.hSettings))
	m.HandleFunc("POST /api/local/join", a.local(a.hJoin))
	m.HandleFunc("POST /api/local/add", a.local(a.hAdd))
	m.HandleFunc("POST /api/local/remove", a.local(a.hRemove))
	m.HandleFunc("POST /api/local/invite", a.local(a.hInvite))
	m.HandleFunc("POST /api/local/reveal", a.local(a.hReveal))
	m.HandleFunc("POST /api/local/open-downloads", a.local(a.hOpenDownloads))
	m.HandleFunc("POST /api/local/quit", a.local(a.hQuit))
	m.HandleFunc("POST /api/local/pair/start", a.local(a.hPairStart))
	m.HandleFunc("POST /api/local/pair/cancel", a.local(a.hPairCancel))
	m.HandleFunc("POST /api/local/pair/respond", a.local(a.hPairRespond))
	m.HandleFunc("POST /api/local/tailscale/install", a.local(func(w http.ResponseWriter, r *http.Request) {
		go a.tsInstall()
		w.WriteHeader(204)
	}))
	m.HandleFunc("POST /api/local/tailscale/login", a.local(func(w http.ResponseWriter, r *http.Request) {
		go a.tsLogin()
		w.WriteHeader(204)
	}))
	m.HandleFunc("POST /api/local/firewall/fix", a.local(func(w http.ResponseWriter, r *http.Request) {
		go a.fixFirewall()
		w.WriteHeader(204)
	}))
	m.HandleFunc("POST /api/local/open-url", a.local(a.hOpenURL))
	m.HandleFunc("POST /api/local/text", a.local(a.hSendText))
	m.HandleFunc("POST /api/local/text/copy", a.local(a.hCopyText))
	m.HandleFunc("POST /api/local/text/clear", a.local(a.hClearTexts))
	m.HandleFunc("POST /api/local/text/clipboard", a.local(func(w http.ResponseWriter, r *http.Request) {
		go a.sendClipboard()
		w.WriteHeader(204)
	}))
	// {"force": true}: check now ("Check now"); otherwise at most every few minutes (window opened)
	m.HandleFunc("POST /api/local/update/check", a.local(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Force bool `json:"force"`
		}
		readJSON(r, &req)
		a.checkUpdateSoon(req.Force)
		w.WriteHeader(204)
	}))
	m.HandleFunc("POST /api/local/update/install", a.local(func(w http.ResponseWriter, r *http.Request) {
		go a.runUpdate(true)
		w.WriteHeader(204)
	}))

	// peer API: other devices in the group
	m.HandleFunc("GET /api/peer/hello", a.hHello)
	m.HandleFunc("POST /api/peer/start", a.peerAuth(a.hStart))
	m.HandleFunc("PUT /api/peer/file/{tid}/{idx}", a.peerAuth(a.hFile))
	m.HandleFunc("POST /api/peer/finish/{tid}", a.peerAuth(a.hFinish))
	m.HandleFunc("POST /api/peer/abort/{tid}", a.peerAuth(a.hAbort))
	m.HandleFunc("POST /api/peer/rekey", a.peerAuth(a.hPeerRekey))
	m.HandleFunc("POST /api/peer/text", a.peerAuth(a.hPeerText))
	// pairing: open to any Beam on the network; nothing happens until you accept
	m.HandleFunc("POST /api/peer/pair/request", a.hPeerPairRequest)
	m.HandleFunc("GET /api/peer/pair/status/{rid}", a.hPeerPairStatus)
	m.HandleFunc("POST /api/peer/pair/cancel/{rid}", a.hPeerPairCancel)

	// bootstrap: lets a new computer download Beam from this one
	m.HandleFunc("GET /get/{name}", a.hGet)
	m.HandleFunc("GET /mac.sh", a.hMacScript)
	m.HandleFunc("GET /win.ps1", a.hWinScript)
	return m
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

func remoteIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func isLocalReq(r *http.Request) bool {
	ip := net.ParseIP(remoteIP(r))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// local guards the local API. The custom header can't be sent cross-site without a
// CORS preflight (which we never approve), so other websites can't drive Beam.
func (a *Agent) local(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLocalReq(r) || r.Header.Get("X-Beam-Local") != "1" {
			http.Error(w, "forbidden", 403)
			return
		}
		h(w, r)
	}
}

func (a *Agent) peerAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, present, ok := a.verifyReq(r)
		if !ok {
			if present {
				a.maybeRekey("req|"+r.Method+"|"+r.URL.Path, in, remoteIP(r), in.Port)
			}
			http.Error(w, "this device is not paired with you", 403)
			return
		}
		a.observe(in, remoteIP(r), true)
		h(w, r)
	}
}

func (a *Agent) hIndex(w http.ResponseWriter, r *http.Request) {
	if !isLocalReq(r) {
		http.Error(w, "Beam's window is only available on this computer", 403)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(uiHTML)
}

func (a *Agent) hHello(w http.ResponseWriter, r *http.Request) {
	if in, present, ok := a.verifyReq(r); present {
		a.observe(in, remoteIP(r), ok)
		if !ok {
			a.maybeRekey("req|"+r.Method+"|"+r.URL.Path, in, remoteIP(r), in.Port)
		}
	}
	writeJSON(w, a.makeIdent("hello"))
}

// hOpenURL opens a link in the default browser (the window can't do that itself).
func (a *Agent) hOpenURL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	readJSON(r, &req)
	u := strings.TrimSpace(req.URL)
	if strings.HasPrefix(strings.ToLower(u), "www.") {
		u = "https://" + u
	}
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") || strings.ContainsAny(u, " \t\r\n\"") {
		http.Error(w, "only web links can be opened", 400)
		return
	}
	req.URL = u
	openURL(req.URL)
	w.WriteHeader(204)
}

const (
	releasesURL   = "https://github.com/zainulabedeen123/beam/releases/latest"
	macInstallCmd = "curl -fsSL https://github.com/zainulabedeen123/beam/releases/latest/download/install-mac.sh | sh"
)

type PeerView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	OS       string `json:"os"`
	Addr     string `json:"addr"`
	Paired   bool   `json:"paired"`
	Online   bool   `json:"online"`
	LastSeen int64  `json:"last_seen"`
}

func (a *Agent) hState(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	me := map[string]any{"id": a.cfg.ID, "name": a.cfg.Name, "os": runtime.GOOS, "code": fmtKey(a.cfg.Key),
		"download_dir": a.cfg.DownloadDir, "port": httpPort, "version": version, "auto_copy": !a.cfg.NoAutoCopy}
	peers := []PeerView{}
	for _, p := range a.peers {
		if !p.Paired && !p.online() {
			continue
		}
		v := PeerView{ID: p.ID, Name: p.Name, OS: p.OS, Addr: p.Addr, Paired: p.Paired, Online: p.online()}
		if !p.LastSeen.IsZero() {
			v.LastSeen = p.LastSeen.Unix()
		}
		peers = append(peers, v)
	}
	ts := append([]*Transfer(nil), a.transfers...)
	tsState := a.ts
	var fw *FWState
	if a.fw != nil {
		f := *a.fw
		fw = &f
	}
	a.mu.Unlock()
	me["ips"] = localIPs()
	pin, pout := a.pairViews()
	sort.Slice(peers, func(i, j int) bool {
		if peers[i].Paired != peers[j].Paired {
			return peers[i].Paired
		}
		return strings.ToLower(peers[i].Name) < strings.ToLower(peers[j].Name)
	})
	live := make([]TView, len(ts))
	for i, t := range ts {
		live[i] = t.view()
	}
	views, histCount := a.mainTransfers(live)
	writeJSON(w, map[string]any{"me": me, "peers": peers, "transfers": views, "history_count": histCount, "texts": a.textViews(),
		"tailscale": tsState, "firewall": fw, "pair_in": pin, "pair_out": pout, "update": a.updateState(),
		"links": map[string]string{"releases": releasesURL, "mac_cmd": macInstallCmd}})
}

func (a *Agent) hSend(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Peer   string   `json:"peer"`
		Paths  []string `json:"paths"`
		Notify bool     `json:"notify"`
	}
	if err := readJSON(r, &req); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	t, err := a.startSend(req.Peer, req.Paths, req.Notify)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, map[string]string{"id": t.ID})
}

// hClear empties the main window's list of finished transfers. They stay in History.
func (a *Agent) hClear(w http.ResponseWriter, r *http.Request) {
	a.logFinished()
	a.dropFinished()
	a.hist.mu.Lock()
	a.hist.clearedAt = time.Now().Unix()
	a.hist.mu.Unlock()
	w.WriteHeader(204)
}

func (a *Agent) hSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        *string `json:"name"`
		DownloadDir *string `json:"download_dir"`
		AutoCopy    *bool   `json:"auto_copy"`
		AutoUpdate  *bool   `json:"auto_update"`
	}
	if err := readJSON(r, &req); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	if req.Name != nil {
		n := cleanName(*req.Name)
		if n == "" {
			http.Error(w, "name can't be empty", 400)
			return
		}
		a.mu.Lock()
		a.cfg.Name = n
		a.mu.Unlock()
	}
	if req.AutoCopy != nil {
		a.mu.Lock()
		a.cfg.NoAutoCopy = !*req.AutoCopy
		a.mu.Unlock()
	}
	if req.AutoUpdate != nil {
		a.mu.Lock()
		a.cfg.NoAutoUpdate = !*req.AutoUpdate
		a.mu.Unlock()
		if *req.AutoUpdate {
			a.checkUpdateSoon(true)
		}
	}
	if req.DownloadDir != nil {
		d := strings.TrimSpace(*req.DownloadDir)
		if strings.HasPrefix(d, "~") {
			h, _ := os.UserHomeDir()
			d = filepath.Join(h, d[1:])
		}
		if !filepath.IsAbs(d) {
			http.Error(w, "use a full folder path", 400)
			return
		}
		if err := os.MkdirAll(d, 0755); err != nil {
			http.Error(w, "can't use that folder: "+err.Error(), 400)
			return
		}
		a.mu.Lock()
		a.cfg.DownloadDir = d
		a.mu.Unlock()
	}
	a.saveConfig()
	w.WriteHeader(204)
}

func (a *Agent) hJoin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	readJSON(r, &req)
	k := normKey(req.Code)
	if len(k) != 16 {
		http.Error(w, "that code doesn't look right: it has 16 letters and digits, like ABCD-EFGH-IJKL-MNOP", 400)
		return
	}
	_, _, cur := a.me()
	if k == cur {
		http.Error(w, "that's this computer's own code. Enter it on the other computer instead.", 400)
		return
	}
	a.adoptKey(k, "joined with a code")
	w.WriteHeader(204)
}

func parseHostPort(s string) (string, int, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "http://"), "https://")
	s = strings.TrimSuffix(s, "/")
	if h, p, err := net.SplitHostPort(s); err == nil {
		port, err := strconv.Atoi(p)
		return h, port, err
	}
	if s == "" {
		return "", 0, fmt.Errorf("enter an IP address")
	}
	return s, defaultPort, nil
}

func (a *Agent) hAdd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Addr string `json:"addr"`
	}
	readJSON(r, &req)
	host, port, err := parseHostPort(req.Addr)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	in, paired, err := a.hello(host, port)
	if err != nil {
		http.Error(w, fmt.Sprintf("no Beam found at %s (%v)", req.Addr, err), 400)
		return
	}
	writeJSON(w, map[string]any{"name": in.Name, "paired": paired})
}

func (a *Agent) hRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	readJSON(r, &req)
	a.mu.Lock()
	if p := a.peers[req.ID]; p != nil && !p.online() {
		delete(a.peers, req.ID)
	}
	a.mu.Unlock()
	a.saveConfig()
	a.refreshIntegration()
	w.WriteHeader(204)
}

func (a *Agent) hInvite(w http.ResponseWriter, r *http.Request) {
	tok := randHex(6)
	a.mu.Lock()
	a.invites[tok] = time.Now().Add(20 * time.Minute)
	a.mu.Unlock()
	type opt struct {
		IP  string `json:"ip"`
		Mac string `json:"mac"`
		Win string `json:"win"`
	}
	opts := []opt{}
	for _, ip := range localIPs() {
		host := net.JoinHostPort(ip, strconv.Itoa(httpPort))
		opts = append(opts, opt{IP: ip,
			Mac: fmt.Sprintf("curl -fsSL 'http://%s/mac.sh?invite=%s' | sh", host, tok),
			Win: fmt.Sprintf("irm 'http://%s/win.ps1?invite=%s' | iex", host, tok)})
	}
	writeJSON(w, map[string]any{"options": opts, "minutes": 20})
}

func (a *Agent) hReveal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	readJSON(r, &req)
	var dir, path string
	if t := a.findTransfer(req.ID); t != nil {
		dir, path = t.Dir, t.Path
	} else if v, ok := a.findHistory(req.ID); ok {
		dir, path = v.Dir, v.Path
	}
	if dir != "in" || path == "" {
		http.Error(w, "nothing to show", 404)
		return
	}
	if exists(path) {
		revealPath(path)
	} else {
		openFolder(a.downloadDir())
	}
	w.WriteHeader(204)
}

func (a *Agent) hOpenDownloads(w http.ResponseWriter, r *http.Request) {
	d := a.downloadDir()
	os.MkdirAll(d, 0755)
	openFolder(d)
	w.WriteHeader(204)
}

func (a *Agent) hQuit(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(204)
	a.quitOnce.Do(func() { close(a.quit) })
}

// ---- bootstrap ----

var bootstrapNames = []string{"beam.exe", "beam-mac-arm64", "beam-mac-amd64", "Beam-mac.zip", "BeamSetup.exe"}

// bundleZip (Mac) returns a zip of this computer's own Beam.app, so it can hand the full app to another Mac.
var bundleZip = func() string { return "" }

func bootstrapDirs() []string {
	self := filepath.Dir(selfPath())
	dirs := []string{self, filepath.Join(self, "..", "Resources")}
	if installSupported() {
		dirs = append(dirs, resourceDir())
	}
	return dirs
}

func (a *Agent) hGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	allowed := false
	for _, n := range bootstrapNames {
		if n == name {
			allowed = true
		}
	}
	if !allowed {
		http.NotFound(w, r)
		return
	}
	dirs := bootstrapDirs()
	if name == "Beam-mac.zip" {
		if p := bundleZip(); p != "" {
			dirs = append([]string{filepath.Dir(p)}, dirs...)
		}
	}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			f.Close()
			continue
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, name, fi.ModTime(), f)
		f.Close()
		return
	}
	http.Error(w, name+" is not available on this computer", 404)
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9.\-:\[\]]+$`)

// inviteKey returns the group key if the request carries a valid invite.
func (a *Agent) inviteKey(r *http.Request) (string, bool) {
	tok := r.URL.Query().Get("invite")
	if tok == "" {
		return "", true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if exp, ok := a.invites[tok]; ok && time.Now().Before(exp) {
		return a.cfg.Key, true
	}
	return "", false
}

func (a *Agent) hMacScript(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if !hostRe.MatchString(host) {
		http.Error(w, "bad host", 400)
		return
	}
	key, ok := a.inviteKey(r)
	if !ok {
		http.Error(w, "echo 'This Beam invite has expired. Open Beam on the other computer and copy a new command.'; exit 1", 403)
		return
	}
	extra := ""
	if key != "" {
		extra = fmt.Sprintf(" --key %s --seed %s", key, host)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, `#!/bin/sh
set -e
H="%s"
D="$HOME/.beam-setup"
rm -rf "$D"; mkdir -p "$D"
echo "Downloading Beam from $H ..."
if curl -fsS "http://$H/get/Beam-mac.zip" -o "$D/Beam-mac.zip" 2>/dev/null; then
  ditto -x -k "$D/Beam-mac.zip" "$D"
  "$D/Beam.app/Contents/MacOS/beam" install%s
else
  case "$(uname -m)" in arm64) F=beam-mac-arm64 ;; *) F=beam-mac-amd64 ;; esac
  curl -fsS "http://$H/get/$F" -o "$D/beam"
  chmod +x "$D/beam"
  "$D/beam" install%s
fi
rm -rf "$D"
`, host, extra, extra)
}

func (a *Agent) hWinScript(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if !hostRe.MatchString(host) {
		http.Error(w, "bad host", 400)
		return
	}
	key, ok := a.inviteKey(r)
	if !ok {
		http.Error(w, "Write-Host 'This Beam invite has expired. Open Beam on the other computer and copy a new command.'", 403)
		return
	}
	args := "'install'"
	if key != "" {
		args += fmt.Sprintf(",'--key','%s','--seed','%s'", key, host)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$h = '%s'
$d = Join-Path $env:TEMP 'beam-setup'
Remove-Item -Recurse -Force $d -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force -Path $d | Out-Null
Write-Host "Downloading Beam from $h ..."
Invoke-WebRequest -UseBasicParsing "http://$h/get/beam.exe" -OutFile (Join-Path $d 'beam.exe')
foreach ($f in 'beam-mac-arm64','beam-mac-amd64') { try { Invoke-WebRequest -UseBasicParsing "http://$h/get/$f" -OutFile (Join-Path $d $f) } catch {} }
Write-Host 'Installing...'
Start-Process -FilePath (Join-Path $d 'beam.exe') -ArgumentList @(%s) -Wait
Write-Host 'Done. Beam is installed.'
`, host, args)
}
