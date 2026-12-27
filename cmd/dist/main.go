package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/installer"
	"os"
	"path/filepath"
	"strings"
)

func pack(name, version string, p installer.Platform) ([]byte, error) {
	binary := "ocserv-tuner"
	if p.Role == "client" {
		binary += "-client"
	}
	file := binary + "-" + p.OS + "-" + p.Arch
	if p.OS == "windows" {
		binary += ".exe"
		file += ".exe"
	}
	raw, e := os.ReadFile(filepath.Join("build", file))
	if e != nil {
		return nil, e
	}
	var buf bytes.Buffer
	if strings.HasSuffix(name, ".zip") {
		z := zip.NewWriter(&buf)
		w, e := z.Create(binary)
		if e != nil {
			return nil, e
		}
		if _, e = w.Write(raw); e != nil {
			return nil, e
		}
		if e = z.Close(); e != nil {
			return nil, e
		}
		return buf.Bytes(), nil
	}
	gz := gzip.NewWriter(&buf)
	t := tar.NewWriter(gz)
	add := func(path string, data []byte, mode int64) error {
		if e := t.WriteHeader(&tar.Header{Name: path, Size: int64(len(data)), Mode: mode}); e != nil {
			return e
		}
		_, e := t.Write(data)
		return e
	}
	if e = add(binary, raw, 0755); e != nil {
		return nil, e
	}
	if p.Role == "server" {
		if e = add("SCHEMA", []byte("1 "+version+" linux "+p.Arch+"\n"), 0644); e != nil {
			return nil, e
		}
		paths, e := filepath.Glob("packaging/systemd/*.service")
		if e != nil || len(paths) != 3 {
			return nil, fmt.Errorf("missing recovery units")
		}
		for _, path := range paths {
			b, e := os.ReadFile(path)
			if e != nil {
				return nil, e
			}
			if e = add(filepath.Base(path), b, 0644); e != nil {
				return nil, e
			}
		}
	}
	if e = t.Close(); e != nil {
		return nil, e
	}
	if e = gz.Close(); e != nil {
		return nil, e
	}
	return buf.Bytes(), nil
}
func build(version string) error {
	if e := os.MkdirAll("dist", 0755); e != nil {
		return e
	}
	var sums bytes.Buffer
	servers := map[string][]byte{}
	seen := map[string]bool{}
	for _, p := range installer.Platforms {
		name, e := installer.AssetName(version, p.Role, p.OS, p.Arch)
		if e != nil {
			return e
		}
		if seen[name] {
			return fmt.Errorf("duplicate asset")
		}
		seen[name] = true
		data, e := pack(name, version, p)
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join("dist", name), data, 0644); e != nil {
			return e
		}
		if p.Role == "server" {
			servers[name] = data
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
	}
	if len(seen) != 7 || len(servers) != 2 {
		return fmt.Errorf("incomplete matrix")
	}
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		return e
	}
	sig := ed25519.Sign(key, sums.Bytes())
	for asset, server := range servers {
		if e = installer.VerifyUpdate(pub, sums.Bytes(), sig, asset, bytes.NewReader(server)); e != nil {
			return e
		}
		server[0] ^= 1
		if installer.VerifyUpdate(pub, sums.Bytes(), sig, asset, bytes.NewReader(server)) == nil {
			return fmt.Errorf("tampered archive accepted: %s", asset)
		}
	}
	fmt.Println("Verified both server archives and rejected modified copies")
	return os.WriteFile("dist/SHA256SUMS", sums.Bytes(), 0644)
}
func main() {
	if len(os.Args) != 2 {
		panic("expected version")
	}
	if e := build(os.Args[1]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
