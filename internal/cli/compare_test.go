package cli

import (
	"context"
	"errors"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
	"path/filepath"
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
	if e == nil || !restored || calls != 2 || len(delays) != 2 || delays[1] != 300*time.Second {
		t.Fatal(e, restored, calls, delays)
	}
}
