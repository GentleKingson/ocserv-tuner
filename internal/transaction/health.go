package transaction

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

type Health struct {
	Checks   map[string]bool
	Evidence map[string]string
	Pending  []string
}

func (h Health) Validate(p tuning.Plan, auto bool) error {
	for _, k := range p.RequiredChecks {
		if !h.Checks[k] {
			return fmt.Errorf("required check missing: %s", k)
		}
	}
	if auto && len(h.Pending) > 0 {
		return fmt.Errorf("pending checks: %v", h.Pending)
	}
	return nil
}

func (s *Store) health(ctx context.Context, id ID, p tuning.Plan, initial, auto bool) error {
	h, e := s.Runtime.Check(ctx, p)
	if e != nil {
		return e
	}
	if e = h.Validate(p, auto); e != nil {
		return e
	}
	path := filepath.Join(s.dir(id), "health-before.json")
	if initial {
		return save(path, h)
	}
	var before Health
	if e = load(path, &before); e != nil {
		return e
	}
	for k, v := range before.Evidence {
		if h.Evidence[k] != v {
			return fmt.Errorf("lost or changed capability: %s", k)
		}
	}
	return save(filepath.Join(s.dir(id), "verification.json"), h)
}
