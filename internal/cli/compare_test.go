package cli

import (
	"context"
	"errors"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReconnectDeadline(t *testing.T) {
	s, e := transaction.Open(filepath.Join(t.TempDir(), "store"))
	if e != nil {
		t.Fatal(e)
	}
	var delays []time.Duration
	restored := false
	s.Runtime = &transaction.Runtime{Arm: func(_ context.Context, _ string, _ uint64, d time.Duration) error {
		delays = append(delays, d)
		return nil
	}, Disarm: func(context.Context, string, uint64) error { return nil }, Prepare: func(context.Context, tuning.Operation, bool) (transaction.Entry, error) {
		return transaction.Entry{}, nil
	}, Execute: func(_ context.Context, _ transaction.Entry, p transaction.Phase) error {
		if p == transaction.Undo {
			restored = true
		}
		return nil
	}, Check: func(context.Context, tuning.Plan) (transaction.Health, error) { return transaction.Health{}, nil }}
	p := tuning.Plan{Schema: 1, Tool: report.Version, Rules: 1, BootID: transaction.BootID(), Operations: []tuning.Operation{{Kind: "ocserv", Key: "dpd", Before: "90", Target: "30", Activation: "reload", Risk: "medium"}}}
	p.Digest = p.Hash()
	profile, _ := benchmark.Preset("full")
	calls := 0
	_, e = runTrial(t.Context(), s, p, profile, transaction.Options{Authorized: true, AlternateAccess: true, Temporary: true}, func(ctx context.Context, part benchmark.Profile) (benchmark.Summary, error) {
		calls++
		if part.Bytes != profile.Bytes/2 {
			t.Fatal(part)
		}
		if calls == 2 {
			r, e := s.Active()
			if e != nil || r.State != transaction.Verifying {
				t.Fatal(r, e)
			}
			return benchmark.Summary{}, errors.New("reconnect failed")
		}
		return benchmark.Summary{Complete: true}, nil
	})
	if e == nil || !restored || calls != 2 || len(delays) != 2 || delays[1] != 330*time.Second {
		t.Fatal(e, restored, calls, delays)
	}
	restored = false
	p.Mode = tuning.Throughput
	p.Digest = p.Hash()
	rates := []float64{100, 70}
	c, e := runTrial(t.Context(), s, p, profile, transaction.Options{Authorized: true, AlternateAccess: true}, func(context.Context, benchmark.Profile) (benchmark.Summary, error) {
		bps := rates[0]
		rates = rates[1:]
		return benchmark.Summary{Complete: true, BPS: bps}, nil
	})
	if e != nil || !restored || c.Verdict != "Regressed" {
		t.Fatal(c, e, restored)
	}
}

func TestFQAutoReport(t *testing.T) {
	s := benchmark.Summary{Tunnel: &benchmark.TunnelPath{Identity: "private"}}
	c := benchmark.Comparison{ID: "bench-test", Before: s}
	shared := shareBenchmark(report.New("benchmark", c)).Data.(benchmark.Comparison)
	if shared.Before.Tunnel != nil || c.Before.Tunnel == nil {
		t.Fatal(shared)
	}
}

func TestFQAutoCompareSkip(t *testing.T) {
	p, _ := benchmark.Preset("standard")
	calls := 0
	c, e := pairedTrial(t.Context(), nil, p, transaction.Options{Authorized: true, AlternateAccess: true, Temporary: true}, func(context.Context, benchmark.Profile) (benchmark.Summary, error) {
		calls++
		return benchmark.Summary{Complete: true}, nil
	}, func(before benchmark.Summary) (tuning.Plan, error) {
		if calls != 1 || !before.Complete {
			t.Fatal("planned before measuring")
		}
		return tuning.Plan{Intent: tuning.Intent{Set: map[string]string{"qdisc": "fq-auto"}}, Decisions: []tuning.Decision{{Key: "qdisc", Reason: "no pressure"}}}, nil
	})
	if e != nil || calls != 1 || c.Verdict != "Skipped" || c.Reason != "no pressure" || c.Transaction != "" {
		t.Fatal(c, e)
	}
}

func TestFQAutoSkipRedaction(t *testing.T) {
	c := benchmark.Comparison{Verdict: "Skipped", Reason: "queue secret0: secret0: cannot restore default fq_codel quantum 1500 with current MTU 1334; retry only when quantum matches MTU"}
	shared := shareBenchmark(report.New("benchmark", c)).Data.(benchmark.Comparison)
	if strings.Contains(shared.Reason, "secret0") || !strings.Contains(shared.Reason, "quantum") || !strings.Contains(shared.Reason, "MTU") {
		t.Fatal(shared.Reason)
	}
	for _, reason := range []string{"CPU quota unavailable", "memory headroom unavailable"} {
		c.Reason = reason + ": /sys/fs/cgroup/private.service: permission denied"
		shared := shareBenchmark(report.New("benchmark", c)).Data.(benchmark.Comparison)
		if shared.Reason != reason {
			t.Fatal(shared.Reason)
		}
	}
}
