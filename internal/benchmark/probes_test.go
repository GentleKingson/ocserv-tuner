package benchmark

import (
	"testing"
	"time"
)

func TestUnsupportedPMTU(t *testing.T) {
	r := Round{Target: "127.0.0.1", Probe: "idle", Keepalive: true, Duration: time.Millisecond}
	s, e := Probe(t.Context(), r)
	if e != nil || s.NATConfirmed || s.ExactPMTU {
		t.Fatal(s, e)
	}
	s, e = IPerf(t.Context(), r)
	if e != nil || s.Status != "skipped" {
		t.Fatal(s, e)
	}
	if _, e = parseIPerf([]byte("{")); e == nil {
		t.Fatal("truncated")
	}
	if _, e = parseIPerf([]byte("{}")); e == nil {
		t.Fatal("missing")
	}
}
