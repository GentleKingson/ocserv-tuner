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

func TestDownloadRates(t *testing.T) {
	snapshot := func(n uint64) system.Path {
		return system.Path{Metrics: map[string]system.Measurement[uint64]{
			"tcp_out": system.Valid("tcp", n*100), "retrans": system.Valid("tcp", n),
			"udp_in": system.Valid("udp", n*49), "udp_overflows": system.Valid("udp", n),
		}}
	}
	d := resourceDelta(snapshot(7), snapshot(8))
	s := Sample{Status: "complete", Round: Round{Direction: "download"}, Server: d, Client: d}
	if r, o := s.DownloadRates(); r != .01 || o != .02 {
		t.Fatal(r, o)
	}
	s.Server = resourceDelta(snapshot(8), snapshot(7))
	if r, o := s.DownloadRates(); r != -1 || o != .02 {
		t.Fatal(r, o)
	}
	s.Client = resourceDelta(snapshot(8), snapshot(8))
	if r, o := s.DownloadRates(); r != -1 || o != -1 {
		t.Fatal(r, o)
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

func TestDownloadEvidence(t *testing.T) {
	snapshot := func(udp, timeout uint64) system.Path {
		return system.Path{Metrics: map[string]system.Measurement[uint64]{
			"udp_overflows": system.Valid("UDP", udp), "timeouts": system.Valid("TCP", timeout),
		}}
	}
	before, after := snapshot(7, 5), snapshot(10, 6)
	delta := resourceDelta(before, after)
	if delta.UDPOverflows == nil || *delta.UDPOverflows != 3 || delta.Timeouts == nil || *delta.Timeouts != 1 {
		t.Fatal(delta)
	}
	client := Resources{UDPOverflows: delta.UDPOverflows}
	server := Resources{Timeouts: delta.Timeouts}
	reset := resourceDelta(after, before)
	if reset.UDPOverflows != nil || reset.Timeouts != nil {
		t.Fatal("counter reset must be unknown")
	}
	for _, tc := range []struct {
		direction      string
		client, server Resources
		want           bool
	}{
		{"download", client, server, true},
		{"download", client, Resources{Retrans: new(uint64(1))}, true},
		{"upload", client, server, false},
		{"both", client, server, false},
		{"download", server, client, false},
		{"download", reset, server, false},
		{"download", client, reset, false},
		{"download", client, Resources{Timeouts: new(uint64(0))}, false},
	} {
		s := Sample{Round: Round{Direction: tc.direction}, Status: "complete", Client: tc.client, Server: tc.server}
		if s.DownloadPressure() != tc.want {
			t.Errorf("unexpected evidence for %+v", tc)
		}
	}
}
