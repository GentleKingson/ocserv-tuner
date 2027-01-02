package transaction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var ErrBusy = errors.New("active transaction")

// State checks also return ErrBusy. Only a failed flock proves contention.
var ErrLockBusy = fmt.Errorf("%w: lock held", ErrBusy)

func withLock(path string, nonblock bool, fn func() error) error {
	f, e := acquireLock(path, nonblock)
	if e != nil {
		return e
	}
	defer f.Close()
	return fn()
}

func acquireLock(path string, nonblock bool) (*os.File, error) {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	flags := syscall.LOCK_EX
	if nonblock {
		flags |= syscall.LOCK_NB
	}
	if e = syscall.Flock(int(f.Fd()), flags); e != nil {
		f.Close()
		if errors.Is(e, syscall.EWOULDBLOCK) {
			return nil, ErrLockBusy
		}
		return nil, e
	}
	return f, nil
}
func (s *Store) exclusive(id ID, fn func() error) error {
	if !validID(id) {
		return ErrIntegrity
	}
	return withLock(filepath.Join(s.dir(id), "executor.lock"), true, fn)
}
func boot() string {
	raw, e := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if e != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

var start = time.Now()

func monotonic() time.Duration {
	raw, e := os.ReadFile("/proc/uptime")
	if e == nil && len(strings.Fields(string(raw))) > 0 {
		v, e := strconv.ParseFloat(strings.Fields(string(raw))[0], 64)
		if e == nil {
			return time.Duration(v * 1e9)
		}
	}
	return time.Since(start)
}
func (s *Store) Claim(kind string) (ID, error) {
	id, executor, err := s.claim(kind, Options{})
	if executor != nil {
		executor.Close()
	}
	return id, err
}

// A nil executor on success means a prior invocation owns this UUID.
func (s *Store) claim(kind string, o Options) (ID, *os.File, error) {
	id := NewID("tx")
	var executor *os.File
	e := withLock(s.lockPath, false, func() error {
		if o.RequestID != "" {
			prior, err := s.FindRequest(o.RequestID, o.ApprovalDigest)
			if err != nil || prior.ID != "" {
				id = prior.ID
				return err
			}
		}
		if e := s.packageReady(); e != nil {
			return e
		}
		if current, e := s.Active(); e != nil {
			return e
		} else if current.ID != "" {
			return fmt.Errorf("%w: %s", ErrBusy, current.ID)
		}
		if e := mkdir(s.dir(id)); e != nil {
			return e
		}
		var err error
		executor, err = acquireLock(filepath.Join(s.dir(id), "executor.lock"), true)
		if err != nil {
			return err
		}
		return s.put(Status{ID: id, Kind: kind, State: Created, Boot: boot(), PID: os.Getpid(), Temporary: kind == "trial", Created: time.Now().UTC(),
			RequestID: o.RequestID, ApprovalDigest: o.ApprovalDigest, ReloadVia: o.ReloadVia})
	})
	if e != nil {
		if executor != nil {
			executor.Close()
		}
		return "", nil, e
	}
	return id, executor, nil
}
