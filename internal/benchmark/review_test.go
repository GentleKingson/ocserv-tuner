package benchmark

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestUDPStageLoss(t *testing.T) {
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := net.DialUDP("udp4", nil, server.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	s := Session{udp: client, key: "test", challenge: "verified", Profile: Profile{Direction: "both", Rate: 1e7}, budget: NewBudget(240000)}
	go func() {
		buf := make([]byte, 1200)
		for {
			n, peer, err := server.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n != len(buf) || binary.BigEndian.Uint64(buf[32:]) == 20 {
				continue
			}
			buf[40] = 6
			sign(s.key, buf)
			if _, err := server.WriteToUDP(buf, peer); err != nil {
				return
			}
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	x, err := s.datagrams(ctx, Round{Bytes: 240000, Rate: s.Profile.Rate})
	if err != nil || x.Loss.Sent != 100 || x.Loss.Lost != 1 {
		t.Fatal(x.Loss, err)
	}
}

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
	oldA, oldB := Summarize(a), Summarize(b)
	oldA.Groups, oldB.Groups = nil, nil
	if v := Compare(oldA, oldB, "throughput"); v.Verdict != "Regressed" {
		t.Error("saved reports", v.Verdict)
	}
	for i := range a {
		a[i].RTT.Count, b[i].RTT.Count = 100, 100
		a[i].Loaded.Count, b[i].Loaded.Count = 12, 12
		if b[i].BPS == 10e6 {
			b[i].Loaded.Count = 100
		}
	}
	if v := Compare(Summarize(a), Summarize(b), "throughput"); v.Verdict != "Regressed" {
		t.Error("unequal loaded counts", v.Verdict)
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
func TestStabilityDeadline(t *testing.T) {
	p, _ := Preset("stability")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	s, e := Listen(ctx, netip.MustParseAddr("127.0.0.1"), p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	c, e := Pair(t.Context(), s.Addr(), s.Credential())
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if time.Until(c.budget.until) > 4*time.Second {
		t.Fatal("ignores verification deadline")
	}
	result, e := c.Run(t.Context(), "lo", "DTLS", 1)
	if e != nil || !result.ResumeValid || result.Duration != p.Duration {
		t.Fatal(e, result)
	}
	if e = c.Finish(result); e != nil {
		t.Fatal(e)
	}
}
