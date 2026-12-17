// Command release signs Beam releases for automatic updates.
//
//	go run ./tools/release keygen KEYFILE        new signing key; prints the public key
//	go run ./tools/release pubkey KEYFILE        print the public key of KEYFILE
//	go run ./tools/release sign -key KEYFILE -version X.Y.Z -dir dist
//	    writes dist/beam-update.json and dist/beam-update.json.sig for the files
//	    in dist (beam.exe -> windows-amd64, Beam-mac.zip -> darwin)
//	go run ./tools/release serve -dir DIR -addr 127.0.0.1:47990   (tests)
//
// Keep KEYFILE private and backed up: every installed Beam trusts only updates
// signed with it.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type file struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type manifest struct {
	Version string          `json:"version"`
	Files   map[string]file `json:"files"`
}

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		log.Fatal("usage: release keygen|pubkey|sign|serve ...")
	}
	switch os.Args[1] {
	case "keygen":
		if len(os.Args) != 3 {
			log.Fatal("usage: release keygen KEYFILE")
		}
		p := os.Args[2]
		if _, err := os.Stat(p); err == nil {
			log.Fatalf("%s already exists; not overwriting a signing key", p)
		}
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			log.Fatal(err)
		}
		os.MkdirAll(filepath.Dir(p), 0700)
		if err := os.WriteFile(p, []byte(base64.StdEncoding.EncodeToString(priv.Seed())+"\n"), 0600); err != nil {
			log.Fatal(err)
		}
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
	case "pubkey":
		if len(os.Args) != 3 {
			log.Fatal("usage: release pubkey KEYFILE")
		}
		fmt.Println(base64.StdEncoding.EncodeToString(loadKey(os.Args[2]).Public().(ed25519.PublicKey)))
	case "sign":
		fs := flag.NewFlagSet("sign", flag.ExitOnError)
		key := fs.String("key", "", "signing key file")
		ver := fs.String("version", "", "release version")
		dir := fs.String("dir", "dist", "folder with the release files")
		fs.Parse(os.Args[2:])
		if *key == "" || *ver == "" {
			log.Fatal("sign needs -key and -version")
		}
		sign(loadKey(*key), *ver, *dir)
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		dir := fs.String("dir", ".", "folder to serve")
		addr := fs.String("addr", "127.0.0.1:47990", "address")
		fs.Parse(os.Args[2:])
		log.Printf("serving %s on http://%s/", *dir, *addr)
		log.Fatal(http.ListenAndServe(*addr, http.FileServer(http.Dir(*dir))))
	default:
		log.Fatalf("unknown command %q", os.Args[1])
	}
}

func loadKey(p string) ed25519.PrivateKey {
	b, err := os.ReadFile(p)
	if err != nil {
		log.Fatal(err)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		log.Fatalf("%s is not a signing key", p)
	}
	return ed25519.NewKeyFromSeed(seed)
}

func hashFile(p string) (file, error) {
	f, err := os.Open(p)
	if err != nil {
		return file{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return file{}, err
	}
	return file{Name: filepath.Base(p), SHA256: hex.EncodeToString(h.Sum(nil)), Size: n}, nil
}

func sign(priv ed25519.PrivateKey, ver, dir string) {
	m := manifest{Version: ver, Files: map[string]file{}}
	for target, name := range map[string]string{"windows-amd64": "beam.exe", "darwin": "Beam-mac.zip"} {
		f, err := hashFile(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			fmt.Printf("note: %s not found, no %s update in this release\n", name, target)
			continue
		}
		if err != nil {
			log.Fatal(err)
		}
		m.Files[target] = f
	}
	if len(m.Files) == 0 {
		log.Fatal("nothing to sign")
	}
	body, _ := json.MarshalIndent(m, "", "  ")
	body = append(body, '\n')
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body))
	if err := os.WriteFile(filepath.Join(dir, "beam-update.json"), body, 0644); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "beam-update.json.sig"), []byte(sig+"\n"), 0644); err != nil {
		log.Fatal(err)
	}
	for t, f := range m.Files {
		fmt.Printf("signed %s for %s: %s (%d bytes)\n", ver, t, f.Name, f.Size)
	}
}
