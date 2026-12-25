package transaction

// Maintenance shares Claim's lock without entering the tuning recovery journal.
// dpkg has its own recovery semantics.
func (s *Store) Maintenance(fn func() error) error {
	return withLock(s.lockPath, true, func() error {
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
