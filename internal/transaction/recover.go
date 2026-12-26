package transaction

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func (s *Store) finish(ctx context.Context, id ID) error {
	r, e := s.Status(id)
	if e != nil {
		return e
	}
	if r.Generation != 0 {
		e = s.Runtime.Disarm(ctx, string(id), r.Generation)
	}
	if x, err := s.LoadSnapshot(id); err == nil {
		x.Protected = false
		e = errors.Join(e, s.SaveSnapshot(x))
	} else if !errors.Is(err, os.ErrNotExist) {
		e = errors.Join(e, err)
	}
	return errors.Join(e, save(filepath.Join(s.Root, "history", string(id)+".json"), r))
}
func (s *Store) Timeout(ctx context.Context, id ID, g uint64) error {
	r, e := s.Status(id)
	if e != nil {
		return e
	}
	if r.State == RecoveryRequired {
		return nil
	}
	if g == 0 || g != r.Generation || r.State == Committed || r.State == RolledBack {
		return nil
	}
	if r.Boot == boot() && monotonic() < r.Deadline {
		return fmt.Errorf("timer fired early")
	}
	return s.recover(ctx, id, g)
}
func (s *Store) Recover(ctx context.Context, id ID) error { return s.recover(ctx, id, 0) }
func (s *Store) recover(ctx context.Context, id ID, g uint64) error {
	if s.Runtime == nil {
		return ErrAuthorization
	}
	r, e := s.Status(id)
	if e != nil {
		return e
	}
	if r.State == Committed || r.State == RolledBack {
		return nil
	}
	if _, e = s.Transition(id, Event{To: RollingBack, Expected: g}, -1); e != nil {
		return e
	}
	return s.exclusive(id, func() error {
		current, e := s.Status(id)
		if e != nil {
			return e
		}
		if current.State != RollingBack {
			return ErrBusy
		}
		entries, e := s.Entries(id)
		if errors.Is(e, os.ErrNotExist) && current.Generation == 0 {
			e = nil
		}
		var failures error
		if e != nil {
			failures = e
		}
		type stepID struct {
			identity   string
			persistent bool
		}
		reverted := map[stepID]bool{}
		applied := map[stepID]Entry{}
		for _, en := range entries {
			key := stepID{en.Operation.Identity(), en.Persistent}
			if en.Stage == "reverted" {
				reverted[key] = true
			}
			if en.Stage == "applied" || en.Stage == "verified" || en.Stage == "restoring-default" {
				applied[key] = en
			}
		}
		for i := len(entries) - 1; i >= 0; i-- {
			en := entries[i]
			if en.Stage != "prepared" {
				continue
			}
			key := stepID{en.Operation.Identity(), en.Persistent}
			if reverted[key] {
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
			err := s.Runtime.Execute(ctx, en, Undo)
			en.Stage = "reverted"
			if err != nil {
				en.Stage = "failed"
				if errors.Is(err, ErrDrift) {
					en.Stage = "conflict"
				}
				en.Error = err.Error()
			}
			failures = errors.Join(failures, err, s.Record(id, en))
		}
		if len(entries) > 0 && current.Boot == boot() {
			p, err := s.Plan(id)
			if err == nil {
				err = s.health(ctx, id, p, false, false)
			}
			failures = errors.Join(failures, err)
		}
		if failures != nil {
			_, err := s.Transition(id, Event{To: RecoveryRequired}, -1)
			return errors.Join(ErrPartial, failures, err)
		}
		if _, e = s.Transition(id, Event{To: RolledBack}, -1); e != nil {
			return e
		}
		return s.finish(ctx, id)
	})
}
