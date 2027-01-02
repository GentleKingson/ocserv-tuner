package transaction

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func BootID() string { return boot() }

func (s *Store) Latest() (Status, error) {
	rows, e := s.History()
	var last Status
	for _, r := range rows {
		if r.State == Committed && r.Created.After(last.Created) {
			last = r
		}
	}
	return last, e
}

func Current(ctx context.Context, op tuning.Operation) (string, error) {
	sp, ok := tuning.Lookup(op.Key)
	if !ok || sp.Kind != op.Kind {
		return "", ErrIntegrity
	}
	switch op.Kind {
	case "ocserv":
		img, e := Capture(op.Scope.Config)
		if e != nil {
			return "", e
		}
		return ocserv.Value(img.Data, "", op.Key)
	case "systemd":
		return system.Limit(ctx, system.Exec, op.Scope.Service)
	case "sysctl":
		return readValue(Adapter{Root: "/"}.kernel(op.Key))
	case "qdisc":
		q, e := network.ReadQueue(ctx, system.Exec, op.Scope.Device)
		if e != nil {
			return "", e
		}
		return q.Value(), nil
	}
	return "", ErrIntegrity
}

func (s *Store) Manual(ctx context.Context) (ID, error) {
	r, e := s.Active()
	if e != nil || r.ID != "" {
		return "", errors.Join(e, ErrBusy)
	}
	b, e := s.LoadSnapshot("baseline")
	if e != nil {
		return "", e
	}
	for j, op := range b.Operations {
		v, e := Current(ctx, op)
		if e != nil {
			return "", e
		}
		b.Operations[j].Before = v
		if b.Images == nil {
			b.Images = map[string]FileImage{}
		}
		if prev, ok := b.Images[op.Identity()]; ok {
			path := prev.Path
			if op.Kind == "ocserv" {
				path = op.Scope.Config
			}
			img, e := Capture(path)
			if e != nil {
				return "", e
			}
			if img.Path != prev.Path {
				return "", ErrDrift
			}
			b.Images[op.Identity()] = img
		}
	}
	b.ID = NewID("snap")
	b.Manual = true
	b.Created = time.Now().UTC()
	return b.ID, s.SaveSnapshot(b)
}

func persistentMatch(img FileImage, op tuning.Operation, strict bool) (bool, error) {
	now, e := Capture(img.Path)
	if e != nil {
		return false, e
	}
	if now.Path != img.Path {
		return false, ErrDrift
	}
	before, had, e := ocserv.OptionalValue(img.Data, "", op.Key)
	if e != nil {
		return false, errors.Join(ErrIntegrity, e)
	}
	current, has, e := ocserv.OptionalValue(now.Data, "", op.Key)
	if e != nil {
		return false, errors.Join(ErrDrift, e)
	}
	if had == has && before == current {
		return true, nil
	}
	if strict && current != op.Target {
		return false, ErrDrift
	}
	return false, nil
}
func (s *Store) RestorePlan(ctx context.Context, id ID, drift bool) (tuning.Plan, error) {
	p := tuning.Plan{Schema: 1, Tool: report.Version, Rules: 1, BootID: boot(), RequiredChecks: []string{"service", "routes", "listeners", "readback"}}
	snap, e := s.LoadSnapshot(id)
	if e != nil {
		return p, e
	}
	if !snap.Manual && id != "baseline" {
		slices.Reverse(snap.Operations)
	}
	for _, op := range snap.Operations {
		now, e := Current(ctx, op)
		if e != nil {
			return p, e
		}
		target := op.Before
		if drift {
			target = op.Target
		}
		same := true
		if op.Kind == "sysctl" && !drift {
			if img, ok := snap.Images[op.Identity()]; ok {
				same, e = persistentMatch(img, op, !snap.Manual && id != "baseline")
				if e != nil {
					return p, e
				}
			}
		}
		if now == target && same {
			continue
		}
		if !drift && !snap.Manual && id != "baseline" && now != op.Target && now != target {
			return p, ErrDrift
		}
		op.Restore = string(id)
		op.Before = now
		op.Target = target
		op.DependsOn = nil
		op.Control, op.BootBefore = nil, nil
		if op.Scope.Host != p.BootID {
			return p, fmt.Errorf("resource identity requires revalidation")
		}
		p.Operations = append(p.Operations, op)
	}
	p.Digest = p.Hash()
	return p, nil
}

func (s *Store) StartupCheck(unit string) error {
	if !system.Unit(unit) {
		return ErrIntegrity
	}
	r, e := s.Active()
	// Retrying a managed repair moves back to ROLLING_BACK before the
	// restored file has passed validation. Keep guarding it throughout.
	guarded := r.State == RecoveryRequired || r.RequestID != "" && r.State == RollingBack
	if e != nil || r.ID == "" || r.Boot == boot() && !guarded {
		return e
	}
	entries, e := s.Entries(r.ID)
	if errors.Is(e, os.ErrNotExist) && r.Generation == 0 {
		return nil
	}
	if e != nil {
		return e
	}
	pending := map[string]bool{}
	for _, en := range entries {
		if en.Operation.Scope.Service != unit || en.Persistent {
			continue
		}
		if en.Stage == "prepared" {
			pending[en.Operation.Key] = true
		}
		if en.Stage == "reverted" {
			delete(pending, en.Operation.Key)
		}
	}
	if len(pending) > 0 {
		return ErrPartial
	}
	return nil
}

func (s *Store) captureImage(id ID, en Entry) error {
	for _, target := range []ID{id, "baseline"} {
		x, e := s.LoadSnapshot(target)
		if e != nil {
			return e
		}
		if x.Images == nil {
			x.Images = map[string]FileImage{}
		}
		key := en.Operation.Identity()
		if _, ok := x.Images[key]; ok {
			continue
		}
		x.Images[key] = *en.Image
		if e = s.SaveSnapshot(x); e != nil {
			return e
		}
	}
	return nil
}

func (s *Store) historical(en *Entry) error {
	op := en.Operation
	if op.Restore == "" {
		return nil
	}
	x, e := s.LoadSnapshot(ID(op.Restore))
	if e != nil {
		return e
	}
	img, ok := x.Images[op.Identity()]
	if !ok {
		return ErrIntegrity
	}
	if img.Path != "" && img.Path != en.Image.Path {
		return ErrDrift
	}
	if op.Kind == "ocserv" {
		return nil
	}
	if op.Kind == "sysctl" {
		// Restore this key without replacing unrelated entries in the managed file.
		if v, e := ocserv.Value(img.Data, "", op.Key); e == nil {
			en.Next, e = ocserv.Edit(en.Next, "", op.Key, v)
			return e
		}
		var lines []string
		for _, line := range strings.Split(string(en.Next), "\n") {
			k, _, _ := strings.Cut(line, "=")
			if strings.TrimSpace(k) != op.Key {
				lines = append(lines, line)
			}
		}
		en.Next = []byte(strings.Join(lines, "\n"))
		en.Remove = !img.Exists && strings.TrimSpace(string(en.Next)) == "# managed by ocserv-tuner"
		return nil
	}
	en.Next = img.Data
	en.Remove = !img.Exists
	return nil
}
