package client

import (
	"bytes"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNativePair(t *testing.T) {
	p, _ := benchmark.Preset("quick")
	s, e := benchmark.Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	f := filepath.Join(t.TempDir(), "credential")
	if e = os.WriteFile(f, s.Credential(), 0600); e != nil {
		t.Fatal(e)
	}
	var b bytes.Buffer
	if Run(t.Context(), []string{"connect", s.Addr(), "--credential-file", f, "--yes", "--samples", "2"}, nil, &b, &b) != 0 {
		t.Fatal(b.String())
	}
	select {
	case <-s.Done():
	case <-time.After(time.Second):
		t.Fatal("not closed")
	}
}
