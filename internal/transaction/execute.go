package transaction

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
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
	Arm             func(context.Context, string, uint64, time.Duration) error
	Disarm          func(context.Context, string, uint64) error
	Prepare         func(context.Context, tuning.Operation, bool) (Entry, error)
	Execute         func(context.Context, Entry, Phase) error
	Check           func(context.Context, tuning.Plan) (Health, error)
	restoredControl func(context.Context, []Entry) (ocserv.Control, error)
}

type Options struct {
	Verify                                                            func(context.Context) error
	RequestID, ApprovalDigest, ReloadVia                              string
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
	// Rename may already have published gen. Keep both timers until the
	// durable state tells the timeout handler which one owns rollback.
	if errors.Is(e, ErrUncertain) {
		return e
	}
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
	return s.exclusive(id, func() error {
		r, e := s.Status(id)
		if e != nil {
			return e
		}
		if r.RequestID != "" || r.State != AwaitingConfirm || extra <= 0 || extra > 24*time.Hour {
			return ErrBusy
		}
		if s.Runtime == nil {
			return ErrAuthorization
		}
		if r.Deadline <= monotonic() || r.Boot != boot() {
			e = ErrExpired
		} else {
			e = s.arm(ctx, id, AwaitingConfirm, r.Deadline-monotonic()+extra)
		}
		if errors.Is(e, ErrExpired) {
			return errors.Join(e, s.rollbackLocked(context.WithoutCancel(ctx), r, 0, false))
		}
		return e
	})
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

func (s *Store) step(ctx context.Context, id ID, op tuning.Operation, persistent bool, reload string) error {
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
	en.ReloadVia = reload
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
	if o.RequestID != "" {
		if !ValidApproval(o.ApprovalDigest) {
			return "", ErrAuthorization
		}
		prior, err := s.FindRequest(o.RequestID, o.ApprovalDigest)
		if err != nil || prior.ID != "" {
			return prior.ID, err
		}
	}
	if o.ApprovalDigest != "" && !p.Approved(o.ReloadVia, o.ApprovalDigest) {
		return "", ErrDrift
	}
	if o.RequestID != "" || o.ApprovalDigest != "" || o.ReloadVia != "" {
		if o.RequestID == "" || o.ReloadVia != "occtl" || o.Temporary || o.AutoConfirm || o.AllowRestart || !o.AlternateAccess || o.Timeout != 120*time.Second {
			return "", ErrAuthorization
		}
		allowedModule := p.Intent.Module == "ocserv" || p.Intent.Module == "transport" && p.Intent.Dedicated
		if !allowedModule || !p.Intent.ApplyRecommended || len(p.Intent.Set) != 0 {
			return "", ErrAuthorization
		}
	}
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
		if o.RequestID != "" {
			if sp.Module != p.Intent.Module || sp.Explicit || op.Restore != "" || op.Kind == "ocserv" && op.Scope.Service != "ocserv.service" {
				return "", ErrAuthorization
			}
			if op.Control == nil || op.Kind == "ocserv" && op.Control.Config != op.Scope.Config || op.Kind == "sysctl" && op.BootBefore == nil {
				return "", ErrIntegrity
			}
		}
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
	id, executor, e := s.claim(kind, o)
	if e != nil || executor == nil {
		return id, e
	}
	defer executor.Close()
	e = func() error {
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
			if e := s.step(ctx, id, op, false, o.ReloadVia); e != nil {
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
	}()
	if e != nil {
		return id, s.abortLocked(ctx, id, e)
	}
	if o.AutoConfirm {
		e = s.confirmLocked(ctx, id, "")
	}
	return id, e
}

func (s *Store) abortLocked(ctx context.Context, id ID, cause error) error {
	// A failed directory sync can still leave COMMITTED visible. Never
	// undo a published commit or infer rollback from terminal cleanup.
	r, readErr := s.Status(id)
	if readErr != nil || r.State == Committed || r.State == RolledBack {
		return errors.Join(cause, readErr)
	}
	if err := s.rollbackLocked(context.WithoutCancel(ctx), r, 0, false); err != nil {
		if errors.Is(err, ErrBusy) || errors.Is(err, ErrPartial) {
			return errors.Join(cause, err)
		}
		// Receipt and cleanup errors after ROLLED_BACK are not undo failures.
		after, readErr := s.Status(id)
		if readErr != nil || after.State != RolledBack {
			return errors.Join(ErrPartial, cause, err, readErr)
		}
		return errors.Join(cause, err)
	}
	if r.Generation == 0 {
		return cause
	}
	return errors.Join(ErrReverted, cause)
}

func (s *Store) Confirm(ctx context.Context, id ID) error {
	return s.ConfirmRequest(ctx, id, "")
}

func (s *Store) ConfirmRequest(ctx context.Context, id ID, request string) error {
	if s.Runtime == nil {
		return ErrAuthorization
	}
	return s.exclusive(id, func() error {
		return s.confirmLocked(ctx, id, request)
	})
}

func (s *Store) confirmLocked(ctx context.Context, id ID, request string) error {
	r, e := s.Status(id)
	if e != nil {
		return e
	}
	if request != "" {
		if err := r.authorize(request); err != nil {
			return err
		}
	}
	if r.State != AwaitingConfirm || r.Temporary {
		return ErrBusy
	}
	e = func() error {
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
			if en.Persistent || en.ReloadVia != r.ReloadVia || verified >= len(p.Operations) || !reflect.DeepEqual(en.Operation, p.Operations[verified]) {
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
			if e = s.step(ctx, id, op, true, r.ReloadVia); e != nil {
				return e
			}
		}
		if e = s.health(ctx, id, p, false, false); e != nil {
			return e
		}
		_, e = s.Transition(id, Event{To: Committed}, -1)
		return e
	}()
	if e != nil {
		return s.abortLocked(ctx, id, e)
	}
	return s.finish(ctx, id)
}
