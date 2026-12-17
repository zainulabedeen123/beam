package main

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// PeerRec is a paired device remembered across restarts.
type PeerRec struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Addr string `json:"addr"`
	Port int    `json:"port"`
	// Known: other addresses it was reached at recently (another Wi-Fi, Tailscale),
	// newest first, so it is found again at once when the network changes back.
	Known []string `json:"known,omitempty"`
}

type Config struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Key          string    `json:"key"`                 // shared group secret (the pairing code)
	PrevKeys     []string  `json:"prev_keys,omitempty"` // keys this computer's group used before (to move stragglers along)
	DownloadDir  string    `json:"download_dir"`
	NoAutoCopy   bool      `json:"no_auto_copy,omitempty"`   // don't put received text on the clipboard
	NoAutoUpdate bool      `json:"no_auto_update,omitempty"` // only install updates when asked
	Peers        []PeerRec `json:"peers"`
	Seeds        []string  `json:"seeds,omitempty"` // host:port addresses to probe (from an invite)
}

var saveMu sync.Mutex

func homeDir() string {
	if d := os.Getenv("BEAM_HOME"); d != "" {
		return d
	}
	d, err := os.UserConfigDir()
	if err != nil {
		h, _ := os.UserHomeDir()
		d = filepath.Join(h, ".config")
	}
	return filepath.Join(d, "Beam")
}

func configPath() string { return filepath.Join(homeDir(), "config.json") }

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// newKey returns 16 base32 characters (80 random bits).
func newKey() string {
	b := make([]byte, 10)
	rand.Read(b)
	return base32.StdEncoding.EncodeToString(b)
}

func normKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '2' && r <= '7') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func fmtKey(k string) string {
	var parts []string
	for i := 0; i < len(k); i += 4 {
		j := i + 4
		if j > len(k) {
			j = len(k)
		}
		parts = append(parts, k[i:j])
	}
	return strings.Join(parts, "-")
}

func defaultDownloadDir() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Downloads", "Beam")
}

func loadConfig() (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(configPath())
	if err == nil {
		if jerr := json.Unmarshal(b, c); jerr != nil {
			log.Printf("config is corrupt (%v), starting fresh", jerr)
			os.Rename(configPath(), configPath()+".bad")
			c = &Config{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	changed := false
	if c.ID == "" {
		c.ID = randHex(8)
		changed = true
	}
	if strings.TrimSpace(c.Name) == "" {
		c.Name = defaultName()
		changed = true
	}
	if k := normKey(c.Key); len(k) != 16 {
		c.Key = newKey()
		changed = true
	} else {
		c.Key = k
	}
	if c.DownloadDir == "" {
		c.DownloadDir = defaultDownloadDir()
		changed = true
	}
	if changed {
		if err := c.save(); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *Config) save() error {
	saveMu.Lock()
	defer saveMu.Unlock()
	if err := os.MkdirAll(homeDir(), 0700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := configPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, configPath())
}
