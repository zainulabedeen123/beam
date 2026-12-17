package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Peer struct {
	ID, Name, OS, Addr     string
	Port                   int
	Paired                 bool
	LastSeen, LastVerified time.Time
	Known                  []string // recent verified addresses, newest first
}

const maxKnown = 4

// remember puts addr at the front of the peer's known addresses.
func (p *Peer) remember(addr string) bool {
	if len(p.Known) > 0 && p.Known[0] == addr {
		return false
	}
	k := []string{addr}
	for _, x := range p.Known {
		if x != addr && len(k) < maxKnown {
			k = append(k, x)
		}
	}
	p.Known = k
	return true
}

func (p Peer) online() bool { return !p.LastSeen.IsZero() && time.Since(p.LastSeen) < 12*time.Second }
func (p Peer) base() string { return "http://" + net.JoinHostPort(p.Addr, strconv.Itoa(p.Port)) }

type Agent struct {
	mu        sync.Mutex
	cfg       *Config
	peers     map[string]*Peer
	transfers []*Transfer
	texts     []*TextMsg
	incoming  map[string]*Incoming
	invites   map[string]time.Time
	dirty     bool
	linksKey  string
	integMu   sync.Mutex

	xfer  *http.Client // transfers: no overall timeout
	quick *http.Client // hellos

	pairIn       map[string]*pairIn
	pairOutgoing *pairOut
	rekeyAt      map[string]time.Time
	ts           TSState
	tsKick       chan struct{}
	fw           *FWState
	netKick      chan struct{}

	quit     chan struct{}
	quitOnce sync.Once
	sweeping atomic.Bool

	up         updater
	restartExe string // set when an update was installed: start this after stopping
	hist       history
}

// FWState reports whether the OS firewall lets other computers reach Beam (Windows).
type FWState struct {
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
	Fixing  bool   `json:"fixing,omitempty"`
}

func newAgent(cfg *Config) *Agent {
	a := &Agent{
		cfg:      cfg,
		peers:    map[string]*Peer{},
		incoming: map[string]*Incoming{},
		invites:  map[string]time.Time{},
		pairIn:   map[string]*pairIn{},
		rekeyAt:  map[string]time.Time{},
		tsKick:   make(chan struct{}, 1),
		netKick:  make(chan struct{}, 1),
		quit:     make(chan struct{}),
	}
	a.up.kick = make(chan bool, 1)
	a.up.st.Status = "idle"
	a.loadHistory()
	for _, r := range cfg.Peers {
		a.peers[r.ID] = &Peer{ID: r.ID, Name: r.Name, OS: r.OS, Addr: r.Addr, Port: r.Port, Paired: true,
			Known: append([]string(nil), r.Known...)}
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 15 * time.Second}
	a.xfer = &http.Client{Transport: &http.Transport{
		DialContext:           dialer.DialContext,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
		ResponseHeaderTimeout: 2 * time.Minute,
		WriteBufferSize:       512 << 10,
		ReadBufferSize:        64 << 10,
	}}
	a.quick = &http.Client{Timeout: 2500 * time.Millisecond, Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 1500 * time.Millisecond}).DialContext,
		MaxIdleConnsPerHost: 2,
	}}
	return a
}

func runAgent(openWindow bool) error {
	setupLogging()
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort(bindAddr, strconv.Itoa(httpPort)))
	if err != nil {
		if agentRunning() {
			if openWindow {
				openUI()
			}
			return nil
		}
		return fmt.Errorf("Beam can't use network port %d: %v", httpPort, err)
	}
	a := newAgent(cfg)
	log.Printf("beam %s started: id=%s name=%q port=%d", version, cfg.ID, cfg.Name, httpPort)
	srv := &http.Server{Handler: a.routes(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	go a.discovery()
	go a.prober()
	go a.janitor()
	go a.tailscaleLoop()
	go a.updateLoop()
	go a.historyLoop()
	a.refreshIntegration()
	platformStart(a)
	if openWindow {
		go func() { time.Sleep(400 * time.Millisecond); openUI() }()
	}
	go func() {
		<-a.quit
		time.Sleep(200 * time.Millisecond)
		srv.Close()
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Printf("beam stopped")
	a.logFinished()
	if a.restartExe != "" {
		restartAfterUpdate(a.restartExe)
	}
	return nil
}

func setupLogging() {
	os.MkdirAll(homeDir(), 0700)
	p := filepath.Join(homeDir(), "beam.log")
	if fi, err := os.Stat(p); err == nil && fi.Size() > 4<<20 {
		os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	log.SetOutput(io.MultiWriter(f, os.Stderr))
}

// ---- identity & authentication ----
//
// All devices in a group share a secret key (the pairing code). Every beacon,
// hello and request carries an HMAC over its identity fields; only devices with
// the same key can produce a valid one.

type Ident struct {
	App  string `json:"app"`
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Port int    `json:"port"`
	TS   int64  `json:"ts"`
	Sig  string `json:"sig"`
	Ver  string `json:"ver,omitempty"` // Beam version (a hint to look for updates; not signed)
}

func sign(key string, parts ...string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(m.Sum(nil))
}

func (a *Agent) me() (id, name, key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.ID, a.cfg.Name, a.cfg.Key
}

func identSig(key, kind string, in Ident) string {
	return sign(key, kind, in.ID, in.Name, in.OS, strconv.Itoa(in.Port), strconv.FormatInt(in.TS, 10))
}

func (a *Agent) makeIdent(kind string) Ident {
	id, name, key := a.me()
	in := Ident{App: "beam", ID: id, Name: name, OS: runtime.GOOS, Port: httpPort, TS: time.Now().Unix()}
	in.Sig = identSig(key, kind, in)
	in.Ver = version
	return in
}

func (a *Agent) checkIdent(kind string, in Ident) bool {
	if in.Sig == "" {
		return false
	}
	d := time.Now().Unix() - in.TS
	if d > 3600 || d < -3600 {
		return false
	}
	_, _, key := a.me()
	return hmac.Equal([]byte(identSig(key, kind, in)), []byte(in.Sig))
}

func (a *Agent) signReq(req *http.Request, path string) {
	_, _, key := a.me()
	a.signReqWith(req, path, key)
}

func (a *Agent) signReqWith(req *http.Request, path, key string) {
	id, name, _ := a.me()
	in := Ident{App: "beam", ID: id, Name: name, OS: runtime.GOOS, Port: httpPort, TS: time.Now().Unix()}
	in.Sig = identSig(key, "req|"+req.Method+"|"+path, in)
	h := req.Header
	h.Set("X-Beam-Id", in.ID)
	h.Set("X-Beam-Name", url.QueryEscape(in.Name))
	h.Set("X-Beam-Os", in.OS)
	h.Set("X-Beam-Port", strconv.Itoa(in.Port))
	h.Set("X-Beam-Ts", strconv.FormatInt(in.TS, 10))
	h.Set("X-Beam-Sig", in.Sig)
}

// verifyReq returns the caller's identity, whether identity headers were present,
// and whether the signature is valid (i.e. the caller is in our group).
func (a *Agent) verifyReq(r *http.Request) (Ident, bool, bool) {
	h := r.Header
	if h.Get("X-Beam-Id") == "" {
		return Ident{}, false, false
	}
	name, _ := url.QueryUnescape(h.Get("X-Beam-Name"))
	port, _ := strconv.Atoi(h.Get("X-Beam-Port"))
	ts, _ := strconv.ParseInt(h.Get("X-Beam-Ts"), 10, 64)
	in := Ident{App: "beam", ID: h.Get("X-Beam-Id"), Name: name, OS: h.Get("X-Beam-Os"), Port: port, TS: ts, Sig: h.Get("X-Beam-Sig")}
	return in, true, a.checkIdent("req|"+r.Method+"|"+r.URL.Path, in)
}

func cleanName(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// observe records that a device was seen at addr.
func (a *Agent) observe(in Ident, addr string, verified bool) {
	if in.ID == "" || addr == "" || in.Port <= 0 {
		return
	}
	if verified {
		a.peerVersion(in.Ver)
	}
	now := time.Now()
	a.mu.Lock()
	if in.ID == a.cfg.ID {
		a.mu.Unlock()
		return
	}
	p := a.peers[in.ID]
	if p == nil {
		p = &Peer{ID: in.ID}
		a.peers[in.ID] = p
	}
	// Don't let a single unverifiable packet demote a peer we verified moments ago.
	if !verified && p.Paired && now.Sub(p.LastVerified) < 30*time.Second {
		a.mu.Unlock()
		return
	}
	// A computer reachable both directly on the LAN and through Tailscale: keep
	// using the (faster) LAN address while it keeps answering.
	if p.Addr != "" && p.Addr != addr && isTailscaleIP(addr) && !isTailscaleIP(p.Addr) &&
		p.Paired == verified && now.Sub(p.LastSeen) < 10*time.Second {
		p.LastSeen = now
		if verified {
			p.LastVerified = now
			if !contains(p.Known, addr) {
				p.Known = append(p.Known, addr) // keep the Tailscale address as a fallback
				if len(p.Known) > maxKnown {
					p.Known = p.Known[len(p.Known)-maxKnown:]
				}
				a.dirty = true
			}
		}
		a.mu.Unlock()
		return
	}
	name := cleanName(in.Name)
	identity := p.Paired != verified || p.Name != name || p.OS != in.OS
	if p.Addr != addr || p.Port != in.Port {
		a.dirty = true
	}
	p.Name, p.OS, p.Addr, p.Port, p.Paired, p.LastSeen = name, in.OS, addr, in.Port, verified, now
	if verified {
		p.LastVerified = now
		if p.remember(addr) {
			a.dirty = true
		}
	}
	a.mu.Unlock()
	if identity {
		log.Printf("device %s %q at %s:%d paired=%v", in.ID, name, addr, in.Port, verified)
		a.saveConfig()
		a.refreshIntegration()
	}
}

func (a *Agent) syncPeersLocked() {
	recs := []PeerRec{}
	for _, p := range a.peers {
		if p.Paired {
			recs = append(recs, PeerRec{ID: p.ID, Name: p.Name, OS: p.OS, Addr: p.Addr, Port: p.Port,
				Known: append([]string(nil), p.Known...)})
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Name < recs[j].Name })
	a.cfg.Peers = recs
}

func (a *Agent) saveConfig() {
	a.mu.Lock()
	a.syncPeersLocked()
	c := *a.cfg
	c.Peers = append([]PeerRec(nil), a.cfg.Peers...)
	c.Seeds = append([]string(nil), a.cfg.Seeds...)
	a.dirty = false
	a.mu.Unlock()
	if err := c.save(); err != nil {
		log.Printf("save config: %v", err)
	}
}

// refreshIntegration keeps OS shortcuts (Windows "Send to" entries) in sync with paired devices.
func (a *Agent) refreshIntegration() {
	if os.Getenv("BEAM_NO_INTEGRATION") != "" || !isInstalled() {
		return
	}
	a.mu.Lock()
	var recs []PeerRec
	for _, p := range a.peers {
		if p.Paired {
			recs = append(recs, PeerRec{ID: p.ID, Name: p.Name})
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Name < recs[j].Name })
	var kb strings.Builder
	for _, r := range recs {
		kb.WriteString(r.ID + "=" + r.Name + ";")
	}
	key := kb.String()
	if key == a.linksKey {
		a.mu.Unlock()
		return
	}
	a.linksKey = key
	a.mu.Unlock()
	exe := selfPath()
	go func() {
		a.integMu.Lock()
		defer a.integMu.Unlock()
		updateSendTo(exe, recs)
	}()
}

func (a *Agent) janitor() {
	tk := time.NewTicker(15 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-tk.C:
		case <-a.quit:
			return
		}
		now := time.Now()
		var stale []*Incoming
		a.mu.Lock()
		for id, inc := range a.incoming {
			d := inc.t.done.Load()
			if d != inc.lastDone {
				inc.lastDone, inc.lastChange = d, now
			} else if now.Sub(inc.lastChange) > 2*time.Minute {
				stale = append(stale, inc)
				delete(a.incoming, id)
			}
		}
		for id, p := range a.peers {
			if !p.Paired && now.Sub(p.LastSeen) > 2*time.Minute {
				delete(a.peers, id)
			}
		}
		for tok, exp := range a.invites {
			if now.After(exp) {
				delete(a.invites, tok)
			}
		}
		dirty := a.dirty
		a.mu.Unlock()
		a.expirePairs()
		for _, inc := range stale {
			a.cleanupIncoming(inc, "failed", "connection lost")
		}
		if dirty {
			a.saveConfig()
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func humanSize(n int64) string {
	f := float64(n)
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}
