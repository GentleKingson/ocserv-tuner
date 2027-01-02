package transaction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type State string

const (
	Created          State = "CREATED"
	Preparing        State = "PREPARING"
	Armed            State = "ARMED"
	Applying         State = "APPLYING"
	Verifying        State = "VERIFYING"
	AwaitingConfirm  State = "AWAITING_CONFIRM"
	Committing       State = "COMMITTING"
	Committed        State = "COMMITTED"
	RollingBack      State = "ROLLING_BACK"
	RolledBack       State = "ROLLED_BACK"
	RecoveryRequired State = "RECOVERY_REQUIRED"
)

type Status struct {
	ID             ID            `json:"id"`
	RequestID      string        `json:"request_id,omitempty"`
	ApprovalDigest string        `json:"approval_digest,omitempty"`
	ReloadVia      string        `json:"reload_via,omitempty"`
	State          State         `json:"state"`
	Kind           string        `json:"kind"`
	Boot           string        `json:"boot_id"`
	PID            int           `json:"pid"`
	Generation     uint64        `json:"generation"`
	Deadline       time.Duration `json:"deadline_monotonic_ns"`
	Expires        time.Time     `json:"expires"`
	Created        time.Time     `json:"created"`
	Temporary      bool          `json:"temporary"`
	CleanupPending bool          `json:"cleanup_pending,omitempty"`
}
type Event struct {
	To         State
	Generation uint64
	Deadline   time.Duration
	Expected   uint64
}

func (s *Store) put(r Status) error {
	return saveSynced(filepath.Join(s.dir(r.ID), "state.json"), r, s.syncStateDir)
}
func (s *Store) Status(id ID) (Status, error) {
	var r Status
	if !validID(id) {
		return r, ErrIntegrity
	}
	if err := load(filepath.Join(s.dir(id), "state.json"), &r); err != nil {
		return r, err
	}
	managed := r.RequestID != "" || r.ApprovalDigest != "" || r.ReloadVia != ""
	if r.ID != id || managed && (!ValidRequest(r.RequestID) || !ValidApproval(r.ApprovalDigest) || r.ReloadVia != "occtl") {
		return r, ErrIntegrity
	}
	return r, nil
}
func (s *Store) History() ([]Status, error) {
	var out []Status
	items, e := os.ReadDir(filepath.Join(s.Root, "transactions"))
	if e != nil {
		return nil, e
	}
	for _, item := range items {
		if !item.IsDir() || !strings.HasPrefix(item.Name(), "tx-") {
			continue
		}
		r, e := s.Status(ID(item.Name()))
		if errors.Is(e, os.ErrNotExist) {
			// A freshly claimed directory can briefly precede its first state file.
			if _, err := os.Lstat(filepath.Join(s.dir(ID(item.Name())), "journal")); !errors.Is(err, os.ErrNotExist) {
				return nil, ErrIntegrity
			}
			continue
		}
		if e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, nil
}
func (s *Store) Active() (Status, error) {
	rows, e := s.History()
	var r Status
	if e != nil {
		return r, e
	}
	for _, row := range rows {
		if row.State != Committed && row.State != RolledBack {
			if r.ID != "" {
				return r, ErrIntegrity
			}
			r = row
		}
	}
	return r, nil
}

var sequence = map[State]State{Created: Preparing, Preparing: Armed, Armed: Applying, Applying: Verifying, Verifying: AwaitingConfirm, AwaitingConfirm: Committing, Committing: Committed, RollingBack: RolledBack, RecoveryRequired: RollingBack}
var ErrExpired = errors.New("transaction expired")

func (s *Store) Transition(id ID, ev Event, now time.Duration) (State, error) {
	var result State
	e := withLock(s.lockPath, false, func() error {
		r, e := s.Status(id)
		if e != nil {
			return e
		}
		result = r.State
		if r.State == Committed || r.State == RolledBack || ev.Expected != 0 && ev.Expected != r.Generation || ev.Generation != 0 && ev.Generation < r.Generation {
			return ErrBusy
		}
		if now < 0 {
			now = monotonic()
		}
		expired := r.Deadline > 0 && (now >= r.Deadline || r.Boot != boot()) && r.State != RollingBack && r.State != RecoveryRequired
		next := ev.To
		if expired {
			next = RollingBack
		}
		unarmed := r.RequestID != "" && r.Generation == 0 && next == RolledBack && (r.State == Created || r.State == Preparing || r.State == RecoveryRequired)
		if !unarmed && next != RollingBack && sequence[r.State] != next && !(r.State == RollingBack && next == RecoveryRequired) && !(r.State == AwaitingConfirm && next == AwaitingConfirm && ev.Generation > r.Generation) {
			return fmt.Errorf("invalid transition %s to %s", r.State, next)
		}
		if r.Temporary && next == Committing {
			return fmt.Errorf("trial cannot commit")
		}
		if next != RollingBack && ev.Deadline > 0 {
			if ev.Deadline <= now {
				return ErrExpired
			}
			r.Deadline = ev.Deadline
			r.Generation = ev.Generation
			r.Expires = time.Now().UTC().Add(ev.Deadline - now)
		}
		r.State = next
		r.CleanupPending = next == Committed || next == RolledBack
		r.PID = os.Getpid()
		if e = s.put(r); e != nil {
			return e
		}
		result = next
		if expired && ev.To != RollingBack {
			return ErrExpired
		}
		return nil
	})
	return result, e
}
