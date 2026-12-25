package benchmark

import (
	"net/netip"
	"testing"
	"time"
)

func TestLossAndGoodput(t *testing.T) {
	l := Loss([]uint64{1, 3, 3, 2, 6}, 6)
	if l.Lost != 2 || l.Duplicates != 1 || l.Reordered != 1 || Goodput(1e6, 2*time.Second) != 4e6 || Goodput(1, 0) != 0 {
		t.Fatal(l)
	}
	p, _ := Preset("quick")
	p.Flows = 4
	p.Rate = 10000000
	server, e := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	c, e := Pair(t.Context(), server.Addr(), server.Credential())
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	for _, d := range []string{"upload", "download", "both", "udp"} {
		sample, e := c.Measure(t.Context(), Round{Direction: d, Bytes: 65536, Flows: 4, Number: 1, Rate: 10000000})
		if e != nil || sample.Bytes == 0 || sample.Bytes > 65536 || sample.BPS <= 0 {
			t.Fatal(d, sample, e)
		}
	}
}
func TestFreshSessionComparison(t *testing.T) {
	var runs []Summary
	for range 2 {
		p, _ := Preset("quick")
		p.Bytes = 65536
		p.Rate = 1 << 20
		s, e := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
		if e != nil {
			t.Fatal(e)
		}
		defer s.Close()
		c, e := Pair(t.Context(), s.Addr(), s.Credential())
		if e != nil {
			t.Fatal(e)
		}
		summary, e := c.Run(t.Context(), "lo", "TLS", 2)
		if e != nil {
			t.Fatal(e)
		}
		if summary.Samples[0].Loaded.Count == 0 {
			t.Error("missing loaded RTT")
		}
		if e = c.Finish(summary); e != nil {
			t.Fatal(e)
		}
		c.Close()
		runs = append(runs, summary)
	}
	if Compare(runs[0], runs[1], "throughput").Verdict == "Inconclusive" {
		t.Fatal("new ephemeral port is not a route change")
	}
}

func TestStandardAndFullReceipts(t *testing.T) {
	for _, name := range []string{"standard", "full"} {
		p, _ := Preset(name)
		p.Bytes = 2 << 20
		p.Rate = 100000000
		s, e := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
		if e != nil {
			t.Fatal(e)
		}
		defer s.Close()
		c, e := Pair(t.Context(), s.Addr(), s.Credential())
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		summary, e := c.Run(t.Context(), "lo", "TLS", 1)
		if e != nil {
			t.Fatal(name, e)
		}
		if e = c.Finish(summary); e != nil {
			t.Fatal(name, e)
		}
		if got, e := s.Result(); e != nil || !got.Complete || got.Budget > p.Bytes {
			t.Fatal(name, e)
		}
	}
}
