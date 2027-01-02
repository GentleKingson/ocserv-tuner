package transaction

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
)

func (s *Store) releaseSnapshot(id ID) error {
	x, err := s.LoadSnapshot(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !x.Protected {
		return err
	}
	x.Protected = false
	return s.SaveSnapshot(x)
}

// Called under the executor lock. A missing history file after cleanup is
// normal: Prune expires summaries independently of the authoritative state.
func (s *Store) reconcile(r Status) error {
	err := s.publish(r)
	if r.State != Committed && r.State != RolledBack {
		return err
	}
	if !r.CleanupPending {
		// Older transactions have no pending bit. Only a still-protected
		// snapshot proves their terminal cleanup was interrupted.
		x, e := s.LoadSnapshot(r.ID)
		if errors.Is(e, os.ErrNotExist) || e == nil && !x.Protected {
			return err
		}
		if e != nil {
			return errors.Join(err, e)
		}
	}
	pending := r.CleanupPending
	r.CleanupPending = false
	path := filepath.Join(s.Root, "history", string(r.ID)+".json")
	if _, e := os.Lstat(path); errors.Is(e, os.ErrNotExist) {
		if e := save(path, r); e != nil {
			return errors.Join(err, e)
		}
	} else if e != nil {
		return errors.Join(err, e)
	}
	if e := s.releaseSnapshot(r.ID); e != nil {
		return errors.Join(err, e)
	}
	if pending {
		err = errors.Join(err, s.put(r))
	}
	return err
}

func (s *Store) finish(ctx context.Context, id ID) error {
	r, e := s.Status(id)
	if e != nil {
		return e
	}
	e = s.reconcile(r)
	if e == nil && r.Generation != 0 && r.Boot == boot() {
		e = s.Runtime.Disarm(ctx, string(id), r.Generation)
	}
	return e
}
func (s *Store) Timeout(ctx context.Context, id ID, g uint64) error {
	r, e := s.Status(id)
	if e != nil {
		return e
	}
	if r.reportable() || r.CleanupPending {
		return s.reconcileLocked(id)
	}
	if g == 0 || g != r.Generation || r.State == Committed || r.State == RolledBack || r.State == RecoveryRequired {
		return nil
	}
	if r.Boot == boot() && monotonic() < r.Deadline {
		return fmt.Errorf("timer fired early")
	}
	return s.recover(ctx, id, g, "", false, false)
}
func (s *Store) Recover(ctx context.Context, id ID) error {
	return s.recover(ctx, id, 0, "", false, true)
}

func (s *Store) RecoverRequest(ctx context.Context, id ID, request string, unarmed bool) error {
	if !ValidRequest(request) {
		return ErrAuthorization
	}
	return s.recover(ctx, id, 0, request, unarmed, false)
}

func (s *Store) recover(ctx context.Context, id ID, g uint64, request string, unarmed, local bool) error {
	if s.Runtime == nil {
		return ErrAuthorization
	}
	return s.exclusive(id, func() error {
		current, e := s.Status(id)
		if e != nil {
			return e
		}
		if request != "" {
			if current.RequestID != request {
				return ErrAuthorization
			}
			if unarmed {
				if current.Generation != 0 || current.State != Created && current.State != Preparing {
					return ErrBusy
				}
			} else if err := current.authorize(request); err != nil {
				return err
			}
		}
		if current.State == Committed || current.State == RolledBack {
			return s.reconcile(current)
		}
		return s.rollbackLocked(ctx, current, g, local)
	})
}

// The executor owning current must keep its lock through undo and cleanup.
func (s *Store) rollbackLocked(ctx context.Context, current Status, g uint64, local bool) error {
	id := current.ID
	// Generation zero precedes the first possible resource write. Never
	// execute an undo instruction contradicted by that invariant.
	if current.Generation == 0 && current.RequestID != "" {
		entries, err := os.ReadDir(filepath.Join(s.dir(id), "journal"))
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		if _, marker := os.Lstat(filepath.Join(s.dir(id), "required.json")); !errors.Is(marker, os.ErrNotExist) {
			err = errors.Join(err, marker, ErrIntegrity)
		}
		if len(entries) != 0 || current.Deadline != 0 || current.State != Created && current.State != Preparing && current.State != RecoveryRequired {
			err = errors.Join(err, ErrIntegrity)
		}
		if err == nil {
			err = s.releaseSnapshot(id)
		}
		if err == nil {
			if _, err = s.Transition(id, Event{To: RolledBack}, -1); err != nil {
				return err
			}
			return s.finish(ctx, id)
		}
		if _, e := s.Transition(id, Event{To: RollingBack}, -1); e != nil {
			return errors.Join(err, e)
		}
		return s.recoveryFailure(id, err)
	}
	if _, e := s.Transition(id, Event{To: RollingBack, Expected: g}, -1); e != nil {
		return e
	}
	entries, e := s.Entries(id)
	if errors.Is(e, os.ErrNotExist) && current.Generation == 0 {
		e = nil
	}
	failures := e
	bootID := boot()
	if current.Generation != 0 && (bootID == "" || current.Boot == "") {
		return s.recoveryFailure(id, fmt.Errorf("%w: cannot determine boot identity", ErrIntegrity))
	}
	newBoot := current.Boot != bootID
	repair := local && !newBoot && current.RequestID != "" && current.State == RecoveryRequired
	if newBoot && current.Generation != 0 {
		p, err := s.Plan(id)
		failures = errors.Join(failures, err)
		if err == nil {
			// Prepared writes must be a prefix of trial then persistence.
			// Never infer runtime-only from an incomplete journal.
			count, n := 0, len(p.Operations)
			for _, en := range entries {
				if en.Stage != "prepared" {
					continue
				}
				missingImage := en.Persistent && en.Operation.Kind == "sysctl" && en.Image == nil
				if missingImage || count >= 2*n || en.Persistent != (count >= n) || !reflect.DeepEqual(en.Operation, p.Operations[count%n]) {
					failures = errors.Join(failures, ErrIntegrity)
					break
				}
				count++
			}
			if current.Generation >= 2 && count < len(p.Operations) {
				failures = errors.Join(failures, ErrIntegrity)
			}
			if failures != nil {
				for _, op := range p.Operations {
					if op.Kind == "sysctl" {
						failures = errors.Join(failures, fmt.Errorf("inspect boot value for %s", op.Key))
					}
				}
			}
		}
	}
	type stepID struct {
		identity   string
		persistent bool
	}
	reverted := map[stepID]bool{}
	applied := map[stepID]Entry{}
	persisted := map[string]bool{}
	for _, en := range entries {
		key := stepID{en.Operation.Identity(), en.Persistent}
		if en.Persistent && en.Stage == "prepared" {
			persisted[key.identity] = true
		}
		if en.ReloadVia != current.ReloadVia && en.Operation.Kind != "" {
			return s.recoveryFailure(id, ErrIntegrity)
		}
		if en.Stage == "reverted" {
			reverted[key] = true
		}
		if en.Stage == "applied" || en.Stage == "verified" || en.Stage == "adjusting" || en.Stage == "restoring-default" {
			applied[key] = en
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		en := entries[i]
		if en.Stage != "prepared" {
			continue
		}
		key := stepID{en.Operation.Identity(), en.Persistent}
		bootValue := newBoot && en.Operation.Kind == "sysctl" && !en.Persistent
		if reverted[key] && !bootValue {
			continue
		}
		if actual, ok := applied[key]; ok {
			en = actual
		}
		en.Stage = "reverting"
		if err := s.Record(id, en); err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		if en.Queue != nil && en.Queue.Tunnel && en.Queue.Handle == "0:" {
			en.recordUndoMTU = func(mtu uint64) error {
				en.Stage, en.UndoMTU = "restoring-default", mtu
				return s.Record(id, en)
			}
		}
		en.bootRecovery = newBoot
		en.localRepair = repair
		var err error
		// Across boots a runtime-only change has already disappeared. A
		// persistent preparation requires checking the *new* kernel after
		// all shared file images have been unwound in reverse order.
		if !bootValue || persisted[key.identity] {
			err = s.Runtime.Execute(ctx, en, Undo)
		}
		en.Stage = "reverted"
		if err != nil {
			err = fmt.Errorf("%s: %w", en.Operation.Key, err)
			en.Stage = "failed"
			if errors.Is(err, ErrDrift) {
				en.Stage = "conflict"
			}
			en.Error = err.Error()
		}
		failures = errors.Join(failures, err, s.Record(id, en))
	}
	if len(entries) > 0 && !newBoot {
		p, err := s.Plan(id)
		if err == nil && failures == nil && repair && s.Runtime.restoredControl != nil {
			// Only after every undo is durable may a local retry check the
			// restarted service. Never change the approved plan on disk.
			control, checkErr := s.Runtime.restoredControl(ctx, entries)
			if checkErr != nil {
				return s.recoveryFailure(id, checkErr)
			}
			for i := range p.Operations {
				p.Operations[i].Control = &control
			}
		}
		if err == nil {
			err = s.health(ctx, id, p, false, false)
		}
		failures = errors.Join(failures, err)
	}
	if failures != nil {
		return s.recoveryFailure(id, failures)
	}
	if _, e = s.Transition(id, Event{To: RolledBack}, -1); e != nil {
		return e
	}
	return s.finish(ctx, id)
}

func (s *Store) recoveryFailure(id ID, cause error) error {
	_, err := s.Transition(id, Event{To: RecoveryRequired}, -1)
	if err == nil {
		var r Status
		r, err = s.Status(id)
		if err == nil {
			err = s.publish(r)
		}
	}
	return errors.Join(ErrPartial, cause, err)
}
