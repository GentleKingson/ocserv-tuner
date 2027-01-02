package transaction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

var requestPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var approvalPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func ValidRequest(id string) bool {
	return id != "00000000-0000-0000-0000-000000000000" && requestPattern.MatchString(id)
}

func ValidApproval(digest string) bool { return approvalPattern.MatchString(digest) }

func (r Status) authorize(request string) error {
	if request != r.RequestID {
		return ErrAuthorization
	}
	if r.State != AwaitingConfirm {
		return ErrBusy
	}
	if r.Boot != boot() || r.Deadline <= monotonic() {
		return ErrExpired
	}
	return nil
}

// FindRequest uses transaction states, not the prunable history summaries.
func (s *Store) FindRequest(request, approval string) (Status, error) {
	var found Status
	if !ValidRequest(request) {
		return found, ErrAuthorization
	}
	rows, err := s.History()
	if err != nil {
		return found, err
	}
	for _, r := range rows {
		if r.RequestID != request {
			continue
		}
		if found.ID != "" {
			return Status{}, ErrIntegrity
		}
		if approval != "" && r.ApprovalDigest != approval {
			return Status{}, fmt.Errorf("%w: request already bound to another approval", ErrDrift)
		}
		found = r
	}
	return found, nil
}

type Receipt struct {
	Owner          string `json:"owner"`
	RequestID      string `json:"request_id"`
	ID             ID     `json:"id"`
	ApprovalDigest string `json:"approval_digest"`
	State          State  `json:"state"`
	Generation     uint64 `json:"generation"`
}

func (r Status) receipt() Receipt {
	return Receipt{"ocservpilot", r.RequestID, r.ID, r.ApprovalDigest, r.State, r.Generation}
}

type RequestStatus struct {
	Receipt
	ExecutorActive   bool  `json:"executor_active"`
	RemainingSeconds int64 `json:"remaining_seconds"`
	NotExecuted      bool  `json:"not_executed,omitempty"`
}

func (s *Store) RequestStatus(id ID, request string) (RequestStatus, error) {
	var result RequestStatus
	if !validID(id) || !ValidRequest(request) {
		return result, ErrAuthorization
	}
	// Only probe an existing lock. A missing lock is not proof of inactivity.
	f, err := os.OpenFile(filepath.Join(s.dir(id), "executor.lock"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return result, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	f.Close()
	if err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
		return result, err
	}
	result.ExecutorActive = err != nil
	r, err := s.Status(id)
	if err != nil {
		return result, err
	}
	if r.RequestID != request {
		return RequestStatus{}, ErrAuthorization
	}
	result.Receipt = r.receipt()
	result.NotExecuted = r.Generation == 0 && r.State == RolledBack
	if r.State == AwaitingConfirm && r.Boot == boot() {
		left := max(0, r.Deadline-monotonic())
		result.RemainingSeconds = int64((left + time.Second - 1) / time.Second)
	}
	return result, nil
}

func (r Status) reportable() bool {
	return r.RequestID != "" && (r.State == Committed || r.State == RolledBack || r.State == RecoveryRequired)
}

// Caller holds the executor lock so a delayed failure cannot overwrite a
// subsequent successful repair. The private transaction tree stays 0700.
func (s *Store) publish(r Status) error {
	if !r.reportable() {
		return nil
	}
	dir := s.Root + "-receipts"
	if err := os.Mkdir(dir, 0711); err == nil {
		if err = syncDir(filepath.Dir(dir)); err != nil {
			return err
		}
	} else if !os.IsExist(err) {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0022 != 0 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return ErrIntegrity
	}
	if st.Mode().Perm() != 0711 {
		if err := os.Chmod(dir, 0711); err != nil {
			return err
		}
	}
	gid := os.Getegid()
	if s.Root == DefaultRoot {
		group, err := user.LookupGroup("ocservpilot")
		if err != nil {
			return err
		}
		gid, err = strconv.Atoi(group.Gid)
		if err != nil {
			return err
		}
	}
	path := filepath.Join(dir, r.RequestID+".json")
	data, err := json.Marshal(r.receipt())
	if err != nil {
		return err
	}
	old, err := Capture(path)
	if err != nil {
		return err
	}
	if old.Path != path {
		return ErrIntegrity
	}
	if old.UID == os.Geteuid() && old.GID == gid && old.Mode.Perm() == 0640 && bytes.Equal(old.Data, data) {
		return nil
	}
	f, err := os.CreateTemp(dir, ".receipt-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Chown(-1, gid)
	}
	if err == nil {
		err = f.Chmod(0640)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func (s *Store) reconcileLocked(id ID) error {
	return s.exclusive(id, func() error {
		r, err := s.Status(id)
		if err != nil {
			return err
		}
		return s.reconcile(r)
	})
}

func (s *Store) Republish() error {
	rows, err := s.History()
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.reportable() || row.CleanupPending {
			err = errors.Join(err, s.reconcileLocked(row.ID))
		}
	}
	return err
}
