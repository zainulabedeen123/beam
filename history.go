package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Every finished transfer (done, failed or canceled) is written to
// history.json, so the History view survives restarts and updates. The main
// window only shows what is running plus the last few finished transfers.

const (
	historyMax  = 1000 // entries kept on disk
	recentShown = 3    // finished transfers shown in the main window
)

type history struct {
	mu        sync.Mutex
	items     []TView // newest first
	logged    map[string]bool
	clearedAt int64 // "Clear" in the main window hides older ones there (not from History)
	saveMu    sync.Mutex
}

func historyPath() string { return filepath.Join(homeDir(), "history.json") }

func (a *Agent) loadHistory() {
	a.hist.logged = map[string]bool{}
	b, err := os.ReadFile(historyPath())
	if err != nil {
		return
	}
	var items []TView
	if err := json.Unmarshal(b, &items); err != nil {
		log.Printf("history: %v (starting a new one)", err)
		return
	}
	a.hist.items = items
	for _, it := range items {
		a.hist.logged[it.ID] = true
	}
}

// logFinished copies newly finished transfers into the history and saves it.
func (a *Agent) logFinished() {
	a.mu.Lock()
	var add []TView
	for _, t := range a.transfers {
		if t.final() {
			v := t.view()
			add = append(add, v)
		}
	}
	a.mu.Unlock()
	h := &a.hist
	h.mu.Lock()
	changed := false
	for _, v := range add {
		if h.logged[v.ID] {
			continue
		}
		h.logged[v.ID] = true
		h.items = append(h.items, v)
		changed = true
	}
	if changed {
		sort.SliceStable(h.items, func(i, j int) bool { return h.items[i].Ended > h.items[j].Ended })
		if len(h.items) > historyMax {
			for _, old := range h.items[historyMax:] {
				delete(h.logged, old.ID)
			}
			h.items = h.items[:historyMax]
		}
	}
	snap := append([]TView(nil), h.items...)
	h.mu.Unlock()
	if changed {
		a.saveHistory(snap)
	}
}

func (a *Agent) saveHistory(items []TView) {
	a.hist.saveMu.Lock()
	defer a.hist.saveMu.Unlock()
	if items == nil {
		items = []TView{}
	}
	b, _ := json.Marshal(items)
	os.MkdirAll(homeDir(), 0700)
	tmp := historyPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		log.Printf("history: %v", err)
		return
	}
	if err := os.Rename(tmp, historyPath()); err != nil {
		log.Printf("history: %v", err)
	}
}

func (a *Agent) historyLoop() {
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	for {
		select {
		case <-a.quit:
			a.logFinished()
			return
		case <-tk.C:
			a.logFinished()
		}
	}
}

// mainTransfers is what the main window lists: everything still running, then
// the most recent finished transfers (from this run or an earlier one).
func (a *Agent) mainTransfers(live []TView) ([]TView, int) {
	var active, done []TView
	seen := map[string]bool{}
	for _, v := range live {
		seen[v.ID] = true
		if isFinal(v.Status) {
			done = append(done, v)
		} else {
			active = append(active, v)
		}
	}
	h := &a.hist
	h.mu.Lock()
	for _, v := range h.items {
		if !seen[v.ID] {
			seen[v.ID] = true
			done = append(done, v)
		}
	}
	total := len(h.items)
	for _, v := range live {
		if isFinal(v.Status) && !h.logged[v.ID] {
			total++
		}
	}
	cleared := h.clearedAt
	h.mu.Unlock()
	sort.SliceStable(done, func(i, j int) bool { return done[i].Ended > done[j].Ended })
	out := active
	n := 0
	for _, v := range done {
		if n == recentShown {
			break
		}
		if v.Ended > cleared {
			out = append(out, v)
			n++
		}
	}
	if out == nil {
		out = []TView{}
	}
	return out, total
}

func (a *Agent) findHistory(id string) (TView, bool) {
	a.hist.mu.Lock()
	defer a.hist.mu.Unlock()
	for _, v := range a.hist.items {
		if v.ID == id {
			return v, true
		}
	}
	return TView{}, false
}

func (a *Agent) hHistory(w http.ResponseWriter, r *http.Request) {
	a.logFinished()
	a.hist.mu.Lock()
	items := append([]TView{}, a.hist.items...)
	a.hist.mu.Unlock()
	writeJSON(w, map[string]any{"items": items})
}

func (a *Agent) hHistoryClear(w http.ResponseWriter, r *http.Request) {
	a.logFinished()
	a.dropFinished()
	a.hist.mu.Lock()
	a.hist.items = nil
	a.hist.clearedAt = time.Now().Unix()
	a.hist.mu.Unlock()
	a.saveHistory(nil)
	w.WriteHeader(204)
}

// dropFinished removes finished transfers from memory (they stay in History).
func (a *Agent) dropFinished() {
	a.mu.Lock()
	keep := a.transfers[:0]
	for _, t := range a.transfers {
		if !t.final() {
			keep = append(keep, t)
		}
	}
	a.transfers = keep
	a.mu.Unlock()
}
