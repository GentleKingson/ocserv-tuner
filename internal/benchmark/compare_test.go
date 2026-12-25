package benchmark

import "testing"

func TestZeroAndMismatch(t *testing.T) {
	a := Summary{Complete: true, BPS: 100, Outer: "TLS"}
	b := a
	b.BPS = 103
	b.Loss = .1
	c := Compare(a, b, "balanced")
	if c.Verdict != "Unchanged" || c.LossPercent != nil {
		t.Fatal(c)
	}
	b.Outer = "DTLS"
	if Compare(a, b, "balanced").Verdict != "Inconclusive" {
		t.Fatal("protocol")
	}
	b.Outer = "TLS"
	b.BPS = 150
	if Compare(a, b, "throughput").Verdict != "Improved" {
		t.Fatal("throughput")
	}
	b.Complete = false
	if Compare(a, b, "throughput").Verdict != "Inconclusive" {
		t.Fatal("partial")
	}
}
func TestPerRoundProtocol(t *testing.T) {
	a := Sample{Round: Round{Target: "10.0.0.1", Path: "B", Outer: "TLS", Direction: "upload", Bytes: 100, Flows: 1}, Bytes: 100, BPS: 100, Duration: 1, Warmup: 1, Status: "complete"}
	b := a
	b.Round.Outer = "DTLS"
	if Compare(Summarize([]Sample{a, a}), Summarize([]Sample{b, a}), "throughput").Verdict != "Inconclusive" {
		t.Fatal("hidden protocol change")
	}
	b = a
	b.Warmup = 0
	if Compare(Summarize([]Sample{a}), Summarize([]Sample{b}), "throughput").Verdict != "Inconclusive" {
		t.Fatal("missing warmup")
	}
	b = a
	b.Bytes = 1
	if Compare(Summarize([]Sample{a}), Summarize([]Sample{b}), "throughput").Verdict != "Inconclusive" {
		t.Fatal("truncated sample")
	}
}
