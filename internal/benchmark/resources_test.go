package benchmark

import (
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"testing"
)

func TestResourceDelta(t *testing.T) {
	snapshot := func(busy, total, retrans uint64) system.Path {
		return system.Path{Metrics: map[string]system.Measurement[uint64]{
			"cpu": system.Valid("busy", busy), "total": system.Valid("total", total), "retrans": system.Valid("tcp", retrans),
		}}
	}
	a, b := snapshot(5, 10, 4), snapshot(10, 30, 6)
	d := resourceDelta(a, b)
	if d.CPU == nil || *d.CPU != 25 || d.Retrans == nil || *d.Retrans != 2 {
		t.Fatal(d)
	}
	for _, bad := range []system.Path{a, {}, snapshot(1, 2, 0)} {
		if resourceDelta(b, bad).CPU != nil || resourceDelta(b, bad).Retrans != nil {
			t.Fatal("missing or reset counters")
		}
	}
}

func TestMixedStreamRate(t *testing.T) {
	s := Session{Profile: Profile{Flows: 4}}
	if !s.reserve("download", 1) || s.reserve("download", 4) {
		t.Fatal("mixed fanout bypasses rate")
	}
	s.release("download")
	if !s.reserve("download", 4) {
		t.Fatal("next group rejected")
	}
}
