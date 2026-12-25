package transaction

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func (a Adapter) queue(ctx context.Context, op tuning.Operation, persistent bool) (Entry, error) {
	en := Entry{Operation: op, Persistent: persistent}
	q, e := network.ReadQueue(ctx, a.Run, op.Scope.Device)
	if e != nil {
		return en, e
	}
	if q.Index != op.Scope.Index {
		return en, ErrDrift
	}
	if persistent {
		if _, e = a.Run(ctx, "systemctl", "is-enabled", "--quiet", "ocserv-tuner-qdisc.service"); e != nil {
			return en, e
		}
		en.Path = filepath.Join(a.Root, "var/lib/ocserv-tuner/queue.json")
		img, e := Capture(en.Path)
		if e != nil {
			return en, e
		}
		if img.Exists {
			var prior network.QueueImage
			if json.Unmarshal(img.Data, &prior) != nil || !prior.SameDevice(q) {
				return en, ErrDrift
			}
		}
		en.Image = &img
		en.Next, e = json.Marshal(q)
		return en, e
	}
	if q.Kind != op.Before {
		return en, ErrDrift
	}
	en.Queue = &q
	next := q
	next.Kind, _, _ = strings.Cut(op.Target, " ")
	next.Options = map[string]uint64{}
	if next.Kind == "cake" {
		n, e := strconv.ParseUint(strings.TrimPrefix(op.Target, "cake "), 10, 64)
		if e != nil {
			return en, e
		}
		next.Options["bandwidth"] = n
	}
	if _, e = network.Rebuild(next); e != nil {
		return en, e
	}
	en.Desired = &next
	return en, nil
}

func (a Adapter) executeQueue(ctx context.Context, en Entry, phase Phase) error {
	if en.Queue == nil || en.Desired == nil {
		return ErrIntegrity
	}
	q, e := network.ReadQueue(ctx, a.Run, en.Queue.Device)
	if e != nil {
		return e
	}
	if !q.SameDevice(*en.Queue) {
		return ErrDrift
	}
	switch phase {
	case Trial:
		if !q.Equal(*en.Queue) {
			return ErrDrift
		}
		if e = network.SetQueue(ctx, a.Run, *en.Desired); e != nil {
			return e
		}
		actual, e := network.ReadQueue(ctx, a.Run, q.Device)
		if e != nil {
			return e
		}
		if !actual.SameDevice(q) || actual.Kind != en.Desired.Kind {
			return ErrDrift
		}
		for k, v := range en.Desired.Options {
			if actual.Options[k] != v {
				return ErrDrift
			}
		}
		// Carry the kernel's full option set into the applied and verified records.
		*en.Desired = actual
	case Verify:
		if !q.Equal(*en.Desired) {
			return ErrDrift
		}
	case Undo:
		if q.Equal(*en.Queue) {
			return nil
		}
		if !q.Equal(*en.Desired) {
			return ErrDrift
		}
		if e = network.SetQueue(ctx, a.Run, *en.Queue); e != nil {
			return e
		}
		actual, e := network.ReadQueue(ctx, a.Run, q.Device)
		if e != nil {
			return e
		}
		if !actual.Equal(*en.Queue) {
			return ErrDrift
		}
	default:
		return ErrIntegrity
	}
	return nil
}

func (s *Store) ReapplyQueue(ctx context.Context) error {
	r, e := s.Active()
	if e != nil {
		return e
	}
	if r.ID != "" {
		return ErrBusy
	}
	img, e := Capture(filepath.Join(s.Root, "queue.json"))
	if e != nil || !img.Exists {
		return e
	}
	var q network.QueueImage
	if json.Unmarshal(img.Data, &q) != nil {
		return ErrIntegrity
	}
	return network.SetQueue(ctx, system.Exec, q)
}
