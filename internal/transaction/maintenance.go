package transaction

import (
	"fmt"
	"os"
	"path/filepath"
)

func (s *Store) packageReady() error {
	path := filepath.Join(s.Root, "installation", "pending.json")
	if _, e := os.Lstat(path); os.IsNotExist(e) {
		return nil
	} else if e != nil {
		return e
	}
	return fmt.Errorf("%w: inspect interrupted package operation %s", ErrBusy, path)
}

// Maintenance shares Claim's lock without entering the tuning recovery journal.
// dpkg has its own recovery semantics.
func (s *Store) Maintenance(fn func() error) error {
	return s.withIdleStore(func() error {
		if e := s.autoIdle(); e != nil {
			return e
		}
		return fn()
	})
}

func (s *Store) withIdleStore(fn func() error) error {
	return withLock(s.lockPath, true, func() error {
		if e := s.packageReady(); e != nil {
			return e
		}
		current, e := s.Active()
		if e != nil {
			return e
		}
		if current.ID != "" {
			return ErrBusy
		}
		return fn()
	})
}
