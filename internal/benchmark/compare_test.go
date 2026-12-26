package benchmark

import (
	"testing"
	"time"
)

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

func TestIncompleteEvidence(t *testing.T) {
	a := Summary{Complete: true, Path: "B", Outer: "unknown", BPS: 100}
	b := a
	b.BPS = 200
	if Compare(a, b, "throughput").Verdict != "Inconclusive" {
		t.Fatal("VPN protocol unknown")
	}
	a.Outer, b.Outer = "TLS", "TLS"
	a.P95 = 12
	if Compare(a, b, "latency").Verdict != "Inconclusive" {
		t.Fatal("missing tail latency treated as zero")
	}
	a.Loss, b.Loss = 2, 1
	c := Compare(a, b, "stability")
	if c.LossPercent == nil || *c.LossPercent != -50 {
		t.Fatal("missing loss delta")
	}
}

func TestShortComparison(t *testing.T) {
	a := Sample{Round: Round{Direction: "download", Bytes: 100}, Bytes: 100, BPS: 800, Warmup: time.Second, Duration: 999 * time.Millisecond, Status: "complete"}
	short := Summarize([]Sample{a})
	if !short.Samples[0].Short || short.BPS != 800 {
		t.Fatal(short)
	}
	a.Duration = time.Second
	if Summarize([]Sample{a}).Samples[0].Short {
		t.Fatal("one second marked short")
	}
	a.Sustained, a.WindowBytes, a.Duration, a.BPS = true, 80, 4*time.Second, 160
	full := Summarize([]Sample{a})
	if !full.Complete || Compare(short, full, "throughput").Verdict != "Inconclusive" {
		t.Fatal(full)
	}
	a.Duration -= time.Millisecond
	partial := Summarize([]Sample{a})
	if Compare(partial, partial, "throughput").Verdict != "Inconclusive" {
		t.Fatal(partial)
	}
	if mixed := Summarize([]Sample{a, short.Samples[0]}); mixed.Complete || mixed.BPS != 0 {
		t.Fatal(mixed)
	}
}
