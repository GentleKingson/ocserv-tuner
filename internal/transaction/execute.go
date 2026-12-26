package transaction

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

type Phase string

const (
	Trial   Phase = "trial"
	Verify  Phase = "verify"
	Persist Phase = "persist"
	Undo    Phase = "undo"
)

type Runtime struct {
	Arm     func(context.Context, string, uint64, time.Duration) error
	Disarm  func(context.Context, string, uint64) error
	Prepare func(context.Context, tuning.Operation, bool) (Entry, error)
	Execute func(context.Context, Entry, Phase) error
	Check   func(context.Context, tuning.Plan) (Health, error)
}

type Options struct {
	Verify                                                            func(context.Context) error
	Authorized, AllowRestart, AutoConfirm, Temporary, AlternateAccess bool
	Timeout, Verification                                             time.Duration
}

var ErrPartial = errors.New("recovery incomplete")
var ErrReverted = errors.New("changes reverted")
var ErrAuthorization = errors.New("additional authorization required")

func (s *Store) arm(ctx context.Context, id ID, next State, delay time.Duration) error {
	r, e := s.Status(id)
	if e != nil {
		return e
	}
	if delay <= 0 || delay > 24*time.Hour {
		return fmt.Errorf("invalid deadline")
	}
	gen := r.Generation + 1
	deadline := monotonic() + delay
	if e = s.Runtime.Arm(ctx, string(id), gen, delay); e != nil {
		return e
	}
	_, e = s.Transition(id, Event{To: next, Expected: r.Generation, Generation: gen, Deadline: deadline}, -1)
	if e != nil {
		return errors.Join(e, s.Runtime.Disarm(context.WithoutCancel(ctx), string(id), gen))
	}
	if r.Generation != 0 {
		if err := s.Runtime.Disarm(ctx, string(id), r.Generation); err != nil {
			return s.Record(id, Entry{Stage: "cleanup-failed", Error: err.Error()})
		}
	}
	return nil
}

func (s *Store) Extend(ctx context.Context, id ID, extra time.Duration) error {
	err := s.exclusive(id, func() error {
		r, e := s.Status(id)
		if e != nil {
			return e
		}
		if r.State != AwaitingConfirm || extra <= 0 || extra > 24*time.Hour {
			return ErrBusy
		}
		if r.Deadline <= monotonic() || r.Boot != boot() {
			return ErrExpired
		}
		return s.arm(ctx, id, AwaitingConfirm, r.Deadline-monotonic()+extra)
	})
	if errors.Is(err, ErrExpired) {
		return errors.Join(err, s.Recover(context.WithoutCancel(ctx), id))
	}
	return err
}

func (s *Store) live(id ID, want State) error {
	r, e := s.Status(id)
	if e != nil {
		return e
	}
	if r.State != want || r.Boot != boot() || r.Deadline <= monotonic() {
		return ErrExpired
	}
	return nil
}

func (s *Store) step(ctx context.Context, id ID, op tuning.Operation, persistent bool, intent tuning.Intent) error {
	state, phase := Applying, Trial
	if persistent {
		state, phase = Committing, Persist
	}
	if e := s.live(id, state); e != nil {
		return e
	}
	en, e := s.Runtime.Prepare(ctx, op, persistent)
	if e != nil {
		return e
	}
	en.Operation = op
	en.Persistent = persistent
	if en.Image != nil {
		if e = s.captureImage(id, en); e != nil {
			return e
		}
		if op.Kind != "sysctl" || persistent {
			if e = s.historical(&en); e != nil {
				return e
			}
		}
	}
	en.Stage = "prepared"
	if e = s.Record(id, en); e != nil {
		return e
	}
	if e = s.live(id, state); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if phase == Trial && op.Key == "qdisc" && intent.Set["qdisc"] == "fq-auto" {
		en.fqTrial = &intent
	}
	if e = s.Runtime.Execute(ctx, en, phase); e != nil {
		return e
	}
	en.Stage = "applied"
	if e = s.Record(id, en); e != nil {
		return e
	}
	if e = s.Runtime.Execute(ctx, en, Verify); e != nil {
		return e
	}
	en.Stage = "verified"
	return s.Record(id, en)
}

func validTarget(sp tuning.Spec, op tuning.Operation) bool {
	return sp.Valid(op.Target) || op.Restore != "" && op.Key == "dpd" && op.Target == "0"
}
func (s *Store) Apply(ctx context.Context, p tuning.Plan, o Options) (ID, error) {
	if len(p.Operations) == 0 {
		return "", nil
	}
	if p.Hash() != p.Digest || p.Schema != 1 || p.Tool != report.Version || p.Rules != 1 || p.BootID != boot() {
		return "", ErrIntegrity
	}
	if !o.Authorized || o.Temporary && o.AutoConfirm || s.Runtime == nil {
		return "", ErrAuthorization
	}
	if o.Timeout == 0 {
		o.Timeout = 120 * time.Second
	}
	if o.Verification == 0 {
		o.Verification = time.Minute
	}
	if o.Timeout < time.Second || o.Timeout > 24*time.Hour || o.Verification < time.Second || o.Verification > 24*time.Hour {
		return "", fmt.Errorf("invalid duration")
	}
	for _, op := range p.Operations {
		sp, ok := tuning.Lookup(op.Key)
		if !ok || sp.Kind != op.Kind || !validTarget(sp, op) || op.Activation != sp.Activation || op.Risk != sp.Risk {
			return "", ErrIntegrity
		}
		if op.Kind == "qdisc" && (op.Scope.Identity != "" && !o.Temporary || strings.HasPrefix(op.Target, "fq maxrate ") && op.Scope.Identity == "") {
			return "", ErrAuthorization
		}
		if !sp.Valid(op.Target) {
			snap, err := s.LoadSnapshot(ID(op.Restore))
			if err != nil {
				return "", err
			}
			found := false
			for _, original := range snap.Operations {
				if original.Identity() == op.Identity() && original.Before == op.Target {
					found = true
					break
				}
			}
			if !found {
				return "", ErrIntegrity
			}
		}
		if op.Activation == "restart" && !o.AllowRestart || !o.AlternateAccess && (op.Kind != "sysctl" || op.Risk != "low") || o.AutoConfirm && (sp.Explicit || op.Risk != "low" || op.Activation == "new-connection" || op.Kind == "sysctl") {
			return "", ErrAuthorization
		}
	}
	kind := "apply"
	if o.Temporary {
		kind = "trial"
	}
	id, e := s.Claim(kind)
	if e != nil {
		return "", e
	}
	e = s.exclusive(id, func() error {
		if _, e := s.Transition(id, Event{To: Preparing}, -1); e != nil {
			return e
		}
		if e := s.health(ctx, id, p, true, false); e != nil {
			return e
		}
		if e := s.Prepare(id, p); e != nil {
			return e
		}
		if e := s.arm(ctx, id, Armed, time.Minute); e != nil {
			return e
		}
		if _, e := s.Transition(id, Event{To: Applying}, -1); e != nil {
			return e
		}
		for _, op := range p.Operations {
			if e := s.step(ctx, id, op, false, p.Intent); e != nil {
				return e
			}
		}
		if e := s.arm(ctx, id, Verifying, o.Verification); e != nil {
			return e
		}
		if e := s.health(ctx, id, p, false, o.AutoConfirm); e != nil {
			return e
		}
		if o.Verify != nil {
			current, e := s.Status(id)
			if e != nil {
				return e
			}
			child, cancel := context.WithTimeout(ctx, current.Deadline-monotonic())
			defer cancel()
			if e = o.Verify(child); e != nil {
				return e
			}
			if e = s.health(ctx, id, p, false, o.AutoConfirm); e != nil {
				return e
			}
		}
		return s.arm(ctx, id, AwaitingConfirm, o.Timeout)
	})
	if e != nil {
		return id, s.abort(ctx, id, e)
	}
	if o.AutoConfirm {
		e = s.Confirm(ctx, id)
	}
	return id, e
}

func (s *Store) abort(ctx context.Context, id ID, cause error) error {
	r, readErr := s.Status(id)
	if e := s.Recover(context.WithoutCancel(ctx), id); e != nil {
		return errors.Join(ErrPartial, cause, e)
	}
	if readErr == nil && r.Generation == 0 {
		return cause
	}
	return errors.Join(ErrReverted, cause)
}

func (s *Store) Confirm(ctx context.Context, id ID) error {
	if s.Runtime == nil {
		return ErrAuthorization
	}
	started := false
	e := s.exclusive(id, func() error {
		r, e := s.Status(id)
		if e != nil {
			return e
		}
		if r.State != AwaitingConfirm || r.Temporary {
			return ErrBusy
		}
		started = true
		if e = s.arm(ctx, id, Committing, time.Minute); e != nil {
			return e
		}
		p, e := s.Plan(id)
		if e != nil {
			return e
		}
		entries, e := s.Entries(id)
		if e != nil {
			return e
		}
		verified := 0
		for _, en := range entries {
			if en.Stage != "verified" {
				continue
			}
			if en.Persistent || verified >= len(p.Operations) || !reflect.DeepEqual(en.Operation, p.Operations[verified]) {
				return ErrIntegrity
			}
			if e = s.Runtime.Execute(ctx, en, Verify); e != nil {
				return e
			}
			verified++
		}
		if verified != len(p.Operations) {
			return ErrIntegrity
		}
		for _, op := range p.Operations {
			if e = s.step(ctx, id, op, true, p.Intent); e != nil {
				return e
			}
		}
		if e = s.health(ctx, id, p, false, false); e != nil {
			return e
		}
		if _, e = s.Transition(id, Event{To: Committed}, -1); e != nil {
			return e
		}
		started = false
		return s.finish(ctx, id)
	})
	if e != nil && started {
		r, readErr := s.Status(id)
		if readErr != nil || r.State == Committed {
			return errors.Join(e, readErr)
		}
		return s.abort(ctx, id, e)
	}
	return e
}
