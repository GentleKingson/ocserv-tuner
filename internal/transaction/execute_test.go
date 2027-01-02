package transaction

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func trialPlan() tuning.Plan {
	p := tuning.Plan{Schema: 1, Tool: report.Version, Rules: 1, BootID: boot(), Operations: []tuning.Operation{{Kind: "ocserv", Key: "dpd", Before: "90", Target: "30", Activation: "reload", Risk: "medium"}}, RequiredChecks: []string{"service"}}
	p.Digest = p.Hash()
	return p
}

func fakeRuntime(path string) *Runtime {
	return &Runtime{Arm: func(context.Context, string, uint64, time.Duration) error { return nil }, Disarm: func(context.Context, string, uint64) error { return nil },
		Check: func(context.Context, tuning.Plan) (Health, error) {
			return Health{Checks: map[string]bool{"service": true}}, nil
		},
		Prepare: func(ctx context.Context, op tuning.Operation, persistent bool) (Entry, error) {
			return Entry{Operation: op, Persistent: persistent}, nil
		},
		Execute: func(ctx context.Context, en Entry, phase Phase) error {
			if en.Persistent {
				return nil
			}
			raw, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			switch phase {
			case Trial:
				if string(raw) != en.Operation.Before {
					return ErrDrift
				}
				return os.WriteFile(path, []byte(en.Operation.Target), 0600)
			case Verify:
				if string(raw) != en.Operation.Target {
					return ErrDrift
				}
			case Undo:
				if string(raw) == en.Operation.Before {
					return nil
				}
				if string(raw) != en.Operation.Target {
					return ErrDrift
				}
				return os.WriteFile(path, []byte(en.Operation.Before), 0600)
			}
			return nil
		}}
}

func TestApprovalRejectsBeforeClaim(t *testing.T) {
	s := testStore(t)
	path := filepath.Join(s.Root, "value")
	fixtureFile(t, path, "90")
	s.Runtime = fakeRuntime(path)
	p, o := managedPlan()
	last := p.Operations[0]
	last.Key = "mobile-dpd"
	p.Operations = append(p.Operations, last)
	o.ApprovalDigest = p.ApprovalDigest("occtl")
	for _, change := range []func(*tuning.Plan){
		func(q *tuning.Plan) { q.Operations = nil },
		func(q *tuning.Plan) { q.Operations = q.Operations[:1] },
		func(q *tuning.Plan) { q.Operations = append(q.Operations, last) },
		func(q *tuning.Plan) { q.Operations[1].Before = "91" },
		func(q *tuning.Plan) { slices.Reverse(q.Operations) },
		func(q *tuning.Plan) { q.BootID = "different" },
		func(q *tuning.Plan) { q.Cost.Peak = 1 },
	} {
		q := p
		q.Operations = slices.Clone(p.Operations)
		change(&q)
		q.Digest = q.Hash()
		if id, err := s.Apply(t.Context(), q, o); id != "" || !errors.Is(err, ErrDrift) {
			t.Fatal(id, err)
		}
	}
	if rows, err := s.History(); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if v, err := os.ReadFile(path); err != nil || string(v) != "90" {
		t.Fatal(string(v), err)
	}
}

func TestConfirmMissingVerification(t *testing.T) {
	s := testStore(t)
	path := filepath.Join(s.Root, "value")
	fixtureFile(t, path, "90")
	s.Runtime = fakeRuntime(path)
	id, err := s.Apply(t.Context(), trialPlan(), Options{Authorized: true, AlternateAccess: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(s.dir(id), "journal", "00000003.json")); err != nil {
		t.Fatal(err)
	}
	if err = s.Confirm(t.Context(), id); !errors.Is(err, ErrIntegrity) || !errors.Is(err, ErrReverted) {
		t.Fatal("incomplete journal", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "90" {
		t.Fatal(string(b), err)
	}
}

func TestRollbackDuringExtend(t *testing.T) {
	s := testStore(t)
	path := filepath.Join(s.Root, "value")
	fixtureFile(t, path, "90")
	s.Runtime = fakeRuntime(path)
	ctx := t.Context()
	id, err := s.Apply(ctx, trialPlan(), Options{Authorized: true, AlternateAccess: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Runtime.Arm = func(context.Context, string, uint64, time.Duration) error {
		if err := s.Recover(ctx, id); !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		return nil
	}
	if err := s.Extend(ctx, id, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx, id); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "90" {
		t.Fatal(string(b), err)
	}
}

func TestPreparedCrash(t *testing.T) {
	if root := os.Getenv("TUNER_CRASH_TEST"); root != "" {
		s, e := Open(root)
		if e != nil {
			t.Fatal(e)
		}
		s.Runtime = fakeRuntime(filepath.Join(root, "value"))
		run := s.Runtime.Execute
		s.Runtime.Execute = func(ctx context.Context, en Entry, phase Phase) error {
			e := run(ctx, en, phase)
			if e == nil && phase == Trial {
				os.Exit(42)
			}
			return e
		}
		s.Apply(t.Context(), trialPlan(), Options{Authorized: true, AlternateAccess: true})
		t.Fatal("did not crash")
	}
	s := testStore(t)
	path := filepath.Join(s.Root, "value")
	if e := os.WriteFile(path, []byte("90"), 0600); e != nil {
		t.Fatal(e)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPreparedCrash$")
	cmd.Env = append(os.Environ(), "TUNER_CRASH_TEST="+s.Root)
	if e := cmd.Run(); e == nil || cmd.ProcessState.ExitCode() != 42 {
		t.Fatal(e)
	}
	r, e := s.Active()
	if e != nil || r.State != Applying {
		t.Fatal(r, e)
	}
	s.Runtime = fakeRuntime(path)
	run := s.Runtime.Execute
	count := 0
	s.Runtime.Execute = func(ctx context.Context, en Entry, p Phase) error {
		if p == Undo {
			count++
		}
		return run(ctx, en, p)
	}
	for range 2 {
		if e = s.Recover(t.Context(), r.ID); e != nil {
			t.Fatal(e)
		}
	}
	b, e := os.ReadFile(path)
	if e != nil || string(b) != "90" || count != 1 {
		t.Fatal(string(b), e, count)
	}
	id, e := s.Apply(t.Context(), trialPlan(), Options{Authorized: true, AlternateAccess: true})
	if e != nil {
		t.Fatal(e)
	}
	s.Runtime.Disarm = func(context.Context, string, uint64) error { return errors.New("cleanup") }
	if e = s.Confirm(t.Context(), id); e == nil {
		t.Fatal("lost cleanup error")
	}
	s.Recover(t.Context(), id)
	r, e = s.Status(id)
	if e != nil || r.State != Committed || count != 1 {
		t.Fatal(r, e)
	}
	if (Health{}).Validate(trialPlan(), false) == nil {
		t.Fatal("missing health")
	}
}

func TestPartialRecoveryRetry(t *testing.T) {
	s := testStore(t)
	path := filepath.Join(s.Root, "value")
	s.Runtime = fakeRuntime(path)
	calls := 0
	conflict := true
	s.Runtime.Execute = func(ctx context.Context, en Entry, p Phase) error {
		if p == Undo {
			if en.Operation.Key == "dpd" && conflict {
				return ErrDrift
			}
			if en.Operation.Key == "mobile-dpd" {
				calls++
			}
		}
		return nil
	}
	p := trialPlan()
	op := p.Operations[0]
	op.Key = "mobile-dpd"
	p.Operations = append(p.Operations, op)
	p.Digest = p.Hash()
	id, e := s.Apply(t.Context(), p, Options{Authorized: true, AlternateAccess: true})
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Recover(t.Context(), id); !errors.Is(e, ErrPartial) {
		t.Fatal(e)
	}
	conflict = false
	if e = s.Recover(t.Context(), id); e != nil || calls != 1 {
		t.Fatal(calls, e)
	}
}

func TestRecoveryPreflightFailure(t *testing.T) {
	s := testStore(t)
	s.Runtime = fakeRuntime(filepath.Join(s.Root, "value"))
	s.Runtime.Check = func(context.Context, tuning.Plan) (Health, error) { return Health{}, errors.New("preflight") }
	id, e := s.Apply(t.Context(), trialPlan(), Options{Authorized: true, AlternateAccess: true})
	if e == nil || errors.Is(e, ErrReverted) || errors.Is(e, ErrPartial) {
		t.Fatal(id, e)
	}
}
