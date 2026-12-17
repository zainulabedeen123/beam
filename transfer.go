package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Protocol (receiver side, all requests signed with the group key):
//   POST /api/peer/start               {title, entries[]}  -> {tid}
//   PUT  /api/peer/file/{tid}/{idx}    raw file bytes (one TCP stream per file, 4 files in parallel)
//   POST /api/peer/finish/{tid}
//   POST /api/peer/abort/{tid}
// Files are written to "<name>.beampart" and renamed when complete, so a half
// received file never looks finished.

type Entry struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Dir   bool   `json:"dir,omitempty"`
	MTime int64  `json:"mtime,omitempty"`
}

type startReq struct {
	Title   string  `json:"title"`
	Entries []Entry `json:"entries"`
}

const parallelFiles = 4

type Transfer struct {
	ID, Dir, Title string // Dir: "in" or "out"
	Files          int
	Total          int64
	Path           string // received: where it landed
	peer           Peer
	entries        []Entry
	notify         bool

	done atomic.Int64

	mu                sync.Mutex
	status, err       string
	started, finished time.Time
	remoteTID         string

	ctx    context.Context
	cancel context.CancelFunc
}

type TView struct {
	ID       string  `json:"id"`
	Dir      string  `json:"dir"`
	PeerName string  `json:"peer_name"`
	Title    string  `json:"title"`
	Files    int     `json:"files"`
	Total    int64   `json:"total"`
	Done     int64   `json:"done"`
	Status   string  `json:"status"`
	Err      string  `json:"error,omitempty"`
	Path     string  `json:"path,omitempty"`
	Elapsed  float64 `json:"elapsed"`
	Started  int64   `json:"started"`
	Ended    int64   `json:"ended,omitempty"`
}

func isFinal(s string) bool { return s == "done" || s == "failed" || s == "canceled" }

func (t *Transfer) setStatus(s, e string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if isFinal(t.status) {
		return false
	}
	t.status, t.err = s, e
	if isFinal(s) {
		t.finished = time.Now()
	}
	return true
}

func (t *Transfer) final() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return isFinal(t.status)
}

func (t *Transfer) setRemote(tid string) { t.mu.Lock(); t.remoteTID = tid; t.mu.Unlock() }
func (t *Transfer) remote() string       { t.mu.Lock(); defer t.mu.Unlock(); return t.remoteTID }

func (t *Transfer) view() TView {
	t.mu.Lock()
	defer t.mu.Unlock()
	end := time.Now()
	if !t.finished.IsZero() {
		end = t.finished
	}
	v := TView{ID: t.ID, Dir: t.Dir, PeerName: t.peer.Name, Title: t.Title, Files: t.Files, Total: t.Total,
		Done: t.done.Load(), Status: t.status, Err: t.err, Path: t.Path,
		Elapsed: end.Sub(t.started).Seconds(), Started: t.started.Unix()}
	if !t.finished.IsZero() {
		v.Ended = t.finished.Unix()
	}
	return v
}

func (a *Agent) addTransfer(t *Transfer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.transfers = append([]*Transfer{t}, a.transfers...)
	if len(a.transfers) > 60 {
		keep := a.transfers[:0]
		for i, x := range a.transfers {
			if i < 60 || !x.final() {
				keep = append(keep, x)
			}
		}
		a.transfers = keep
	}
}

func (a *Agent) findTransfer(id string) *Transfer {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range a.transfers {
		if t.ID == id {
			return t
		}
	}
	return nil
}

type countReader struct {
	r io.Reader
	t *Transfer
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
		c.t.done.Add(int64(n))
	}
	return n, err
}

type countWriter struct {
	w io.Writer
	t *Transfer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	if err := c.t.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	c.t.done.Add(int64(n))
	return n, err
}

type httpErr struct {
	code int
	msg  string
}

func (e *httpErr) Error() string { return e.msg }

func checkResp(resp *http.Response) error {
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 == 2 {
		return nil
	}
	msg := strings.TrimSpace(string(b))
	if msg == "" {
		msg = resp.Status
	}
	return &httpErr{resp.StatusCode, msg}
}

// ================= sending =================

func (a *Agent) resolvePeer(ref string) (Peer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ref == "" {
		var on []*Peer
		for _, p := range a.peers {
			if p.Paired && p.online() {
				on = append(on, p)
			}
		}
		switch len(on) {
		case 1:
			return *on[0], nil
		case 0:
			return Peer{}, errors.New("none of your other computers are online right now")
		default:
			return Peer{}, errors.New("more than one computer is online. Pick one: right-click the file > Send to > Beam - <computer>")
		}
	}
	if p := a.peers[ref]; p != nil && p.Paired {
		return *p, nil
	}
	for _, p := range a.peers {
		if p.Paired && strings.EqualFold(p.Name, ref) {
			return *p, nil
		}
	}
	return Peer{}, fmt.Errorf("unknown device %q", ref)
}

func (a *Agent) ensureOnline(p Peer) (Peer, error) {
	if p.online() {
		return p, nil
	}
	if p.Addr != "" {
		if _, ok, err := a.hello(p.Addr, p.Port); err == nil && ok {
			a.mu.Lock()
			if q := a.peers[p.ID]; q != nil {
				p = *q
			}
			a.mu.Unlock()
			return p, nil
		}
	}
	return p, fmt.Errorf("%s is offline (is it switched on and is Beam running there?)", p.Name)
}

var junkNames = map[string]bool{".DS_Store": true, "Thumbs.db": true, "desktop.ini": true, ".localized": true}

// collect expands files and folders into a flat list of entries.
func collect(paths []string) ([]Entry, []string, error) {
	var entries []Entry
	var srcs []string
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, nil, err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, nil, err
		}
		if !info.IsDir() {
			entries = append(entries, Entry{Path: filepath.Base(abs), Size: info.Size(), MTime: info.ModTime().Unix()})
			srcs = append(srcs, abs)
			continue
		}
		parent := filepath.Dir(abs)
		filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				log.Printf("skip %s: %v", path, err)
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if junkNames[d.Name()] {
				return nil
			}
			rel, err := filepath.Rel(parent, path)
			if err != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				entries = append(entries, Entry{Path: rel, Dir: true})
				srcs = append(srcs, "")
				return nil
			}
			fi, err := os.Stat(path) // follows symlinks
			if err != nil || !fi.Mode().IsRegular() {
				return nil
			}
			entries = append(entries, Entry{Path: rel, Size: fi.Size(), MTime: fi.ModTime().Unix()})
			srcs = append(srcs, path)
			return nil
		})
	}
	if len(entries) == 0 {
		return nil, nil, errors.New("nothing to send")
	}
	return entries, srcs, nil
}

func titleFor(entries []Entry) string {
	var tops []string
	seen := map[string]bool{}
	for _, e := range entries {
		top := strings.SplitN(e.Path, "/", 2)[0]
		if !seen[top] {
			seen[top] = true
			tops = append(tops, top)
		}
	}
	if len(tops) == 1 {
		return tops[0]
	}
	return fmt.Sprintf("%d items", len(tops))
}

func (a *Agent) newOut(p Peer, title string, entries []Entry) *Transfer {
	ctx, cancel := context.WithCancel(context.Background())
	t := &Transfer{ID: randHex(8), Dir: "out", Title: title, peer: p, entries: entries,
		status: "sending", started: time.Now(), ctx: ctx, cancel: cancel}
	for _, e := range entries {
		if !e.Dir {
			t.Files++
			t.Total += e.Size
		}
	}
	a.addTransfer(t)
	return t
}

func (a *Agent) startSend(ref string, paths []string, notify bool) (*Transfer, error) {
	if len(paths) == 0 {
		return nil, errors.New("nothing to send")
	}
	p, err := a.resolvePeer(ref)
	if err != nil {
		return nil, err
	}
	if p, err = a.ensureOnline(p); err != nil {
		return nil, err
	}
	entries, srcs, err := collect(paths)
	if err != nil {
		return nil, err
	}
	t := a.newOut(p, titleFor(entries), entries)
	t.notify = notify
	log.Printf("send %q (%d files, %s) to %s", t.Title, t.Files, humanSize(t.Total), p.Name)
	go a.runSend(t, srcs)
	return t, nil
}

func (a *Agent) peerReq(ctx context.Context, method string, p Peer, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, p.base()+path, body)
	if err != nil {
		return nil, err
	}
	a.signReq(req, path)
	return req, nil
}

func (a *Agent) remoteCall(ctx context.Context, p Peer, method, path string) error {
	req, err := a.peerReq(ctx, method, p, path, nil)
	if err != nil {
		return err
	}
	resp, err := a.xfer.Do(req)
	if err != nil {
		return err
	}
	return checkResp(resp)
}

func (a *Agent) remoteStart(ctx context.Context, p Peer, title string, entries []Entry) (string, error) {
	body, _ := json.Marshal(startReq{Title: title, Entries: entries})
	req, err := a.peerReq(ctx, "POST", p, "/api/peer/start", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.xfer.Do(req)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != 200 {
		return "", checkResp(resp)
	}
	defer resp.Body.Close()
	var out struct {
		TID string `json:"tid"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.TID == "" {
		return "", errors.New("bad reply from receiver")
	}
	return out.TID, nil
}

func (a *Agent) remoteAbort(p Peer, tid string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.remoteCall(ctx, p, "POST", "/api/peer/abort/"+tid)
}

// watchdog fails a transfer that makes no progress for a minute (sleeping laptop, cable pulled...).
func (a *Agent) watchdog(t *Transfer) {
	go func() {
		last, lastChange := t.done.Load(), time.Now()
		tk := time.NewTicker(3 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-tk.C:
			case <-t.ctx.Done():
				return
			}
			if t.final() {
				return
			}
			if d := t.done.Load(); d != last {
				last, lastChange = d, time.Now()
				continue
			}
			if time.Since(lastChange) > 60*time.Second {
				a.failOut(t, errors.New("connection lost (no progress for 60 s)"))
				return
			}
		}
	}()
}

func (a *Agent) failOut(t *Transfer, err error) {
	msg := err.Error()
	if errors.Is(err, context.Canceled) {
		msg = "canceled"
	}
	changed := t.setStatus("failed", msg)
	t.cancel()
	if tid := t.remote(); tid != "" {
		go a.remoteAbort(t.peer, tid)
	}
	if changed {
		log.Printf("send %q to %s failed: %s", t.Title, t.peer.Name, msg)
		if t.notify {
			notify("Beam: sending failed", t.Title+" to "+t.peer.Name+": "+msg)
		}
	}
}

func (a *Agent) runSend(t *Transfer, srcs []string) {
	p := t.peer
	sctx, scancel := context.WithTimeout(t.ctx, 60*time.Second)
	tid, err := a.remoteStart(sctx, p, t.Title, t.entries)
	scancel()
	if err != nil {
		a.failOut(t, err)
		return
	}
	t.setRemote(tid)
	a.watchdog(t)

	var once sync.Once
	var firstErr error
	fail := func(err error) { once.Do(func() { firstErr = err; t.cancel() }) }
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < parallelFiles; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if t.ctx.Err() != nil {
					continue
				}
				if err := a.sendFileRetry(t, tid, i, srcs[i]); err != nil {
					fail(err)
				}
			}
		}()
	}
feed:
	for i, e := range t.entries {
		if e.Dir {
			continue
		}
		select {
		case jobs <- i:
		case <-t.ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if firstErr == nil && t.ctx.Err() != nil {
		firstErr = t.ctx.Err()
	}
	if firstErr != nil {
		a.failOut(t, firstErr)
		return
	}
	fctx, fcancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer fcancel()
	if err := a.remoteCall(fctx, p, "POST", "/api/peer/finish/"+tid); err != nil {
		a.failOut(t, err)
		return
	}
	t.setStatus("done", "")
	t.cancel()
	v := t.view()
	log.Printf("sent %q to %s: %s in %.1fs", t.Title, p.Name, humanSize(t.Total), v.Elapsed)
	if t.notify {
		notify("Sent "+t.Title, "to "+p.Name)
	}
}

func (a *Agent) sendFileRetry(t *Transfer, tid string, idx int, src string) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt) * time.Second):
			case <-t.ctx.Done():
				return t.ctx.Err()
			}
		}
		err = a.sendFile(t, tid, idx, src)
		if err == nil || t.ctx.Err() != nil {
			return err
		}
		var he *httpErr
		if errors.As(err, &he) && he.code >= 400 && he.code < 500 {
			return err
		}
		log.Printf("retrying %s: %v", t.entries[idx].Path, err)
	}
	return err
}

func (a *Agent) sendFile(t *Transfer, tid string, idx int, src string) error {
	e := t.entries[idx]
	f, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("%s: %w", e.Path, err)
	}
	defer f.Close()
	cr := &countReader{r: io.LimitReader(f, e.Size), t: t}
	var body io.Reader = cr
	if e.Size == 0 {
		body = http.NoBody
	}
	path := fmt.Sprintf("/api/peer/file/%s/%d", tid, idx)
	req, err := a.peerReq(t.ctx, "PUT", t.peer, path, body)
	if err != nil {
		return err
	}
	req.ContentLength = e.Size
	resp, err := a.xfer.Do(req)
	if err == nil {
		err = checkResp(resp)
	}
	if err != nil {
		t.done.Add(-cr.n)
		return err
	}
	return nil
}

// ================= receiving =================

type Incoming struct {
	t          *Transfer
	entries    []Entry
	dests      []string
	mu         sync.Mutex
	complete   []bool
	lastDone   int64
	lastChange time.Time
}

var badChars = strings.NewReplacer(":", "_", "*", "_", "?", "_", `"`, "_", "<", "_", ">", "_", "|", "_")

var reservedWin = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true}

// cleanRel turns a sender-supplied relative path into safe path components.
func cleanRel(p string) ([]string, error) {
	p = strings.ReplaceAll(p, "\\", "/")
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." {
			continue
		}
		if s == ".." {
			return nil, errors.New("bad path")
		}
		s = badChars.Replace(s)
		s = strings.Map(func(r rune) rune {
			if r < 32 {
				return '_'
			}
			return r
		}, s)
		s = strings.TrimRight(s, " .")
		if s == "" {
			s = "_"
		}
		base := strings.ToUpper(strings.SplitN(s, ".", 2)[0])
		if reservedWin[base] {
			s = "_" + s
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, errors.New("empty path")
	}
	return out, nil
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func uniqueName(root, name string, isFile bool, used map[string]bool) string {
	stem, ext := name, ""
	if isFile {
		if dot := strings.LastIndex(name, "."); dot > 0 {
			stem, ext = name[:dot], name[dot:]
		}
	}
	for i := 0; ; i++ {
		cand := name
		if i > 0 {
			cand = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if used[strings.ToLower(cand)] || exists(filepath.Join(root, cand)) || exists(filepath.Join(root, cand+".beampart")) {
			continue
		}
		used[strings.ToLower(cand)] = true
		return cand
	}
}

func (a *Agent) downloadDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.DownloadDir
}

func (a *Agent) hStart(w http.ResponseWriter, r *http.Request) {
	var req startReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<20)).Decode(&req); err != nil || len(req.Entries) == 0 {
		http.Error(w, "bad request", 400)
		return
	}
	root := a.downloadDir()
	if err := os.MkdirAll(root, 0755); err != nil {
		http.Error(w, "can't create download folder: "+err.Error(), 500)
		return
	}
	parsed := make([][]string, len(req.Entries))
	for i, e := range req.Entries {
		parts, err := cleanRel(e.Path)
		if err != nil || e.Size < 0 {
			http.Error(w, "bad path "+e.Path, 400)
			return
		}
		parsed[i] = parts
	}
	tops := map[string]string{}
	var topOrder []string
	used := map[string]bool{}
	for i, parts := range parsed {
		if _, ok := tops[parts[0]]; !ok {
			tops[parts[0]] = uniqueName(root, parts[0], len(parts) == 1 && !req.Entries[i].Dir, used)
			topOrder = append(topOrder, parts[0])
		}
	}
	dests := make([]string, len(parsed))
	for i, parts := range parsed {
		elems := append([]string{root, tops[parts[0]]}, parts[1:]...)
		dests[i] = filepath.Join(elems...)
		dir := dests[i]
		if !req.Entries[i].Dir {
			dir = filepath.Dir(dir)
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
	}
	peerID := r.Header.Get("X-Beam-Id")
	a.mu.Lock()
	var peer Peer
	if p := a.peers[peerID]; p != nil {
		peer = *p
	}
	a.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	t := &Transfer{ID: randHex(8), Dir: "in", Title: req.Title, peer: peer, status: "receiving",
		started: time.Now(), ctx: ctx, cancel: cancel, Path: root}
	if len(topOrder) == 1 {
		t.Title = tops[topOrder[0]]
		t.Path = filepath.Join(root, tops[topOrder[0]])
	}
	for _, e := range req.Entries {
		if !e.Dir {
			t.Files++
			t.Total += e.Size
		}
	}
	inc := &Incoming{t: t, entries: req.Entries, dests: dests, complete: make([]bool, len(req.Entries)), lastChange: time.Now()}
	a.mu.Lock()
	a.incoming[t.ID] = inc
	a.mu.Unlock()
	a.addTransfer(t)
	log.Printf("receiving %q (%d files, %s) from %s", t.Title, t.Files, humanSize(t.Total), peer.Name)
	writeJSON(w, map[string]string{"tid": t.ID})
}

func (a *Agent) getIncoming(tid string) *Incoming {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.incoming[tid]
}

func (a *Agent) takeIncoming(tid string) *Incoming {
	a.mu.Lock()
	defer a.mu.Unlock()
	inc := a.incoming[tid]
	delete(a.incoming, tid)
	return inc
}

var bufPool = sync.Pool{New: func() any { b := make([]byte, 1<<20); return &b }}

func (a *Agent) hFile(w http.ResponseWriter, r *http.Request) {
	inc := a.getIncoming(r.PathValue("tid"))
	if inc == nil {
		http.Error(w, "unknown or finished transfer", 404)
		return
	}
	var idx int
	if _, err := fmt.Sscanf(r.PathValue("idx"), "%d", &idx); err != nil || idx < 0 || idx >= len(inc.entries) || inc.entries[idx].Dir {
		http.Error(w, "bad file index", 400)
		return
	}
	e := inc.entries[idx]
	if r.ContentLength != e.Size {
		http.Error(w, "size mismatch", 400)
		return
	}
	dest := inc.dests[idx]
	part := dest + ".beampart"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	cw := &countWriter{w: f, t: inc.t}
	bp := bufPool.Get().(*[]byte)
	n, err := io.CopyBuffer(cw, io.LimitReader(r.Body, e.Size), *bp)
	bufPool.Put(bp)
	cerr := f.Close()
	if err == nil && n != e.Size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = cerr
	}
	if err == nil {
		os.Remove(dest)
		err = os.Rename(part, dest)
	}
	if err != nil {
		inc.t.done.Add(-cw.n)
		os.Remove(part)
		http.Error(w, err.Error(), 500)
		return
	}
	if e.MTime > 0 {
		mt := time.Unix(e.MTime, 0)
		os.Chtimes(dest, mt, mt)
	}
	inc.mu.Lock()
	inc.complete[idx] = true
	inc.mu.Unlock()
	w.WriteHeader(204)
}

func (a *Agent) hFinish(w http.ResponseWriter, r *http.Request) {
	tid := r.PathValue("tid")
	inc := a.getIncoming(tid)
	if inc == nil {
		http.Error(w, "unknown or finished transfer", 404)
		return
	}
	inc.mu.Lock()
	all := true
	for i, e := range inc.entries {
		if !e.Dir && !inc.complete[i] {
			all = false
			break
		}
	}
	inc.mu.Unlock()
	if !all {
		http.Error(w, "not all files arrived", 409)
		return
	}
	a.takeIncoming(tid)
	t := inc.t
	t.setStatus("done", "")
	t.cancel()
	v := t.view()
	log.Printf("received %q from %s: %s in %.1fs", t.Title, t.peer.Name, humanSize(t.Total), v.Elapsed)
	notify("Received "+t.Title, humanSize(t.Total)+" from "+t.peer.Name)
	w.WriteHeader(204)
}

func (a *Agent) hAbort(w http.ResponseWriter, r *http.Request) {
	if inc := a.takeIncoming(r.PathValue("tid")); inc != nil {
		a.cleanupIncoming(inc, "canceled", "canceled by sender")
	}
	w.WriteHeader(204)
}

func (a *Agent) cleanupIncoming(inc *Incoming, status, msg string) {
	inc.t.setStatus(status, msg)
	inc.t.cancel()
	inc.mu.Lock()
	defer inc.mu.Unlock()
	for i, e := range inc.entries {
		if !e.Dir && !inc.complete[i] {
			os.Remove(inc.dests[i] + ".beampart")
		}
	}
}

// ================= browser relay =================
// The web page can't read file paths, so it streams each dropped file to the
// local agent, which pipes it straight through to the other computer.

func (a *Agent) hRelayStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Peer    string  `json:"peer"`
		Title   string  `json:"title"`
		Entries []Entry `json:"entries"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<20)).Decode(&req); err != nil || len(req.Entries) == 0 {
		http.Error(w, "bad request", 400)
		return
	}
	p, err := a.resolvePeer(req.Peer)
	if err == nil {
		p, err = a.ensureOnline(p)
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if req.Title == "" {
		req.Title = titleFor(req.Entries)
	}
	t := a.newOut(p, req.Title, req.Entries)
	sctx, cancel := context.WithTimeout(t.ctx, 60*time.Second)
	tid, err := a.remoteStart(sctx, p, t.Title, t.entries)
	cancel()
	if err != nil {
		a.failOut(t, err)
		http.Error(w, err.Error(), 502)
		return
	}
	t.setRemote(tid)
	a.watchdog(t)
	log.Printf("send %q (%d files, %s) to %s via window", t.Title, t.Files, humanSize(t.Total), p.Name)
	writeJSON(w, map[string]string{"id": t.ID})
}

func (a *Agent) hRelayFile(w http.ResponseWriter, r *http.Request) {
	t := a.findTransfer(r.PathValue("id"))
	if t == nil || t.Dir != "out" || t.remote() == "" {
		http.Error(w, "unknown transfer", 404)
		return
	}
	if t.final() {
		http.Error(w, "transfer "+t.view().Status, 409)
		return
	}
	var idx int
	if _, err := fmt.Sscanf(r.PathValue("idx"), "%d", &idx); err != nil || idx < 0 || idx >= len(t.entries) || t.entries[idx].Dir {
		http.Error(w, "bad file index", 400)
		return
	}
	e := t.entries[idx]
	if r.ContentLength != e.Size {
		http.Error(w, "size mismatch", 400)
		return
	}
	cr := &countReader{r: r.Body, t: t}
	var body io.Reader = cr
	if e.Size == 0 {
		body = http.NoBody
	}
	path := fmt.Sprintf("/api/peer/file/%s/%d", t.remote(), idx)
	req, err := a.peerReq(t.ctx, "PUT", t.peer, path, body)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	req.ContentLength = e.Size
	resp, err := a.xfer.Do(req)
	if err == nil {
		err = checkResp(resp)
	}
	if err != nil {
		t.done.Add(-cr.n)
		if t.ctx.Err() != nil {
			http.Error(w, "canceled", 409)
			return
		}
		http.Error(w, err.Error(), 502)
		return
	}
	w.WriteHeader(204)
}

func (a *Agent) hRelayFinish(w http.ResponseWriter, r *http.Request) {
	t := a.findTransfer(r.PathValue("id"))
	if t == nil || t.Dir != "out" || t.remote() == "" {
		http.Error(w, "unknown transfer", 404)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := a.remoteCall(ctx, t.peer, "POST", "/api/peer/finish/"+t.remote()); err != nil {
		a.failOut(t, err)
		http.Error(w, err.Error(), 502)
		return
	}
	t.setStatus("done", "")
	t.cancel()
	v := t.view()
	log.Printf("sent %q to %s: %s in %.1fs", t.Title, t.peer.Name, humanSize(t.Total), v.Elapsed)
	w.WriteHeader(204)
}

func (a *Agent) hCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t := a.findTransfer(id)
	if t == nil {
		http.Error(w, "unknown transfer", 404)
		return
	}
	if t.Dir == "out" {
		t.setStatus("canceled", "")
		t.cancel()
		if tid := t.remote(); tid != "" {
			go a.remoteAbort(t.peer, tid)
		}
	} else if inc := a.takeIncoming(id); inc != nil {
		a.cleanupIncoming(inc, "canceled", "")
	}
	w.WriteHeader(204)
}
