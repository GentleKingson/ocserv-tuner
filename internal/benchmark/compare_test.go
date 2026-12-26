package benchmark

import (
	"slices"
	"testing"
	"time"
)

func TestPairedGroups(t *testing.T) {
	var a, b []Sample
	for i, rate := range []float64{100, 500, 1000} {
		for _, flows := range []int{1, 4} {
			x := Sample{Status: "complete", Round: Round{Number: i + 1, Direction: "download", Flows: flows, Bytes: 100}, Bytes: 100, Warmup: 1, Duration: time.Second, BPS: rate}
			a = append(a, x)
			if flows == 1 {
				x.BPS *= 1.2
			}
			b = append(b, x)
		}
	}
	check := func(before, after []Sample, want string) {
		t.Helper()
		got := Compare(Summarize(before), Summarize(after), "throughput")
		if got.Verdict != want {
			t.Fatal(got.Verdict, got.Reason, want)
		}
	}
	check(a[:2], b[:2], "Inconclusive")
	b[0].BPS = 1 // one outlier cannot hide a consistent paired gain
	check(a, b, "Improved")
	for i := range b {
		if b[i].Round.Flows == 4 {
			b[i].BPS *= .8
		}
	}
	slices.Reverse(b)
	check(a, b, "Trade-off")
	b[0] = b[2]
	check(a, b, "Inconclusive")
	if pairedEffect([]float64{-5, 1, 9}) != 0 || pairedEffect([]float64{0, 0, 100}) != 0 {
		t.Fatal("noise or isolated spike treated as evidence")
	}
}

func TestPairedCosts(t *testing.T) {
	var a, b []Sample
	for n := 1; n <= 3; n++ {
		x := Sample{Status: "complete", Round: Round{Number: n, Direction: "download", Flows: 4, Bytes: 100}, Bytes: 100, Warmup: 1, Duration: time.Second, BPS: 100, Fairness: 1,
			RTT: Latency{Count: 20, P50: 50, P95: 60}, Loaded: Latency{Count: 20, P50: 60},
			Server: Resources{TCPOut: new(uint64(1000)), Retrans: new(uint64(0))}, Client: Resources{UDPIn: new(uint64(1000)), UDPOverflows: new(uint64(0))}}
		a = append(a, x)
		x.BPS = 120
		b = append(b, x)
	}
	for _, tc := range []struct {
		mode   string
		change func(*Sample)
	}{
		{"latency", func(s *Sample) { s.Loaded.P50 = 100 }},
		{"stability", func(s *Sample) { s.Server.Retrans = new(uint64(20)) }},
		{"stability", func(s *Sample) { s.Client.UDPOverflows = new(uint64(20)) }},
		{"balanced", func(s *Sample) { s.Fairness = .7 }},
	} {
		after := slices.Clone(b)
		for i := range after {
			tc.change(&after[i])
		}
		for _, mode := range []string{tc.mode, "balanced", "throughput"} {
			want := "Trade-off"
			if mode == "latency" || mode == "stability" {
				want = "Regressed"
			}
			if got := Compare(Summarize(a), Summarize(after), mode); got.Verdict != want {
				t.Fatal(mode, got.Verdict, want)
			}
		}
	}
}

func TestPairedServerCPU(t *testing.T) {
	var before, after []Sample
	for i := 1; i <= 3; i++ {
		x := Sample{Status: "complete", Round: Round{Number: i, Direction: "download", Flows: 1, Bytes: 12500000}, Bytes: 12500000, Warmup: 1, Duration: time.Second, BPS: 100e6,
			Server: Resources{CPU: new(20.0)}, Client: Resources{CPU: new(10.0)}}
		before = append(before, x)
		x.Duration, x.BPS = 800*time.Millisecond, 125e6
		after = append(after, x)
	}
	for _, tc := range []struct {
		cpu   [3]float64
		total float64
		want  string
	}{
		{[3]float64{20, 60, 20}, 26, "Improved"},
		{[3]float64{35, 35, 35}, 24, "Trade-off"},
	} {
		for i := range after {
			after[i].Server.CPU = &tc.cpu[i]
		}
		a, b := Summarize(before), Summarize(after)
		a.Server.CPU, b.Server.CPU = new(20.0), &tc.total
		if got := Compare(a, b, "throughput"); got.Verdict != tc.want {
			t.Error(tc, got.Verdict)
		}
	}
}

func TestSustainedHighRTTLoad(t *testing.T) {
	var before, after []Sample
	for round := 1; round <= 3; round++ {
		x := Sample{Status: "complete", Sustained: true, Round: Round{Number: round, Direction: "download", Flows: 1, Bytes: 200}, Bytes: 150, WindowBytes: 100, Warmup: time.Second, Duration: 4 * time.Second, BPS: 200,
			RTT: Latency{Count: 20, P50: 160, P95: 165}, Loaded: Latency{Count: 12, P50: 220}}
		before = append(before, x)
		x.Loaded.P50 = 175
		after = append(after, x)
	}
	if c := Compare(Summarize(before), Summarize(after), "latency"); c.Verdict != "Improved" || c.Before.Loaded != 60 || c.After.Loaded != 15 {
		t.Fatal(c)
	}
	for i := range before {
		for _, v := range []*Sample{&before[i], &after[i]} {
			v.Round.Bytes, v.Bytes = 2000000, 1500000
			v.WindowBytes, v.BPS = 1000000, 2000000
		}
		before[i].StartupBytes = new(uint64(300000))
		after[i].StartupBytes = new(uint64(200000))
	}
	if c := Compare(Summarize(before), Summarize(after), "latency"); c.Verdict != "Trade-off" {
		t.Fatal(c)
	}
	if c := Compare(Summarize(after), Summarize(before), "throughput"); c.Verdict == "Improved" {
		t.Fatal("startup alone promoted sustained throughput")
	}
	for i := range after {
		after[i].StartupBytes = before[i].StartupBytes
		after[i].Loaded.Count = 4
		after[i].WindowBytes, after[i].BPS = 1200000, 2400000
	}
	for _, mode := range []string{"balanced", "latency", "throughput", "stability"} {
		if c := Compare(Summarize(before), Summarize(after), mode); c.Verdict != "Inconclusive" {
			t.Error(mode, c.Verdict)
		}
	}
}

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
