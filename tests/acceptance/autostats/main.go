// Command autostats summarizes independent, paired receiver measurements offline.
package main

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"slices"
	"strings"
)

type experiment struct {
	Interval uint32 `json:"interval_ms"`
	Timeout  uint32 `json:"timeout_ms"`
	Window   uint32 `json:"window_ms"`
	Pairs    []pair `json:"pairs"`
}

type pair struct {
	ID         string    `json:"id"`
	Comparable *bool     `json:"comparable"`
	Off        run       `json:"off"`
	On         run       `json:"on"`
	Quick      *evidence `json:"quick,omitempty"`
}

// Receiver RTT alone cannot establish that the server controlled a queue.
type evidence struct {
	State      string `json:"state"`
	Controlled *bool  `json:"controlled_queue"`
	Safe       *bool  `json:"safe"`
}

type run struct {
	Bytes    *uint64    `json:"received_bytes"`
	Duration uint32     `json:"duration_ms"`
	Idle     []*float64 `json:"idle_ms"`
	Loaded   []*float64 `json:"loaded_ms"`
}

type echo struct {
	Sent        int      `json:"sent"`
	TimeoutRate *float64 `json:"timeout_rate"`
	Median      *float64 `json:"success_median_ms"`
	Success     *float64 `json:"success_p95_ms"`
	All         *float64 `json:"all_p95_ms"`
	AllStatus   string   `json:"all_p95_status"`
}

func median(sorted []float64) float64 {
	n := len(sorted)
	return (sorted[(n-1)/2] + sorted[n/2]) / 2
}

func summarize(samples []*float64, timeout uint32) (echo, error) {
	if samples == nil {
		return echo{}, fmt.Errorf("expected an array of echo samples")
	}
	n := len(samples)
	if n == 0 {
		return echo{AllStatus: "unknown"}, nil
	}
	var successes []float64
	for i, v := range samples {
		if v != nil {
			if *v < 0 || *v > float64(timeout) {
				return echo{}, fmt.Errorf("sample %d outside [0, timeout_ms]", i)
			}
			successes = append(successes, *v)
		}
	}
	slices.Sort(successes)
	k := len(successes)
	e := echo{Sent: n, TimeoutRate: new(float64(n-k) / float64(n)), AllStatus: "timeout"}
	// Nearest rank: ceil(0.95*n) = n - floor(n/20). Timeouts sort last.
	if k > 0 {
		e.Median = new(median(successes))
		e.Success = &successes[k-k/20-1]
	}
	if rank := n - n/20; rank <= k {
		e.All, e.AllStatus = &successes[rank-1], "ok"
	}
	return e, nil
}

type measurement struct {
	BPS          float64  `json:"bps"`
	Idle         echo     `json:"idle"`
	Loaded       echo     `json:"loaded"`
	SuccessDelta *float64 `json:"success_delta_ms"`
	AllDelta     *float64 `json:"all_delta_ms"`
}

func difference(a, b *float64) *float64 {
	if a == nil || b == nil {
		return nil
	}
	return new(*a - *b)
}

func (r run) measure(timeout uint32) (measurement, *big.Rat, error) {
	if r.Bytes == nil || r.Duration == 0 {
		return measurement{}, nil, fmt.Errorf("need received_bytes and positive duration_ms")
	}
	idle, err := summarize(r.Idle, timeout)
	if err != nil {
		return measurement{}, nil, fmt.Errorf("idle_ms: %w", err)
	}
	loaded, err := summarize(r.Loaded, timeout)
	if err != nil {
		return measurement{}, nil, fmt.Errorf("loaded_ms: %w", err)
	}
	// Keep byte/time ratios exact through threshold comparisons.
	rate := new(big.Rat).SetUint64(*r.Bytes)
	rate.Mul(rate, big.NewRat(8000, int64(r.Duration)))
	bps, _ := rate.Float64()
	return measurement{bps, idle, loaded, difference(loaded.Success, idle.Success), difference(loaded.All, idle.All)}, rate, nil
}

type result struct {
	ID           string      `json:"id"`
	Off          measurement `json:"off"`
	On           measurement `json:"on"`
	Retention    *float64    `json:"retention"`
	Band         string      `json:"band"`
	Reason       string      `json:"reason,omitempty"`
	BPSDiff      *float64    `json:"bps_diff"`
	SuccessDiff  *float64    `json:"success_delta_diff_ms"`
	AllDiff      *float64    `json:"all_delta_diff_ms"`
	HealthMargin *float64    `json:"health_margin_ms"`
	QuickGrade   string      `json:"quick_grade,omitempty"`
	Reduction    *float64    `json:"extra_p95_reduction,omitempty"`
}

func (p pair) compare(timeout uint32) (result, error) {
	if p.Comparable == nil {
		return result{}, fmt.Errorf("missing comparable")
	}
	off, a, err := p.Off.measure(timeout)
	if err != nil {
		return result{}, fmt.Errorf("off: %w", err)
	}
	on, b, err := p.On.measure(timeout)
	if err != nil {
		return result{}, fmt.Errorf("on: %w", err)
	}
	r := result{ID: p.ID, Off: off, On: on, Band: "incomparable"}
	if !*p.Comparable {
		r.Reason = "unmatched_demand"
		return r, nil
	}
	r.SuccessDiff = difference(on.SuccessDelta, off.SuccessDelta)
	r.AllDiff = difference(on.AllDelta, off.AllDelta)
	if r.AllDiff != nil && off.Idle.Sent >= 100 && on.Idle.Sent >= 100 {
		r.HealthMargin = new(*r.AllDiff - math.Max(5, *off.Loaded.All*0.05))
	}
	if a.Sign() == 0 {
		r.Reason = "zero_control"
		return r, nil
	}
	diff, _ := new(big.Rat).Sub(b, a).Float64()
	g := new(big.Rat).Quo(b, a)
	value, _ := g.Float64()
	r.Retention, r.BPSDiff = &value, &diff
	switch {
	case g.Cmp(big.NewRat(98, 100)) >= 0:
		r.Band = "excellent"
	case g.Cmp(big.NewRat(95, 100)) >= 0:
		r.Band = "pass"
	case g.Cmp(big.NewRat(90, 100)) >= 0:
		r.Band = "conditional"
	default:
		r.Band = "below_90"
	}
	return r, nil
}

type statistic struct {
	N      int         `json:"n"`
	Median *float64    `json:"median"`
	CI95   *[2]float64 `json:"ci95"`
	Status string      `json:"status"`
}

func paired(values []float64) statistic {
	n := len(values)
	s := statistic{N: n, Status: "insufficient_pairs"}
	if n == 0 {
		return s
	}
	slices.Sort(values)
	s.Median = new(median(values))
	// Invert the two-sided sign test for the population median. Accumulate
	// Binomial(n, 1/2) tails in log-mass form to avoid underflow at large n.
	logMass, tail := -float64(n)*math.Ln2, 0.0
	for i := 0; i < n/2; i++ {
		tail += math.Exp(logMass)
		if tail > 0.025 {
			break
		}
		s.CI95 = &[2]float64{values[i], values[n-1-i]}
		s.Status = "ok"
		logMass += math.Log(float64(n-i) / float64(i+1))
	}
	return s
}

type report struct {
	Pairs         []result  `json:"pairs"`
	PassRate      *float64  `json:"throughput_pass_rate"`
	Retention     statistic `json:"retention"`
	BPSDiff       statistic `json:"bps_diff"`
	SuccessDiff   statistic `json:"success_delta_diff_ms"`
	AllDiff       statistic `json:"all_delta_diff_ms"`
	HealthMargin  statistic `json:"health_margin_ms"`
	HealthVerdict string    `json:"health_verdict"`
}

func analyze(in experiment) (report, error) {
	var out report
	if in.Interval == 0 || in.Timeout == 0 || in.Window == 0 || len(in.Pairs) == 0 {
		return out, fmt.Errorf("need positive interval_ms, timeout_ms, window_ms and nonempty pairs")
	}
	seen := make(map[string]bool)
	var retention, rates, success, all, health []float64
	healthComplete := true
	passed := 0
	for i, p := range in.Pairs {
		if strings.TrimSpace(p.ID) == "" || seen[p.ID] {
			return report{}, fmt.Errorf("pairs[%d]: empty or duplicate id", i)
		}
		seen[p.ID] = true
		r, err := p.compare(in.Timeout)
		if err != nil {
			return report{}, fmt.Errorf("pairs[%d]: %w", i, err)
		}
		if q := p.Quick; q != nil {
			switch q.State {
			case "no_trial", "unverified", "short", "missing", "withdrawn", "verified":
				r.QuickGrade = r.gradeWindow(in, p)
			default:
				return report{}, fmt.Errorf("pairs[%d]: invalid quick state %q", i, q.State)
			}
		}
		out.Pairs = append(out.Pairs, r)
		if r.Retention != nil {
			retention = append(retention, *r.Retention)
			rates = append(rates, *r.BPSDiff)
			if r.Band == "excellent" || r.Band == "pass" {
				passed++
			}
		}
		if r.SuccessDiff != nil {
			success = append(success, *r.SuccessDiff)
		}
		if r.AllDiff != nil {
			all = append(all, *r.AllDiff)
		}
		if r.HealthMargin != nil {
			health = append(health, *r.HealthMargin)
		} else if *p.Comparable {
			healthComplete = false
		}
	}
	if len(retention) > 0 {
		out.PassRate = new(float64(passed) / float64(len(retention)))
	}
	out.Retention, out.BPSDiff = paired(retention), paired(rates)
	out.SuccessDiff, out.AllDiff = paired(success), paired(all)
	out.HealthMargin = paired(health)
	out.HealthVerdict = "inconclusive"
	if !healthComplete {
		out.HealthMargin.Status = "incomplete_pairs"
	} else if ci := out.HealthMargin.CI95; ci != nil {
		switch {
		case ci[1] <= 0:
			out.HealthVerdict = "pass"
		case ci[0] > 0:
			out.HealthVerdict = "fail"
		}
	}
	return out, nil
}

func (r *result) gradeWindow(in experiment, p pair) string {
	q, off, on := p.Quick, r.Off, r.On
	if q.Safe != nil && !*q.Safe || q.State == "withdrawn" {
		return "failed"
	}
	verified := q.State == "verified" && (in.Window == 60000 || in.Window == 90000)
	full := in.Window == 120000 || in.Window == 300000
	if q.Safe == nil || r.Retention == nil || q.State == "missing" || !verified && !full || in.Interval != 200 || in.Timeout != 5000 {
		return "insufficient"
	}
	// A phase offset can put one echo across the business clock boundary.
	expected := int(in.Window / in.Interval)
	for _, run := range []run{p.Off, p.On} {
		if run.Duration != in.Window || len(run.Loaded) < expected-1 || len(run.Loaded) > expected+1 {
			return "insufficient"
		}
	}
	if r.Band == "below_90" || on.Loaded.AllStatus == "timeout" && off.Loaded.AllStatus == "ok" {
		return "failed"
	}
	if r.HealthMargin == nil {
		return "insufficient"
	}
	if *r.HealthMargin > 0 || *on.Loaded.TimeoutRate > *off.Loaded.TimeoutRate {
		return "failed"
	}
	if q.State == "no_trial" && q.Controlled != nil && !*q.Controlled {
		return "observed"
	}
	if !verified || q.Controlled == nil || !*q.Controlled || *off.AllDelta <= math.Max(5, *off.Loaded.All*.05) {
		return "insufficient"
	}
	before, after := *off.AllDelta, max(0, *on.AllDelta)
	r.Reduction = new(1 - after/before)
	if in.Window == 60000 {
		if after <= .8*before {
			return "pass"
		}
		return "failed"
	}
	// Preserve the original grading of archived 90-second comparisons.
	switch {
	case r.Band == "excellent" && after <= .70*before:
		return "excellent"
	case r.Band != "conditional" && after <= .85*before:
		return "pass"
	case after <= .70*before:
		return "conditional"
	default:
		return "failed"
	}
}

func execute(r io.Reader, w io.Writer) error {
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("input exceeds 8 MiB")
	}
	var in experiment
	if err := json.Unmarshal(data, &in, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	out, err := analyze(in)
	if err != nil {
		return err
	}
	return json.MarshalWrite(w, out)
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: autostats < experiment.json")
		os.Exit(2)
	}
	if err := execute(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
