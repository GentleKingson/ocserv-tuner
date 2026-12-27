package installer

import (
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func checksum(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func save(path string, data []byte) error {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	prev, e := transaction.Capture(path)
	if e != nil {
		return e
	}
	return transaction.Replace(path, prev, data)
}
func readPackage(path string) ([]byte, error) {
	f, e := os.Stat(path)
	if e != nil {
		return nil, e
	}
	if !f.Mode().IsRegular() || f.Size() > maxAsset {
		return nil, fmt.Errorf("invalid deb size")
	}
	return os.ReadFile(path)
}
func metadata(ctx context.Context, file string) (string, error) {
	var v string
	for _, k := range []string{"Package", "Architecture", "Version"} {
		b, e := system.Exec(ctx, "dpkg-deb", "-f", file, k)
		if e != nil {
			return "", e
		}
		v = strings.TrimSpace(string(b))
		if k == "Package" && v != "ocserv" || k == "Architecture" && v != runtime.GOARCH || v == "" {
			return "", fmt.Errorf("wrong %s", k)
		}
	}
	return v, nil
}
func Verify(ctx context.Context, a Artifact, file string) error {
	b, e := readPackage(file)
	if e != nil {
		return e
	}
	if checksum(b) != a.SHA256 {
		return fmt.Errorf("SHA256 mismatch")
	}
	v, e := metadata(ctx, file)
	if e != nil {
		return e
	}
	if v != a.Version {
		return fmt.Errorf("expected %s, got %s", a.Version, v)
	}
	return nil
}
func Cache(ctx context.Context, a Artifact, file string) (string, error) {
	var b []byte
	var e error
	if file == "" {
		b, e = download(ctx, upstream, a.Tag, a.Name, maxAsset)
	} else {
		b, e = readPackage(file)
	}
	if e != nil {
		return "", e
	}
	if checksum(b) != a.SHA256 {
		return "", fmt.Errorf("SHA256 mismatch")
	}
	dest := Root + "/" + a.SHA256 + ".deb"
	if e = save(dest, b); e != nil {
		return "", e
	}
	return dest, Verify(ctx, a, dest)
}
func Local(ctx context.Context, file, target string, trust bool) (Artifact, error) {
	if !trust {
		return Artifact{}, fmt.Errorf("local deb requires --trust-local")
	}
	raw, e := readPackage(file)
	if e != nil {
		return Artifact{}, e
	}
	v, e := metadata(ctx, file)
	if e != nil {
		return Artifact{}, e
	}
	if strings.Contains(v, "~deb") || strings.Contains(v, "~ubuntu") {
		if !strings.HasSuffix(v, "~"+target) {
			return Artifact{}, fmt.Errorf("wrong release")
		}
	}
	return Artifact{Name: filepath.Base(file), Version: v, SHA256: checksum(raw), Channel: "local"}, nil
}
