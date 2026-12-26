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
	QueueTarget                            string `json:",omitempty"`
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

// A four-second window at high RTT rarely yields 20 serial echoes. Use
// their median only; tail statistics still require 20 idle observations.
func (s Sample) hasLoad() bool {
	return s.RTT.Count >= 20 && (s.Loaded.Count >= 20 || s.Sustained && s.Loaded.Count >= 5)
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
		if v.hasLoad() {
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

// Each entry is a paired change in units of the practical threshold. Require
// a majority beyond that threshold and an effect larger than the paired MAD.
func pairedEffect(values []float64) float64 {
	center := median(values)
	var votes int
	for i, v := range values {
		if v >= 1 && center > 0 || v <= -1 && center < 0 {
			votes++
		}
		values[i] = math.Abs(v - center)
	}
	if votes*2 <= len(values) || math.Abs(center) <= 2*median(values) {
		return 0
	}
	return center
}

func Compare(a, b Summary, mode string) Comparison {
	a, b = measured(a), measured(b)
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
	if !a.Complete || !b.Complete || a.Device != b.Device || a.Target != b.Target || a.Path != b.Path || a.Engine != b.Engine || a.Budget != b.Budget || a.Duration != b.Duration || a.Load != b.Load || len(a.Samples) != len(b.Samples) {
		return c
	}
	if len(a.Samples) > 0 {
		// Direction, flows and size in Summary describe only the last sample.
		// Check all round fields below, independent of report order.
		return comparePairs(c)
	}
	if a.Direction != b.Direction || a.Flows != b.Flows || a.Size != b.Size {
		return c
	}
	if a.Outer != b.Outer && !(b.ExpectedDTLS && a.Outer == "TLS" && b.Outer == "DTLS") {
		return c
	}
	return compareAggregates(c)
}

func comparePairs(c Comparison) Comparison {
	a, b, mode := c.Before, c.After, c.Mode
	balanced := mode == "balanced" || mode == "auto"
	byRound := make(map[receipt]Sample)
	for _, y := range b.Samples {
		r := y.Round
		byRound[receipt{r.Number, r.Flows, r.Direction}] = y
	}
	type metric struct {
		direction  string
		flows      int
		name, goal string
	}
	changes := make(map[metric][]float64)
	for _, x := range a.Samples {
		r := x.Round
		key := receipt{r.Number, r.Flows, r.Direction}
		y, ok := byRound[key]
		delete(byRound, key)
		if b.ExpectedDTLS && r.Outer == "TLS" && y.Round.Outer == "DTLS" {
			r.Outer = y.Round.Outer
		}
		if !ok || x.Sustained != y.Sustained || r != y.Round || x.Status != y.Status {
			return c
		}
		add := func(name, goal string, delta, threshold float64) {
			k := metric{r.Direction, r.Flows, name, goal}
			changes[k] = append(changes[k], delta/threshold)
		}
		if r.Direction != "udp" {
			if x.BPS <= 0 || y.BPS <= 0 {
				return c
			}
			add("rate", "throughput", y.BPS-x.BPS, .05*x.BPS)
		}
		// A faster first second alone cannot establish a sustained gain.
		if x.StartupBytes != nil && y.StartupBytes != nil {
			add("startup", "", float64(*y.StartupBytes)-float64(*x.StartupBytes), max(32768, .15*float64(*x.StartupBytes)))
		}
		if r.Flows > 1 && x.Fairness > 0 && y.Fairness > 0 {
			add("fairness", "balanced", y.Fairness-x.Fairness, .05)
		}
		xr, xo := x.DownloadRates()
		yr, yo := y.DownloadRates()
		if xr >= 0 && yr >= 0 {
			add("retrans", "stability", xr-yr, .002)
		}
		if xo >= 0 && yo >= 0 {
			add("overflow", "stability", xo-yo, .002)
		}
		if x.Client.CPU != nil && y.Client.CPU != nil {
			add("cpu", "", *x.Client.CPU-*y.Client.CPU, 5)
		}
		if x.Server.CPU != nil && y.Server.CPU != nil {
			add("server_cpu", "", *x.Server.CPU-*y.Server.CPU, 5)
		}
		strict := balanced || mode == "latency"
		if x.RTT.Count >= 20 && y.RTT.Count < 20 || x.hasLoad() && !y.hasLoad() ||
			strict && (x.RTT.Count < 20 && y.RTT.Count >= 20 || !x.hasLoad() && y.hasLoad()) {
			return c
		}
		if x.RTT.Count >= 20 && y.RTT.Count >= 20 {
			add("p95", "latency", x.RTT.P95-y.RTT.P95, max(1, .1*x.RTT.P95))
			add("jitter", "latency", x.RTT.Jitter-y.RTT.Jitter, max(1, .15*x.RTT.Jitter))
			if x.hasLoad() && y.hasLoad() {
				before, after := x.Loaded.P50-x.RTT.P50, y.Loaded.P50-y.RTT.P50
				add("loaded", "latency", before-after, max(5, .1*before))
			}
		}
		if (x.Loss.Sent > 0) != (y.Loss.Sent > 0) || (x.Resume.Count > 0) != (y.Resume.Count > 0) {
			return c
		}
		if x.Loss.Sent > 0 {
			add("loss", "stability", float64(x.Loss.Lost)/float64(x.Loss.Sent)-float64(y.Loss.Lost)/float64(y.Loss.Sent), .002)
		}
		if x.Resume.Count > 0 {
			add("resume", "stability", x.Resume.P50-y.Resume.P50, max(5, .1*x.Resume.P50))
		}
	}
	c.deltas()
	var good, bad, cost, evidence, insufficient bool
	for k, values := range changes {
		primary := k.goal != "" && (balanced || k.goal == mode)
		evidence = evidence || primary
		effect := pairedEffect(values)
		if len(values) < 3 {
			insufficient = insufficient || primary && effect != 0
			continue
		}
		good = good || primary && effect > 0
		bad = bad || primary && effect < 0
		cost = cost || effect < 0
	}
	if !evidence || insufficient {
		c.Reason = "insufficient paired rounds for mode"
		return c
	}
	return c.verdict(good, bad, cost)
}

func (c *Comparison) deltas() {
	a, b := c.Before, c.After
	if a.BPS > 0 {
		v := (b.BPS - a.BPS) * 100 / a.BPS
		c.ThroughputPercent = &v
	}
	c.LossPoints = b.Loss - a.Loss
	if a.Loss > 0 {
		percent := 100 * c.LossPoints / a.Loss
		c.LossPercent = &percent
	}
}

// Reports without raw rounds retain the original aggregate comparison.
func compareAggregates(c Comparison) Comparison {
	a, b, mode := c.Before, c.After, c.Mode
	balanced := mode == "balanced" || mode == "auto"
	c.deltas()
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
	if a.LoadedValid && b.LoadedValid {
		check(a.Loaded-b.Loaded, max(5, .1*a.Loaded), balanced || mode == "latency")
	}
	if a.P95 > 0 && b.P95 > 0 {
		check(a.P95-b.P95, .1*a.P95, mode == "latency")
		check(a.Jitter-b.Jitter, .15*a.Jitter, mode == "latency")
	}
	check(-c.LossPoints, .2, balanced || mode == "stability")
	if a.CPU > 0 && b.CPU > 0 {
		check(a.CPU-b.CPU, 5, false)
	}
	if a.Server.CPU != nil && b.Server.CPU != nil {
		check(*a.Server.CPU-*b.Server.CPU, 5, false)
	}
	return c.verdict(good, bad, cost)
}

func (c Comparison) verdict(good, bad, cost bool) Comparison {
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
