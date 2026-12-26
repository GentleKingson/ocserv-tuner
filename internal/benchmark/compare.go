package benchmark

import (
	"math"
	"slices"
	"time"
)

type Group struct {
	Direction   string
	Flows       int
	BPS, Spread float64
}

// TunnelPath is observed by the server, never copied from the client summary.
type TunnelPath struct {
	Device, Identity, Peer, Source string
	Index                          int
	Collected                      time.Time
}

type Summary struct {
	Tunnel                                               *TunnelPath `json:",omitempty"`
	Groups                                               []Group
	ResumeMS                                             float64
	LoadedValid, LossValid, ResumeValid                  bool
	Samples                                              []Sample
	Complete                                             bool
	Outer, Engine, Device, Target, Path, Direction, Load string
	Flows, Size                                          int
	Budget                                               uint64
	Duration                                             time.Duration
	BPS, P95, Loaded, Jitter, Loss, CPU, Spread          float64
	ExpectedDTLS                                         bool
	Server                                               Resources
}
type Comparison struct {
	Trial                                  string `json:",omitempty"`
	ID, Transaction, Mode, Verdict, Reason string
	Before, After                          Summary
	ThroughputPercent, LossPercent         *float64
	LossPoints                             float64
}

func median(x []float64) float64 {
	if len(x) == 0 {
		return 0
	}
	v := slices.Sorted(slices.Values(x))
	return (v[len(v)/2] + v[(len(v)-1)/2]) / 2
}
func Summarize(samples []Sample) Summary {
	samples = slices.Clone(samples)
	var hasFixed, hasLegacy bool
	for i := range samples {
		v := &samples[i]
		if v.Round.Direction == "udp" {
			if v.Sustained {
				return Summary{Samples: samples, Engine: "native"}
			}
			hasLegacy = true
			continue
		}
		v.Short = !v.Sustained && v.Duration > 0 && v.Duration < time.Second
		hasFixed = hasFixed || v.Sustained
		hasLegacy = hasLegacy || !v.Sustained
	}
	if hasFixed && hasLegacy {
		return Summary{Samples: samples, Engine: "native"}
	}
	s := Summary{Samples: samples, Complete: len(samples) > 0, Engine: "native"}
	var rates, tail, loss, cpu, jitter, loaded, resume []float64
	type key struct {
		direction string
		flows     int
	}
	groups := map[key][]float64{}
	var order []key
	for _, v := range samples {
		r := v.Round
		if v.Status != "complete" || v.Duration <= 0 || r.Direction != "udp" && !v.validTCP() || len(samples) > 0 && r.Outer != samples[0].Round.Outer {
			s.Complete = false
		}
		s.Outer = r.Outer
		s.Device = r.Device
		s.Target = r.Target
		s.Path = r.Path
		s.Direction = r.Direction
		s.Flows = r.Flows
		s.Size = r.Size
		s.Budget += r.Bytes
		s.Duration += r.Duration
		if v.BPS > 0 && r.Direction != "udp" {
			rates = append(rates, v.BPS)
			k := key{r.Direction, r.Flows}
			if groups[k] == nil {
				order = append(order, k)
			}
			groups[k] = append(groups[k], v.BPS)
		}
		if v.RTT.Count >= 20 {
			tail = append(tail, v.RTT.P95)
			jitter = append(jitter, v.RTT.Jitter)
		}
		if v.Loss.Sent > 0 {
			loss = append(loss, 100*float64(v.Loss.Lost)/float64(v.Loss.Sent))
		}
		if v.Client.CPU != nil {
			cpu = append(cpu, *v.Client.CPU)
		}
		if v.Resume.Count > 0 {
			resume = append(resume, v.Resume.P50)
		}
		if v.Loaded.Count >= 20 && v.RTT.Count >= 20 {
			loaded = append(loaded, v.Loaded.P50-v.RTT.P50)
		}
	}
	for _, k := range order {
		x := groups[k]
		mid := median(x)
		for i := range x {
			x[i] = math.Abs(x[i] - mid)
		}
		s.Groups = append(s.Groups, Group{k.direction, k.flows, mid, median(x)})
	}
	s.ResumeMS = median(resume)
	s.ResumeValid = len(resume) > 0
	s.LoadedValid = len(loaded) > 0
	s.LossValid = len(loss) > 0
	s.BPS = median(rates)
	s.P95 = median(tail)
	s.Jitter = median(jitter)
	s.CPU = median(cpu)
	s.Loss = median(loss)
	s.Loaded = median(loaded)
	for i, v := range rates {
		rates[i] = math.Abs(v - s.BPS)
	}
	s.Spread = median(rates)
	return s
}

// Rebuild derived statistics when comparing saved reports, including reports
// written before per-direction aggregates were recorded.
func measured(s Summary) Summary {
	if len(s.Samples) == 0 {
		return s
	}
	m := Summarize(s.Samples)
	m.Complete = m.Complete && s.Complete
	m.Tunnel = s.Tunnel
	m.Engine, m.Load, m.Server, m.ExpectedDTLS = s.Engine, s.Load, s.Server, s.ExpectedDTLS
	return m
}
func Compare(a, b Summary, mode string) Comparison {
	a, b = measured(a), measured(b)
	balanced := mode == "balanced" || mode == "auto"
	loadedComparable, tailComparable := true, true
	c := Comparison{Before: a, After: b, Mode: mode, Verdict: "Inconclusive", Reason: "missing or incompatible samples"}
	if a.Tunnel != nil || b.Tunnel != nil {
		if a.Tunnel == nil || b.Tunnel == nil {
			return c
		}
		x, y := *a.Tunnel, *b.Tunnel
		x.Collected = y.Collected
		if x != y {
			return c
		}
	}
	if a.Path == "B" && (a.Outer != "TLS" && a.Outer != "DTLS" || b.Outer != "TLS" && b.Outer != "DTLS") {
		return c
	}
	if mode == "latency" && (a.P95 <= 0 || b.P95 <= 0) {
		return c
	}
	if !a.Complete || !b.Complete || a.Device != b.Device || a.Target != b.Target || a.Path != b.Path || a.Engine != b.Engine || a.Direction != b.Direction || a.Flows != b.Flows || a.Size != b.Size || a.Budget != b.Budget || a.Duration != b.Duration || a.Load != b.Load || len(a.Samples) != len(b.Samples) {
		return c
	}
	for i, x := range a.Samples {
		y := b.Samples[i]
		r := x.Round
		if b.ExpectedDTLS && r.Outer == "TLS" && y.Round.Outer == "DTLS" {
			r.Outer = y.Round.Outer
		}
		if (x.Loaded.Count >= 20 && x.RTT.Count >= 20) != (y.Loaded.Count >= 20 && y.RTT.Count >= 20) {
			loadedComparable = false
		}
		if (x.RTT.Count >= 20) != (y.RTT.Count >= 20) {
			tailComparable = false
		}
		if (x.Loss.Sent > 0) != (y.Loss.Sent > 0) || (x.Resume.Count > 0) != (y.Resume.Count > 0) {
			return c
		}
		if x.Sustained != y.Sustained || r != y.Round || x.Status != y.Status {
			return c
		}
	}
	if a.Outer != b.Outer && !(b.ExpectedDTLS && a.Outer == "TLS" && b.Outer == "DTLS") {
		return c
	}
	if a.BPS > 0 {
		v := (b.BPS - a.BPS) * 100 / a.BPS
		c.ThroughputPercent = &v
	}
	c.LossPoints = b.Loss - a.Loss
	if a.Loss > 0 {
		percent := 100 * c.LossPoints / a.Loss
		c.LossPercent = &percent
	}
	if mode == "stability" && !(a.ResumeValid && b.ResumeValid || a.LossValid && b.LossValid || a.Loss > 0 && b.Loss > 0) {
		return c
	}
	if mode == "throughput" && (a.BPS <= 0 || b.BPS <= 0) {
		return c
	}
	if a.BPS == 0 && a.P95 == 0 && a.Loss == 0 && a.Loaded == 0 {
		return c
	}
	good, bad, cost := false, false, false
	check := func(delta, threshold float64, primary bool) {
		if delta > 0 && delta >= threshold && primary {
			good = true
		}
		if delta < 0 && -delta >= threshold {
			cost = true
			if primary {
				bad = true
			}
		}
	}
	if (balanced || mode == "latency") && (!loadedComparable || !tailComparable) {
		return c
	}
	if len(a.Groups) != len(b.Groups) {
		return c
	}
	if len(a.Groups) == 0 {
		check(b.BPS-a.BPS, max(.05*a.BPS, a.Spread+b.Spread), balanced || mode == "throughput")
	}
	for i, x := range a.Groups {
		y := b.Groups[i]
		if x.Direction != y.Direction || x.Flows != y.Flows {
			return c
		}
		check(y.BPS-x.BPS, max(.05*x.BPS, x.Spread+y.Spread), balanced || mode == "throughput")
	}
	if a.ResumeValid && b.ResumeValid {
		check(a.ResumeMS-b.ResumeMS, max(5, .1*a.ResumeMS), mode == "stability")
	}
	if loadedComparable && a.LoadedValid && b.LoadedValid {
		check(a.Loaded-b.Loaded, max(5, .1*a.Loaded), balanced || mode == "latency")
	}
	if tailComparable && a.P95 > 0 && b.P95 > 0 {
		check(a.P95-b.P95, .1*a.P95, mode == "latency")
		check(a.Jitter-b.Jitter, .15*a.Jitter, mode == "latency")
	}
	check(-c.LossPoints, .2, balanced || mode == "stability")
	if a.Server.CPU != nil && b.Server.CPU != nil {
		check(*a.Server.CPU-*b.Server.CPU, 5, false)
	}
	if a.CPU > 0 && b.CPU > 0 {
		check(a.CPU-b.CPU, 5, false)
	}
	c.Reason = ""
	switch {
	case good && cost:
		c.Verdict = "Trade-off"
	case bad:
		c.Verdict = "Regressed"
	case good:
		c.Verdict = "Improved"
	default:
		c.Verdict = "Unchanged"
	}
	return c
}
