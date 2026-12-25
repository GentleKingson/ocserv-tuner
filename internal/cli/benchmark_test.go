package cli

import (
	"bytes"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/cli/client"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClientLoopback(t *testing.T) {
	p, _ := benchmark.Preset("quick")
	s, e := benchmark.Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	raw := s.Credential()
	path := filepath.Join(t.TempDir(), "cred")
	if e = os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	var out, err bytes.Buffer
	code := client.Run(t.Context(), []string{"connect", s.Addr(), "--credential-file", path, "--yes", "--samples", "2"}, nil, &out, &err)
	if code != 0 || bytes.Contains(out.Bytes(), raw) || bytes.Contains(err.Bytes(), raw) {
		t.Fatal(code, err.String())
	}
	select {
	case <-s.Done():
	case <-time.After(time.Second):
		t.Fatal("listener left open")
	}
	if code = Run(t.Context(), []string{"diagnose", "--deep", "--target", "127.0.0.1:1"}, nil, &out, &err); code == 0 {
		t.Fatal("no consent")
	}
}
