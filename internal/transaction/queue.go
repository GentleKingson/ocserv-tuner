package transaction

import (
	"context"
	"encoding/json"
	"maps"
	"os"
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
		if q.Kind == "cake" || next.Kind == "cake" && q.Handle != "0:" {
			return en, ErrAuthorization
		}
		if q.Kind == "fq" {
			next.Options = maps.Clone(q.Options)
			delete(next.Options, "maxrate")
		} else if next.Kind == "fq" {
			next.Options = map[string]uint64{"limit": 10000, "flow_limit": max(100, op.FlowLimit), "quantum": 2 * q.MTU, "initial_quantum": 10 * q.MTU}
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
		if n == 0 {
			return en, ErrAuthorization
		}
		next.Options["bandwidth"] = n
	}
	if _, e = network.Rebuild(next); e != nil {
		return en, e
	}
	en.Desired = &next
	return en, nil
}

// A failed lookup by name cannot distinguish disconnection from a rename.
func (a Adapter) tunnelGone(ctx context.Context, en Entry) bool {
	scope := en.Operation.Scope
	bootID, err := system.Read(filepath.Join(a.Root, "proc/sys/kernel/random/boot_id"))
	if err != nil || bootID == "" || bootID != scope.Host {
		return false
	}
	ns, err := os.Readlink(filepath.Join(a.Root, "proc/self/ns/net"))
	if err != nil || ns != scope.Namespace || scope.Index <= 0 || scope.Index != en.Queue.Index ||
		scope.Identity != en.Queue.Identity || !strings.HasPrefix(scope.Identity, bootID+"/"+ns+"/") {
		return false
	}
	raw, err := a.Run(ctx, "ip", "-j", "link", "show")
	var links []struct {
		Ifindex int
		Ifname  string
	}
	if err != nil || json.Unmarshal(raw, &links) != nil {
		return false
	}
	loopback := false
	for _, link := range links {
		if link.Ifindex <= 0 || link.Ifname == "" || link.Ifindex == scope.Index {
			return false
		}
		if link.Ifname == "lo" {
			loopback = true
		}
	}
	return loopback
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
	implicit := en.Queue.Kind == "fq_codel" && en.Queue.Handle == "0:" && en.Desired.Handle == "7f01:"
	var originalQuantum, undoMTU uint64
	if phase == Undo && en.Queue.Tunnel && implicit {
		originalQuantum, undoMTU = en.Queue.Options["quantum"], en.UndoMTU
	}
	q, e := network.ReadQueueForUndoAt(ctx, a.Run, en.Queue.Device, a.Root, originalQuantum, undoMTU)
	if e != nil {
		return e
	}
	// A connection-prepared CAKE root outlives MTU negotiation. Compare at
	// today's MTU without changing the journal's original implicit image.
	if en.AutoStage == "prepared" && (phase == Verify || phase == Trial) {
		before, desired := *en.Queue, *en.Desired
		before.MTU, desired.MTU = q.MTU, q.MTU
		en.Queue, en.Desired = &before, &desired
	}
	// Ordinary trials may only follow a renegotiated MTU during Undo.
	explicit := en.Queue.Kind == "fq" && en.Queue.Handle != "" && en.Queue.Handle != "0:" && en.Queue.Handle == en.Desired.Handle
	if phase == Undo && en.Queue.Tunnel && (en.Desired.Kind == "fq" && (explicit || implicit) || en.Desired.Kind == "cake" && implicit) {
		original, desired := *en.Queue, *en.Desired
		original.MTU, desired.MTU = q.MTU, q.MTU
		if desired.Kind == "cake" && (en.PreviousRate != 0 || en.PreviousUnlimited) && q.Options["bandwidth"] == en.PreviousRate {
			desired.Options = map[string]uint64{"bandwidth": en.PreviousRate}
		}
		if implicit {
			if _, err := network.Rebuild(*en.Queue); err != nil {
				return err
			}
			// A failed Trial may have left the original root untouched.
			if q.Equal(original) {
				return nil
			}
			// Deleting the trial root recreates the implicit root at today's MTU.
			// This also matches a completed delete whose ACK was lost.
			original.Options = maps.Clone(original.Options)
			if undoMTU != 0 {
				original.Options["quantum"] = undoMTU
				if q.Equal(original) {
					return nil
				}
			}
			original.Options["quantum"] = q.MTU
		}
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
			if !q.Tunnel || q.MTU != intent.Baseline.MTU {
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
		if implicit && en.recordUndoMTU != nil {
			if e = en.recordUndoMTU(q.MTU); e != nil {
				return e
			}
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

// AdjustCAKE changes only the rate of this transaction's verified trial root.
// The journal always retains the original implicit root for crash recovery.
func (s *Store) AdjustCAKE(ctx context.Context, id ID, rate uint64) error {
	return s.exclusive(id, func() error {
		if err := s.live(id, AwaitingConfirm); err != nil {
			return err
		}
		p, err := s.Plan(id)
		if err != nil {
			return err
		}
		if p.Intent.AdaptiveFloor == 0 || rate < p.Intent.AdaptiveFloor || rate%8 != 0 || len(p.Operations) != 1 || rate > p.Intent.CAKECeiling() {
			return ErrAuthorization
		}
		entries, err := s.Entries(id)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return ErrIntegrity
		}
		en := entries[len(entries)-1]
		if en.Stage != "verified" || en.Queue == nil || !en.Queue.Tunnel || en.Queue.Handle != "0:" || en.Desired == nil || en.Desired.Kind != "cake" || en.Operation.Identity() != p.Operations[0].Identity() {
			return ErrIntegrity
		}
		if err := s.Runtime.Execute(ctx, en, Verify); err != nil {
			return err
		}
		before := en.Desired
		next := *before
		next.Options = map[string]uint64{"bandwidth": rate}
		en.Stage, en.Desired, en.PreviousRate = "adjusting", &next, before.Options["bandwidth"]
		if err := s.Record(id, en); err != nil {
			return err
		}
		change := en
		change.Queue = before
		if err := s.live(id, AwaitingConfirm); err != nil {
			return err
		}
		if err := s.Runtime.Execute(ctx, change, Trial); err != nil {
			return err
		}
		en.Stage, en.PreviousRate = "verified", 0
		return s.Record(id, en)
	})
}

func (s *Store) ReapplyQueue(ctx context.Context) error {
	return s.Maintenance(func() error {
		img, e := Capture(filepath.Join(s.Root, "queue.json"))
		if e != nil || !img.Exists {
			return e
		}
		var q network.QueueImage
		if json.Unmarshal(img.Data, &q) != nil || q.Tunnel {
			return ErrIntegrity
		}
		return network.SetQueue(ctx, system.Exec, q)
	})
}
