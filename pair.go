package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"
)

// One-click pairing.
//
// Computer A (the one where you click "Pair") asks computer B to pair. Both make
// an X25519 key pair; B shows "A wants to pair" with a 6-digit code derived from
// both public keys, A shows the same code. When you accept on B, B sends its
// group key to A encrypted with the shared X25519 secret, and A joins B's group.
// A man in the middle would produce different codes on the two screens.
//
// If A was already paired with other computers, A tells them the new key
// (encrypted and signed with the old one), so the whole group moves together.
// A computer that was offline then catches up later: when it shows up with the
// old key, a member that remembers the old key sends it the new one.

const pairTTL = 2 * time.Minute

type pairIn struct {
	RID     string
	From    Ident
	Addr    string
	PubA    []byte
	Priv    *ecdh.PrivateKey
	SAS     string
	Created time.Time
	State   string // pending, accepted, declined
	Box     string
}

type pairOut struct {
	RID      string
	PeerID   string
	PeerName string
	Addr     string
	Port     int
	SAS      string
	State    string // waiting, accepted, declined, failed, canceled
	Err      string
	Started  time.Time
}

type PairInView struct {
	RID  string `json:"rid"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Addr string `json:"addr"`
	SAS  string `json:"sas"`
}

type PairOutView struct {
	PeerName string `json:"peer_name"`
	SAS      string `json:"sas"`
	State    string `json:"state"`
	Err      string `json:"error,omitempty"`
}

func sasCode(pubA, pubB []byte) string {
	h := sha256.Sum256(append(append([]byte("beam-sas-v1|"), pubA...), pubB...))
	n := binary.BigEndian.Uint32(h[:4]) % 1000000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

func deriveKey(label string, parts ...[]byte) []byte {
	h := sha256.New()
	h.Write([]byte(label))
	for _, p := range parts {
		h.Write([]byte{0x1f})
		h.Write(p)
	}
	return h.Sum(nil)
}

func seal(key, plain []byte) (string, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, plain, nil)), nil
}

func unseal(key []byte, box string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(box)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	if len(raw) < g.NonceSize() {
		return nil, errors.New("short box")
	}
	return g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
}

type keyPayload struct {
	Key string `json:"key"`
}

// ---- requester side (local API) ----

func (a *Agent) hPairStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	readJSON(r, &req)
	a.mu.Lock()
	p := a.peers[req.ID]
	var addr string
	var port int
	var name string
	if p != nil {
		addr, port, name = p.Addr, p.Port, p.Name
	}
	ok := p != nil && p.online() && !p.Paired
	a.mu.Unlock()
	if !ok {
		http.Error(w, "that computer isn't available to pair right now", 400)
		return
	}
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	pubA := priv.PublicKey().Bytes()
	body, _ := json.Marshal(map[string]any{"ident": a.makeIdent("pair"), "pub": base64.StdEncoding.EncodeToString(pubA)})
	resp, err := a.quick.Post("http://"+net.JoinHostPort(addr, strconv.Itoa(port))+"/api/peer/pair/request", "application/json", bytes.NewReader(body))
	if err != nil {
		http.Error(w, "couldn't reach "+name+": "+err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		http.Error(w, name+" refused: "+string(bytes.TrimSpace(msg)), 502)
		return
	}
	var out struct {
		RID string `json:"rid"`
		Pub string `json:"pub"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&out); err != nil {
		http.Error(w, "unexpected answer from "+name, 502)
		return
	}
	pubB, err := base64.StdEncoding.DecodeString(out.Pub)
	if err != nil || len(pubB) != 32 || out.RID == "" {
		http.Error(w, "unexpected answer from "+name, 502)
		return
	}
	po := &pairOut{RID: out.RID, PeerID: req.ID, PeerName: name, Addr: addr, Port: port,
		SAS: sasCode(pubA, pubB), State: "waiting", Started: time.Now()}
	a.mu.Lock()
	if old := a.pairOutgoing; old != nil && old.State == "waiting" {
		old.State = "canceled"
	}
	a.pairOutgoing = po
	a.mu.Unlock()
	log.Printf("pairing: asked %s (%s), code %s", name, addr, po.SAS)
	go a.pairWait(po, priv, pubA, pubB)
	writeJSON(w, map[string]string{"sas": po.SAS})
}

func (a *Agent) pairState(po *pairOut) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return po.State
}

func (a *Agent) setPairState(po *pairOut, state, errMsg string) {
	a.mu.Lock()
	po.State, po.Err = state, errMsg
	a.mu.Unlock()
}

func (a *Agent) pairWait(po *pairOut, priv *ecdh.PrivateKey, pubA, pubB []byte) {
	base := "http://" + net.JoinHostPort(po.Addr, strconv.Itoa(po.Port))
	deadline := time.Now().Add(pairTTL)
	fails := 0
	for time.Now().Before(deadline) {
		time.Sleep(900 * time.Millisecond)
		if a.pairState(po) != "waiting" {
			a.quick.Post(base+"/api/peer/pair/cancel/"+po.RID, "application/json", nil)
			return
		}
		resp, err := a.quick.Get(base + "/api/peer/pair/status/" + po.RID)
		if err != nil {
			if fails++; fails > 20 {
				a.setPairState(po, "failed", "lost the connection to "+po.PeerName)
				return
			}
			continue
		}
		fails = 0
		var st struct {
			State string `json:"state"`
			Box   string `json:"box"`
		}
		json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&st)
		resp.Body.Close()
		switch st.State {
		case "pending":
			continue
		case "declined":
			a.setPairState(po, "declined", "")
			return
		case "accepted":
			shared, err := priv.ECDH(mustX25519(pubB))
			if err != nil {
				a.setPairState(po, "failed", err.Error())
				return
			}
			plain, err := unseal(deriveKey("beam-pair-v1", shared, pubA, pubB), st.Box)
			var kp keyPayload
			if err == nil {
				err = json.Unmarshal(plain, &kp)
			}
			if err != nil || len(normKey(kp.Key)) != 16 {
				a.setPairState(po, "failed", "the answer could not be decrypted")
				return
			}
			a.adoptKey(normKey(kp.Key), "paired with "+po.PeerName)
			a.setPairState(po, "accepted", "")
			for i := 0; i < 5; i++ {
				if _, ok, _ := a.hello(po.Addr, po.Port); ok {
					break
				}
				time.Sleep(time.Second)
			}
			return
		default:
			a.setPairState(po, "failed", po.PeerName+" no longer has this request")
			return
		}
	}
	a.setPairState(po, "failed", po.PeerName+" didn't answer in time")
}

func mustX25519(b []byte) *ecdh.PublicKey {
	k, err := ecdh.X25519().NewPublicKey(b)
	if err != nil {
		k, _ = ecdh.X25519().NewPublicKey(make([]byte, 32))
	}
	return k
}

func (a *Agent) hPairCancel(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	if po := a.pairOutgoing; po != nil {
		if po.State == "waiting" {
			po.State = "canceled"
		} else {
			a.pairOutgoing = nil
		}
	}
	a.mu.Unlock()
	w.WriteHeader(204)
}

// ---- acceptor side ----

func (a *Agent) hPeerPairRequest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Ident Ident  `json:"ident"`
		Pub   string `json:"pub"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&req); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	pubA, err := base64.StdEncoding.DecodeString(req.Pub)
	if err != nil || len(pubA) != 32 || req.Ident.ID == "" || req.Ident.App != "beam" {
		http.Error(w, "bad request", 400)
		return
	}
	if _, err := ecdh.X25519().NewPublicKey(pubA); err != nil {
		http.Error(w, "bad key", 400)
		return
	}
	myID, _, _ := a.me()
	if req.Ident.ID == myID {
		http.Error(w, "that's this computer", 400)
		return
	}
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	pubB := priv.PublicKey().Bytes()
	pi := &pairIn{RID: randHex(16), From: req.Ident, Addr: remoteIP(r), PubA: pubA, Priv: priv,
		SAS: sasCode(pubA, pubB), Created: time.Now(), State: "pending"}
	pi.From.Name = cleanName(pi.From.Name)
	a.mu.Lock()
	pending := 0
	for rid, x := range a.pairIn {
		if x.From.ID == pi.From.ID && x.State == "pending" {
			delete(a.pairIn, rid) // a newer request from the same computer replaces the old one
			continue
		}
		if x.State == "pending" {
			pending++
		}
	}
	if pending >= 5 {
		a.mu.Unlock()
		http.Error(w, "too many pairing requests, try again in a minute", 429)
		return
	}
	a.pairIn[pi.RID] = pi
	a.mu.Unlock()
	a.observe(req.Ident, pi.Addr, a.checkIdent("pair", req.Ident))
	log.Printf("pairing: %s (%s) asks to pair, code %s", pi.From.Name, pi.Addr, pi.SAS)
	notify("Beam: pairing request", pi.From.Name+" wants to connect. Open Beam to accept.")
	a.onPairRequest()
	writeJSON(w, map[string]string{"rid": pi.RID, "pub": base64.StdEncoding.EncodeToString(pubB)})
}

func (a *Agent) hPeerPairStatus(w http.ResponseWriter, r *http.Request) {
	rid := r.PathValue("rid")
	a.mu.Lock()
	pi := a.pairIn[rid]
	var state, box string
	if pi != nil {
		state, box = pi.State, pi.Box
	}
	a.mu.Unlock()
	if pi == nil {
		writeJSON(w, map[string]string{"state": "gone"})
		return
	}
	writeJSON(w, map[string]string{"state": state, "box": box})
}

func (a *Agent) hPeerPairCancel(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	if pi := a.pairIn[r.PathValue("rid")]; pi != nil && pi.State == "pending" {
		delete(a.pairIn, pi.RID)
	}
	a.mu.Unlock()
	w.WriteHeader(204)
}

func (a *Agent) hPairRespond(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RID    string `json:"rid"`
		Accept bool   `json:"accept"`
	}
	readJSON(r, &req)
	a.mu.Lock()
	pi := a.pairIn[req.RID]
	if pi == nil || pi.State != "pending" {
		a.mu.Unlock()
		http.Error(w, "this request has expired; ask again from the other computer", 410)
		return
	}
	if !req.Accept {
		pi.State = "declined"
		a.mu.Unlock()
		w.WriteHeader(204)
		return
	}
	key := a.cfg.Key
	a.mu.Unlock()
	shared, err := pi.Priv.ECDH(mustX25519(pi.PubA))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	plain, _ := json.Marshal(keyPayload{Key: key})
	box, err := seal(deriveKey("beam-pair-v1", shared, pi.PubA, pi.Priv.PublicKey().Bytes()), plain)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	a.mu.Lock()
	pi.State, pi.Box = "accepted", box
	addr, port, name := pi.Addr, pi.From.Port, pi.From.Name
	a.mu.Unlock()
	log.Printf("pairing: accepted %s", name)
	go func() { // the other side joins within a second or two; say hello so both show it at once
		for i := 0; i < 8; i++ {
			time.Sleep(1500 * time.Millisecond)
			if _, ok, _ := a.hello(addr, port); ok {
				return
			}
		}
	}()
	w.WriteHeader(204)
}

func (a *Agent) pairViews() ([]PairInView, *PairOutView) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ins := []PairInView{}
	for _, pi := range a.pairIn {
		if pi.State == "pending" {
			ins = append(ins, PairInView{RID: pi.RID, Name: pi.From.Name, OS: pi.From.OS, Addr: pi.Addr, SAS: pi.SAS})
		}
	}
	var out *PairOutView
	if po := a.pairOutgoing; po != nil {
		out = &PairOutView{PeerName: po.PeerName, SAS: po.SAS, State: po.State, Err: po.Err}
	}
	return ins, out
}

func (a *Agent) expirePairs() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for rid, pi := range a.pairIn {
		if time.Since(pi.Created) > pairTTL+30*time.Second {
			delete(a.pairIn, rid)
		}
	}
	if po := a.pairOutgoing; po != nil && po.State != "waiting" && time.Since(po.Started) > pairTTL+time.Minute {
		a.pairOutgoing = nil
	}
}

// ---- group key changes ----

// adoptKey makes this computer join the group with newKey and moves the
// computers it was paired with along to the new group.
func (a *Agent) adoptKey(newKey, reason string) {
	type target struct {
		addr string
		port int
	}
	a.mu.Lock()
	old := a.cfg.Key
	if newKey == old {
		a.mu.Unlock()
		return
	}
	var olds []target
	for _, p := range a.peers {
		if p.Paired && p.Addr != "" {
			olds = append(olds, target{p.Addr, p.Port})
		}
		p.Paired = false
		p.LastVerified = time.Time{}
	}
	prev := []string{old}
	for _, k := range a.cfg.PrevKeys {
		if k != old && k != newKey && len(prev) < 4 {
			prev = append(prev, k)
		}
	}
	a.cfg.PrevKeys = prev
	a.cfg.Key = newKey
	var all []target
	for _, p := range a.peers {
		if p.Addr != "" {
			all = append(all, target{p.Addr, p.Port})
		}
	}
	a.mu.Unlock()
	log.Printf("joined a new group (%s)", reason)
	a.saveConfig()
	a.refreshIntegration()
	for _, t := range olds {
		a.sendRekey(t.addr, t.port, old, newKey)
	}
	for _, t := range all {
		go a.hello(t.addr, t.port)
	}
	go a.sweep()
}

func (a *Agent) sendRekey(addr string, port int, oldKey, newKey string) {
	plain, _ := json.Marshal(keyPayload{Key: newKey})
	box, err := seal(deriveKey("beam-rekey-v1", []byte(oldKey)), plain)
	if err != nil {
		return
	}
	body, _ := json.Marshal(map[string]string{"box": box})
	path := "/api/peer/rekey"
	req, err := http.NewRequest("POST", "http://"+net.JoinHostPort(addr, strconv.Itoa(port))+path, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	a.signReqWith(req, path, oldKey)
	resp, err := a.quick.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		log.Printf("moved %s to the new group", addr)
	}
}

func (a *Agent) hPeerRekey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Box string `json:"box"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	_, _, key := a.me()
	plain, err := unseal(deriveKey("beam-rekey-v1", []byte(key)), req.Box)
	var kp keyPayload
	if err == nil {
		err = json.Unmarshal(plain, &kp)
	}
	k := normKey(kp.Key)
	if err != nil || len(k) != 16 {
		http.Error(w, "bad request", 400)
		return
	}
	w.WriteHeader(204)
	go a.adoptKey(k, "the group changed")
}

// maybeRekey: a device signed with a key this group used before. Send it the
// current key, so a computer that was offline during a group change catches up.
func (a *Agent) maybeRekey(kind string, in Ident, addr string, port int) {
	if in.Sig == "" || addr == "" || port <= 0 {
		return
	}
	a.mu.Lock()
	cur := a.cfg.Key
	prev := append([]string(nil), a.cfg.PrevKeys...)
	last := a.rekeyAt[in.ID]
	a.mu.Unlock()
	if time.Since(last) < time.Minute {
		return
	}
	for _, k := range prev {
		if hmac.Equal([]byte(identSig(k, kind, in)), []byte(in.Sig)) {
			a.mu.Lock()
			a.rekeyAt[in.ID] = time.Now()
			a.mu.Unlock()
			go a.sendRekey(addr, port, k, cur)
			return
		}
	}
}
