package transaction

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func (a Adapter) queue(ctx context.Context, op tuning.Operation, persistent bool) (Entry, error) {
	en := Entry{Operation: op, Persistent: persistent}
	q, e := network.ReadQueueAt(ctx, a.Run, op.Scope.Device, a.Root)
	if e != nil {
		return en, e
	}
	if q.Index != op.Scope.Index {
		return en, ErrDrift
	}
	if q.Tunnel {
		if persistent || op.Scope.Identity == "" || op.Scope.Identity != q.Identity || !strings.HasPrefix(q.Identity, op.Scope.Host+"/"+op.Scope.Namespace+"/") {
			return en, ErrDrift
		}
	} else if op.Scope.Identity != "" || strings.HasPrefix(op.Target, "fq maxrate ") {
		return en, ErrAuthorization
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
	if q.Value() != op.Before && (q.Tunnel || q.Kind != op.Before) {
		return en, ErrDrift
	}
	en.Queue = &q
	next := q
	next.Kind, _, _ = strings.Cut(op.Target, " ")
	next.Options = map[string]uint64{}
	if q.Tunnel {
		// Journal the exact root before tc runs, so Undo can also recover
		// a completed write whose applied record was never flushed.
		if q.Kind == "fq" {
			next.Options = maps.Clone(q.Options)
			delete(next.Options, "maxrate")
		} else {
			next.Options = map[string]uint64{"limit": 10000, "flow_limit": 100, "quantum": 2 * q.MTU, "initial_quantum": 10 * q.MTU}
		}
		if q.Handle == "0:" {
			next.Handle = "7f01:"
		}
		if rate, ok := strings.CutPrefix(op.Target, "fq maxrate "); ok {
			n, err := strconv.ParseUint(rate, 10, 64)
			if err != nil {
				return en, err
			}
			next.Options["maxrate"] = n
		}
	}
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
	if phase == Undo && a.Boot && !en.Persistent && en.Queue.Tunnel {
		// A TUN root cannot survive a reboot. The same name may now belong
		// to a different session, which recovery must leave untouched.
		current, err := system.Read(filepath.Join(a.Root, "proc/sys/kernel/random/boot_id"))
		if err != nil {
			return err
		}
		old := en.Operation.Scope.Host
		if current != "" && old != "" && current != old && strings.HasPrefix(en.Queue.Identity, old+"/") {
			return nil
		}
	}
	q, e := network.ReadQueueAt(ctx, a.Run, en.Queue.Device, a.Root)
	if e != nil {
		return e
	}
	// Explicit fq restores both quanta from the journal. Unlike an implicit
	// root, its options do not depend on the newly negotiated TUN MTU.
	if phase == Undo && en.Queue.Tunnel && en.Queue.Kind == "fq" && en.Desired.Kind == "fq" &&
		en.Queue.Handle != "" && en.Queue.Handle != "0:" && en.Queue.Handle == en.Desired.Handle {
		original, desired := *en.Queue, *en.Desired
		original.MTU, desired.MTU = q.MTU, q.MTU
		en.Queue, en.Desired = &original, &desired
	}
	if !q.SameDevice(*en.Queue) {
		return ErrDrift
	}
	switch phase {
	case Trial:
		if !q.Equal(*en.Queue) {
			return ErrDrift
		}
		writeCtx := ctx
		var check func() error
		if intent := en.fqTrial; intent != nil {
			if !q.Tunnel {
				return ErrDrift
			}
			// The netlink send must also respect expiry during the final
			// identity read and socket setup. Readback and Undo use their own contexts.
			var cancel context.CancelFunc
			writeCtx, cancel = context.WithDeadline(ctx, intent.Baseline.Expires())
			defer cancel()
			check = func() error {
				b := intent.Baseline
				if !network.RouteMatches(writeCtx, a.Run, q.Device, b.Source, b.Peer) || !intent.MatchesFQTrial(en.Operation) {
					return ErrDrift
				}
				return nil
			}
		}
		if e = a.sendQueue.SetQueueCheckedAt(writeCtx, a.Run, *en.Desired, &q, a.Root, check); e != nil {
			return e
		}
		actual, e := network.ReadQueueAt(ctx, a.Run, q.Device, a.Root)
		if e != nil {
			return e
		}
		if !actual.SameDevice(q) || actual.Kind != en.Desired.Kind || q.Tunnel && !actual.Equal(*en.Desired) {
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
		if e = a.sendQueue.SetQueueIfAt(ctx, a.Run, *en.Queue, &q, a.Root); e != nil {
			return e
		}
		actual, e := network.ReadQueueAt(ctx, a.Run, q.Device, a.Root)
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
	if json.Unmarshal(img.Data, &q) != nil || q.Tunnel {
		return ErrIntegrity
	}
	return network.SetQueue(ctx, system.Exec, q)
}
