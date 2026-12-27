package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"runtime"
	"strings"
	"testing"
)

func TestUpdateArchitecture(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		w := tar.NewWriter(gz)
		for name, data := range map[string]string{"ocserv-tuner": "exe", "SCHEMA": "1 v1.0.0 linux " + arch + "\n"} {
			if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(data))}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		exe, err := extract(buf.Bytes(), "v1.0.0")
		if (err == nil) != (arch == runtime.GOARCH) || err == nil && string(exe) != "exe" {
			t.Fatal(arch, err)
		}
	}
}

func TestRetainedService(t *testing.T) {
	pub, priv, e := ed25519.GenerateKey(nil)
	if e != nil {
		t.Fatal(e)
	}
	asset := "ocserv-tuner-v1.0.0-linux-amd64.tar.gz"
	b := []byte(checksum([]byte("ok")) + "  " + asset + "\n")
	sig := ed25519.Sign(priv, b)
	if VerifyUpdate(pub, b, sig, asset, strings.NewReader("ok")) != nil {
		t.Fatal("valid")
	}
	sig[0] ^= 1
	if VerifyUpdate(pub, b, sig, asset, strings.NewReader("ok")) == nil || canRemove(true, false) == nil || canRemove(false, true) == nil {
		t.Fatal("unsafe removal or signature")
	}
}
