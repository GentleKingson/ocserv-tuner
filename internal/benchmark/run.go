package benchmark

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"time"
)

func (s *Session) Run(ctx context.Context, device, outer string, count int) (Summary, error) {
	p := s.Profile
	var samples []Sample
	flows := []int{1}
	if p.Sustained {
		flows = []int{p.Flows}
	} else if p.Flows > 1 {
		flows = append(flows, p.Flows)
	}
	directions := []string{p.Direction}
	if !p.Sustained && p.Direction == "both" && p.Name != "quick" && p.Name != "stability" {
		directions = []string{"download", "upload", "both"}
	}
	total := len(flows) * len(directions)
	if !p.Sustained && p.Name == "full" && p.Rate > 0 && p.Direction == "both" {
		total++
	}
	per := p.Bytes / uint64(total*p.Rounds)
	for n := 1; n <= p.Rounds; n++ {
		remaining := time.Until(s.budget.until) / time.Duration(p.Rounds-n+1)
		resumeAt := time.Now().Add(remaining - min(remaining/2, 15*time.Second))
		interval := min(100*time.Millisecond, remaining/10/time.Duration(max(1, count)))
		idle, e := s.echoUntil(ctx, count, interval, time.Now().Add(remaining/3))
		if e != nil {
			return Summary{}, e
		}
		var resume Latency
		if p.Name == "stability" {
			per = min(per, 64<<10)
			if e = sleep(ctx, time.Until(resumeAt)); e != nil {
				return Summary{}, e
			}
			if resume, e = s.Echo(ctx, 1, 0); e != nil {
				return Summary{Samples: []Sample{{Status: "interrupted", Resume: resume}}}, fmt.Errorf("idle resume failed, connection interrupted or timed out: %w", e)
			}
		}
		run := func(direction string, concurrency int) error {
			r := Round{Number: n, Flows: concurrency, Direction: direction, Path: p.Path, Target: netip.MustParseAddrPort(s.address).Addr().String(), Device: device, Outer: outer, Bytes: per, Duration: p.Duration, Rate: p.Rate}
			if direction == "udp" {
				r.Bytes = min(per, 240000)
			}
			sample, e := s.Measure(ctx, r)
			if e != nil {
				return e
			}
			if direction != "udp" {
				sample.RTT = idle
				sample.Resume = resume
			}
			samples = append(samples, sample)
			return nil
		}
		for _, f := range flows {
			for _, d := range directions {
				if e = run(d, f); e != nil {
					return Summary{}, e
				}
			}
		}
		if total > len(flows)*len(directions) {
			if e = run("udp", 1); e != nil {
				return Summary{}, e
			}
		}
	}
	return Summarize(samples), nil
}
func (s *Session) Finish(summary Summary) error {
	s.control.SetDeadline(s.budget.until)
	legacy := s.legacy.Load()
	if legacy || !s.extended {
		summary.Samples = slices.Clone(summary.Samples)
		summary.Server.TCPOut, summary.Server.UDPIn = nil, nil
		if legacy {
			summary.Server.UDPOverflows, summary.Server.Timeouts = nil, nil
		}
		for i := range summary.Samples {
			v := &summary.Samples[i]
			v.Client.TCPOut, v.Client.UDPIn = nil, nil
			v.Fairness = 0
			v.StartupBytes = nil
			v.Server = Resources{}
			if legacy {
				v.Client.UDPOverflows, v.Client.Timeouts = nil, nil
				v.Short = false
			}
		}
	}
	data, e := json.Marshal(summary)
	if e != nil || len(data) > 256<<10 {
		return errFrame
	}
	if e = writeFrame(s.control, frame{Kind: "finish", ID: s.cred.ID, Seq: s.pings.Add(1), Bytes: uint64(len(data))}); e != nil {
		return e
	}
	if _, e = s.control.Write(data); e != nil {
		return e
	}
	f, e := readFrame(s.control)
	if e != nil || f.Kind != "done" {
		return fmt.Errorf("report rejected")
	}
	return nil
}
func (s *Session) Result() (Summary, error) {
	<-s.closed
	if s.exhausted.Load() {
		return Summary{}, errSustainedBudget
	}
	if !s.result.Complete {
		return Summary{}, fmt.Errorf("benchmark interrupted or expired")
	}
	return s.result, nil
}
