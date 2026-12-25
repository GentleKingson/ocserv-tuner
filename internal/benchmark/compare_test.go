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
