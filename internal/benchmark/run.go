package benchmark

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"time"
)

func (s *Session) Run(ctx context.Context, device, outer string, count int) (Summary, error) {
	p := s.Profile
	var samples []Sample
	flows := []int{1}
	if p.Flows > 1 {
		flows = append(flows, p.Flows)
	}
	directions := []string{p.Direction}
	if p.Direction == "both" && p.Name != "quick" {
		directions = []string{"download", "upload", "both"}
	}
	total := len(flows) * len(directions)
	if p.Name == "full" && p.Rate > 0 && p.Direction == "both" {
		total++
	}
	per := p.Bytes / uint64(total*p.Rounds)
	for n := 1; n <= p.Rounds; n++ {
		idle, e := s.Echo(ctx, count, 100*time.Millisecond)
		if e != nil {
			return Summary{}, e
		}
		if p.Name == "stability" {
			if e = sleep(ctx, time.Until(s.budget.until)-15*time.Second); e != nil {
				return Summary{}, e
			}
			if _, e = s.Echo(ctx, 1, 0); e != nil {
				return Summary{}, e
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
	if !s.result.Complete {
		return Summary{}, fmt.Errorf("benchmark interrupted or expired")
	}
	return s.result, nil
}
