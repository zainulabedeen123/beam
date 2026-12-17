package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Sharing text and links: a small signed message to a paired computer. The
// receiver shows it in its window, notifies, and (by default) puts it on the clipboard.

const maxText = 256 << 10 // 256 KB of text is plenty; use files for more
const keepTexts = 50

type TextMsg struct {
	ID       string `json:"id"`
	Dir      string `json:"dir"` // "in" or "out"
	PeerID   string `json:"peer_id"`
	PeerName string `json:"peer_name"`
	Text     string `json:"text"`
	Link     bool   `json:"link"`
	At       int64  `json:"at"`
	Status   string `json:"status"` // out: sending, sent, failed; in: received
	Error    string `json:"error,omitempty"`
	Copied   bool   `json:"copied,omitempty"`
}

var linkRe = regexp.MustCompile(`(?i)^(https?://|www\.)\S+$`)

func isLink(s string) bool { return linkRe.MatchString(strings.TrimSpace(s)) }

func (a *Agent) addText(m *TextMsg) {
	a.mu.Lock()
	a.texts = append([]*TextMsg{m}, a.texts...)
	if len(a.texts) > keepTexts {
		a.texts = a.texts[:keepTexts]
	}
	a.mu.Unlock()
}

func (a *Agent) textViews() []TextMsg {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]TextMsg, len(a.texts))
	for i, m := range a.texts {
		out[i] = *m
	}
	return out
}

func checkText(s string) (string, error) {
	if strings.TrimSpace(s) == "" {
		return "", errors.New("nothing to send: the text is empty")
	}
	if len(s) > maxText {
		return "", errors.New("that text is too long (over 256 KB); save it in a file and send the file")
	}
	if !utf8.ValidString(s) {
		return "", errors.New("the text isn't valid UTF-8")
	}
	return s, nil
}

// sendText sends text to a paired computer and waits for it to arrive.
func (a *Agent) sendText(ref, text string) (*TextMsg, error) {
	text, err := checkText(text)
	if err != nil {
		return nil, err
	}
	p, err := a.resolvePeer(ref)
	if err != nil {
		return nil, err
	}
	if p, err = a.ensureOnline(p); err != nil {
		return nil, err
	}
	m := &TextMsg{ID: randHex(8), Dir: "out", PeerID: p.ID, PeerName: p.Name, Text: text,
		Link: isLink(text), At: time.Now().Unix(), Status: "sending"}
	a.addText(m)
	body, _ := json.Marshal(map[string]string{"id": m.ID, "text": text})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := a.peerReq(ctx, "POST", p, "/api/peer/text", bytes.NewReader(body))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		var resp *http.Response
		if resp, err = a.xfer.Do(req); err == nil {
			err = checkResp(resp)
		}
	}
	a.mu.Lock()
	if err != nil {
		m.Status, m.Error = "failed", err.Error()
	} else {
		m.Status = "sent"
	}
	a.mu.Unlock()
	if err != nil {
		log.Printf("text to %s failed: %v", p.Name, err)
		return m, err
	}
	log.Printf("sent %d characters of text to %s", utf8.RuneCountInString(text), p.Name)
	return m, nil
}

func (a *Agent) hPeerText(w http.ResponseWriter, r *http.Request) {
	in, _, _ := a.verifyReq(r) // peerAuth already checked the signature
	var req struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxText+4096)).Decode(&req); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	text, err := checkText(req.Text)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	a.mu.Lock()
	name := in.Name
	if p := a.peers[in.ID]; p != nil && p.Name != "" {
		name = p.Name
	}
	for _, m := range a.texts { // a retried request: already have it
		if m.Dir == "in" && m.PeerID == in.ID && m.ID == req.ID && req.ID != "" {
			a.mu.Unlock()
			w.WriteHeader(204)
			return
		}
	}
	autoCopy := !a.cfg.NoAutoCopy
	a.mu.Unlock()
	m := &TextMsg{ID: req.ID, Dir: "in", PeerID: in.ID, PeerName: name, Text: text,
		Link: isLink(text), At: time.Now().Unix(), Status: "received"}
	if m.ID == "" {
		m.ID = randHex(8)
	}
	if autoCopy && setClipboard(text) == nil {
		m.Copied = true
	}
	a.addText(m)
	w.WriteHeader(204)
	log.Printf("received %d characters of text from %s", utf8.RuneCountInString(text), name)
	what := "Text"
	if m.Link {
		what = "Link"
	}
	msg := preview(text, 120)
	if m.Copied {
		msg += "\n(copied to clipboard)"
	}
	notify(what+" from "+name, msg)
}

func preview(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func (a *Agent) hSendText(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Peer string `json:"peer"`
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxText+4096)).Decode(&req); err != nil {
		http.Error(w, "that text is too long (over 256 KB); save it in a file and send the file", 400)
		return
	}
	m, err := a.sendText(req.Peer, req.Text)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, m)
}

func (a *Agent) hCopyText(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	readJSON(r, &req)
	a.mu.Lock()
	var text string
	for _, m := range a.texts {
		if m.ID == req.ID {
			text = m.Text
		}
	}
	a.mu.Unlock()
	if text == "" {
		http.Error(w, "that text is no longer here", 404)
		return
	}
	if err := setClipboard(text); err != nil {
		http.Error(w, "could not copy: "+err.Error(), 500)
		return
	}
	w.WriteHeader(204)
}

func (a *Agent) hClearTexts(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	keep := a.texts[:0]
	for _, m := range a.texts {
		if m.Status == "sending" {
			keep = append(keep, m)
		}
	}
	a.texts = keep
	a.mu.Unlock()
	w.WriteHeader(204)
}

// sendClipboard sends the clipboard text to the only other computer online (tray menu).
func (a *Agent) sendClipboard() {
	text, err := getClipboard()
	if err != nil || strings.TrimSpace(text) == "" {
		notify("Beam", "The clipboard has no text to send.")
		return
	}
	var online []Peer
	a.mu.Lock()
	for _, p := range a.peers {
		if p.Paired && p.online() {
			online = append(online, *p)
		}
	}
	a.mu.Unlock()
	if len(online) != 1 {
		openUI() // pick the computer in the window
		return
	}
	if _, err := a.sendText(online[0].ID, text); err != nil {
		notify("Beam: could not send", err.Error())
		return
	}
	notify("Sent to "+online[0].Name, preview(text, 120))
}
