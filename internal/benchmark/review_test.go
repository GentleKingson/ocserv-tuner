package benchmark

import (
	"net/netip"
	"testing"
	"time"
)

func TestReviewLoaded(t *testing.T) {
	a := Sample{Status: "complete", Round: Round{Bytes: 10000, Direction: "both", Outer: "DTLS", Path: "B"}, Duration: time.Second, Bytes: 10000, BPS: 80000, Warmup: 1, RTT: Latency{Count: 100, P50: 5, P95: 7}, Loaded: Latency{Count: 20, P50: 25}}
	b := a
	b.Loaded.Count = 19
	result := Compare(Summarize([]Sample{a}), Summarize([]Sample{b}), "balanced")
	if result.Verdict != "Inconclusive" {
		t.Fatal(result.Verdict, result.Before.Loaded, result.After.Loaded)
	}
}
func TestReviewThroughput(t *testing.T) {
	var a, b []Sample
	for n := 1; n <= 3; n++ {
		for _, f := range []int{1, 4} {
			for _, d := range []string{"download", "upload", "both"} {
				x := Sample{Status: "complete", Round: Round{Number: n, Flows: f, Bytes: 12500000, Direction: d, Outer: "DTLS", Path: "B"}, Duration: time.Second, Bytes: 12500000, BPS: 100e6, Warmup: 1}
				a = append(a, x)
				if d == "download" && f == 1 {
					x.Duration = 10 * time.Second
					x.BPS = 10e6
				}
				b = append(b, x)
			}
		}
	}
	c := Compare(Summarize(a), Summarize(b), "throughput")
	if c.Verdict != "Regressed" {
		t.Fatal(c.Verdict, c.Before.BPS, c.After.BPS)
	}
}

func TestStabilityBudget(t *testing.T) {
	p, _ := Preset("stability")
	if p.Bytes > 64<<10 {
		t.Fatal(p.Bytes)
	}
	a := Summary{Complete: true, BPS: 100}
	if Compare(a, a, "stability").Verdict != "Inconclusive" {
		t.Fatal("missing recovery evidence")
	}
}
func TestQuickBudget(t *testing.T) {
	if echoFits(150*time.Millisecond, 100*time.Millisecond, 110*time.Millisecond) {
		t.Fatal("overrun")
	}
}
func TestUDPArrival(t *testing.T) {
	p, _ := Preset("quick")
	p.Rate = 1000000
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
	v, e := c.Measure(t.Context(), Round{Direction: "udp", Bytes: 57600, Flows: 1, Number: 1, Rate: p.Rate})
	if e != nil || v.RTT.P50 > 25 {
		t.Fatal(v.RTT, e)
	}
}
