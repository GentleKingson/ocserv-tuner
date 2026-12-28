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
			return nil, ErrBusy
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
	id := NewID("tx")
	e := withLock(s.lockPath, false, func() error {
		if e := s.packageReady(); e != nil {
			return e
		}
		if e := s.autoIdle(); e != nil {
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
		return s.put(Status{ID: id, Kind: kind, State: Created, Boot: boot(), PID: os.Getpid(), Temporary: kind == "trial", Created: time.Now().UTC()})
	})
	if e != nil {
		return "", e
	}
	return id, nil
}
