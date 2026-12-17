package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestNewerVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"1.3.0", "1.2.0", true},
		{"1.10.0", "1.9.9", true},
		{"2.0", "1.99.99", true},
		{"1.2.1", "1.2", true},
		{"1.2.0", "1.2.0", false},
		{"1.2", "1.2.0", false},
		{"1.1.9", "1.2.0", false},
		{"v1.3.0", "1.2.0", true},
		{"garbage", "1.0.0", false},
		{"1.3.0-beta", "1.2.0", false},
	}
	for _, c := range cases {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestVerifyManifest(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	body := []byte(`{"version":"9.0.0","files":{"windows-amd64":{"name":"beam.exe","sha256":"` + hex.EncodeToString(make([]byte, 32)) + `","size":5}}}`)
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)))

	m, err := verifyManifest(body, sig, pubB64)
	if err != nil || m.Version != "9.0.0" || m.Files["windows-amd64"].Name != "beam.exe" {
		t.Fatalf("good manifest rejected: %v %+v", err, m)
	}
	tampered := bytes.Replace(body, []byte(`"size":5`), []byte(`"size":6`), 1)
	if _, err := verifyManifest(tampered, sig, pubB64); err == nil {
		t.Error("tampered manifest accepted")
	}
	if _, err := verifyManifest(body, sig, base64.StdEncoding.EncodeToString(other)); err == nil {
		t.Error("manifest signed with another key accepted")
	}
	if _, err := verifyManifest(body, []byte("not-a-signature"), pubB64); err == nil {
		t.Error("malformed signature accepted")
	}
	if _, err := verifyManifest(body, sig, "short"); err == nil {
		t.Error("invalid public key accepted")
	}
}

func TestDownloadChecksHashAndSize(t *testing.T) {
	payload := []byte("new beam binary")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(payload) }))
	defer srv.Close()
	t.Setenv("BEAM_UPDATE_URL", srv.URL)
	sum := sha256.Sum256(payload)
	dir := t.TempDir()
	dst := filepath.Join(dir, "out")

	good := ManifestFile{Name: "beam.exe", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(payload))}
	if err := download(good, dst); err != nil {
		t.Fatalf("good download failed: %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != string(payload) {
		t.Fatal("downloaded content differs")
	}

	badHash := good
	badHash.SHA256 = hex.EncodeToString(make([]byte, 32))
	if err := download(badHash, dst); err == nil {
		t.Error("download with wrong hash accepted")
	}
	if exists(dst) {
		t.Error("rejected download left a file behind")
	}
	badSize := good
	badSize.Size = 3
	if err := download(badSize, dst); err == nil {
		t.Error("download with wrong size accepted")
	}
	for _, name := range []string{"../beam.exe", `..\beam.exe`, ""} {
		f := good
		f.Name = name
		if err := download(f, dst); err == nil {
			t.Errorf("download of name %q accepted", name)
		}
	}
}
