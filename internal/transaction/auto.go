package transaction

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

// AutoTarget describes one independently authorized TUN lifetime and its bit/s cap.
type AutoTarget struct {
	Index     int
	Identity  string
	Rate      uint64
	Unlimited bool // Requires zero Rate; Sync also requires an owned CAKE root.
}

// AutoLive carries the kernel-reported RTNL queue state from the current
// sampling tick so AutoWriter can skip redundant tc/ip verification forks when
// a prepared rate is unchanged and matches the already-verified profile.
type AutoLive struct {
	Index  int
	Kind   string
	Handle string
	Rate   uint64 // CAKE bandwidth in bit/s (0 = unlimited)
	Valid  bool
}

const verifyRefreshInterval = 60 * time.Second

type verifiedState struct {
	key string
	at  time.Time
}

// AutoWriter owns the automatic queue journal until Close, even while idle.
type AutoWriter struct {
	mu           sync.Mutex
	lock         *os.File
	dir          string
	a            Adapter
	failed       bool
	preparedOnly bool
	verified     map[string]verifiedState
	now          func() time.Time
}

func verifiedKey(identity string, rate uint64) string {
	return fmt.Sprintf("%s|%d", identity, rate)
}

func (w *AutoWriter) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *AutoWriter) markVerified(name, identity string, rate uint64) {
	if w.verified == nil {
		w.verified = make(map[string]verifiedState)
	}
	w.verified[name] = verifiedState{key: verifiedKey(identity, rate), at: w.clock()}
}

func (s *Store) autoLock() string { return filepath.Join(s.Root, "auto.lock") }
func (s *Store) autoDir() string  { return filepath.Join(s.Root, "auto-queues") }

// Called under tuner.lock. A dead process drops the flock, not its undo records.
func (s *Store) autoIdle() error {
	return withLock(s.autoLock(), true, func() error {
		entries, err := (&AutoWriter{dir: s.autoDir()}).entries()
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return errors.Join(ErrBusy, err)
		}
		for _, en := range entries {
			if en.AutoStage != "prepared" || en.Desired.Options["bandwidth"] != 0 || en.PreviousRate != 0 {
				return fmt.Errorf("%w: autotune recovery required", ErrBusy)
			}
		}
		return err
	})
}

// BeginAuto excludes manual writers and restores interrupted caps before use.
// Service writers must never install a first cap via the legacy Sync path.
func (s *Store) BeginAuto(ctx context.Context) (*AutoWriter, error) {
	if s.Root != DefaultRoot {
		return nil, ErrAuthorization
	}
	w, err := s.beginAuto(ctx, Adapter{Root: "/", Run: system.Exec, Boot: true})
	if err == nil {
		w.preparedOnly = true
	}
	return w, err
}

func (s *Store) beginAuto(ctx context.Context, a Adapter) (*AutoWriter, error) {
	w := &AutoWriter{dir: s.autoDir(), a: a}
	// Only the handoff is under tuner.lock. Neither recovery nor the daemon
	// loop can leave a manual command waiting on a network operation.
	err := s.withIdleStore(func() error {
		var err error
		w.lock, err = acquireLock(s.autoLock(), true)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err = mkdir(w.dir); err == nil {
		err = w.restore(ctx)
	}
	if err != nil {
		return nil, errors.Join(err, w.lock.Close())
	}
	return w, nil
}

// RecoverAuto runs after the old writer has stopped, before boot-time
// queue reapplication or from ExecStopPost. Leave manual-only hosts alone.
func (s *Store) RecoverAuto(ctx context.Context) error {
	if _, err := os.Stat(s.autoDir()); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	w, err := s.BeginAuto(ctx)
	if err != nil {
		return err
	}
	return w.Close(ctx)
}

func (w *AutoWriter) path(index int) string {
	return filepath.Join(w.dir, fmt.Sprintf("%d.json", index))
}

// Each interface has an independent write-ahead record. A damaged record
// must not prevent stop-time recovery of the other devices.
func (w *AutoWriter) entries() (map[string]Entry, error) {
	files, err := os.ReadDir(w.dir)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]Entry)
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".tuner-") {
			continue
		}
		path := filepath.Join(w.dir, f.Name())
		var en Entry
		if e := load(path, &en); e != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", path, e))
			continue
		}
		q, d, scope := en.Queue, en.Desired, en.Operation.Scope
		validInitial := q != nil && q.Tunnel && q.Handle == "0:" && (q.Kind == "fq_codel" || en.AutoStage != "" && q.Kind == "fq")
		if !validInitial || d == nil || en.Persistent || en.Operation.Kind != "qdisc" ||
			!q.SameDevice(*d) ||
			d.Kind != "cake" || d.Handle != "7f01:" || en.PreviousRate%8 != 0 ||
			en.Operation.Target != d.Value() || en.PreviousUnlimited && (en.PreviousRate != 0 || d.Options["bandwidth"] == 0) ||
			scope.Device != q.Device || scope.Index != q.Index || scope.Identity != q.Identity ||
			!strings.HasPrefix(q.Identity, scope.Host+"/"+scope.Namespace+"/") ||
			path != w.path(q.Index) || entries[q.Device].Queue != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", path, ErrIntegrity))
			continue
		}
		if _, e := network.Rebuild(*d); e != nil {
			err = errors.Join(err, e)
			continue
		}
		if en.AutoStage != "" {
			var rebuildErr error
			if q.Kind == "fq_codel" {
				_, rebuildErr = network.Rebuild(*q)
			}
			if rebuildErr != nil || en.UndoMTU != 0 || en.Operation.Before != q.Kind ||
				en.AutoStage != "prepared" && (en.AutoStage != "preparing" || d.Options["bandwidth"] != 0 || en.PreviousRate != 0) {
				err = errors.Join(err, fmt.Errorf("%s: %w", path, ErrIntegrity))
				continue
			}
		}
		entries[q.Device] = en
	}
	return entries, err
}

func (w *AutoWriter) targetDisconnected(ctx context.Context, name string, t AutoTarget) bool {
	if _, err := network.TunnelIdentityAt(w.a.Root, name, t.Index); err == nil || !os.IsNotExist(err) {
		return false
	}
	host, rest, _ := strings.Cut(t.Identity, "/")
	ns, _, _ := strings.Cut(rest, "/")
	en := Entry{
		Queue:     &network.QueueImage{Device: name, Index: t.Index, Identity: t.Identity, Tunnel: true},
		Operation: tuning.Operation{Scope: tuning.ScopeKey{Host: host, Namespace: ns, Device: name, Index: t.Index, Identity: t.Identity}},
	}
	return w.a.tunnelGone(ctx, en)
}

func (w *AutoWriter) undo(ctx context.Context, en Entry) error {
	delete(w.verified, en.Queue.Device)
	if en.AutoStage == "prepared" {
		return w.release(ctx, en)
	}
	path := w.path(en.Queue.Index)
	en.recordUndoMTU = func(mtu uint64) error {
		en.UndoMTU = mtu
		return save(path, en)
	}
	if err := w.a.Execute(ctx, en, Undo); err != nil {
		return err
	}
	return w.forget(path)
}

func (w *AutoWriter) forget(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncDir(w.dir)
}

func (w *AutoWriter) restore(ctx context.Context) error {
	clear(w.verified)
	entries, err := w.liveEntries(ctx)
	for name, en := range entries {
		if e := w.undo(ctx, en); e != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", name, e))
		}
	}
	if err != nil {
		return errors.Join(ErrPartial, err)
	}
	return ctx.Err()
}

// Close restores owned queues and releases the writer even on partial failure.
func (w *AutoWriter) Close(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lock == nil {
		return nil
	}
	err := errors.Join(w.restore(ctx), w.lock.Close())
	w.lock = nil
	w.verified = nil
	return err
}

// Sync applies a complete desired set keyed by TUN name. Omission removes a
// cap. On any failure stop allocating, attempt rollback, and require Close.
func (w *AutoWriter) Sync(ctx context.Context, targets map[string]AutoTarget) error {
	return w.SyncWithLive(ctx, targets, nil)
}

// SyncWithLive is like Sync, additionally accepting a current-tick RTNL live
// snapshot to avoid per-tick tc/ip Verify subprocesses on unchanged rates.
// Any rate change, first verification, or RTNL mismatch runs full Verify.
func (w *AutoWriter) SyncWithLive(ctx context.Context, targets map[string]AutoTarget, live map[string]AutoLive) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lock == nil || w.failed {
		return ErrBusy
	}
	if err := w.sync(ctx, targets, live); err != nil {
		w.failed = true
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return errors.Join(err, w.restore(cleanup))
	}
	return nil
}

func (w *AutoWriter) sync(ctx context.Context, targets map[string]AutoTarget, live map[string]AutoLive) error {
	entries, err := w.liveEntries(ctx)
	if err != nil {
		return err
	}
	indices := make(map[int]string)
	for name, en := range entries {
		indices[en.Queue.Index] = name
	}
	var tighten, relax []string
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		t := targets[name]
		if name == "" || t.Index <= 0 || (t.Rate == 0) != t.Unlimited || t.Rate%8 != 0 || t.Identity == "" {
			return ErrAuthorization
		}
		if other := indices[t.Index]; other != "" && other != name {
			return ErrDrift
		}
		en, exists := entries[name]
		if !exists {
			if w.preparedOnly {
				if w.targetDisconnected(ctx, name, t) {
					continue
				}
				return ErrAuthorization
			}
			if t.Unlimited {
				return ErrAuthorization
			}
			indices[t.Index] = name
			host, rest, _ := strings.Cut(t.Identity, "/")
			ns, _, _ := strings.Cut(rest, "/")
			op := tuning.Operation{Kind: "qdisc", Key: "qdisc", Before: "fq_codel", Target: fmt.Sprintf("cake %d", t.Rate),
				Scope: tuning.ScopeKey{Host: host, Namespace: ns, Device: name, Index: t.Index, Identity: t.Identity}}
			en, err = w.a.queue(ctx, op, false)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			entries[name] = en
			tighten = append(tighten, name)
			continue
		}
		indices[t.Index] = name
		if w.preparedOnly && en.AutoStage != "prepared" {
			return ErrAuthorization
		}
		if en.Queue.Index != t.Index || en.Queue.Identity != t.Identity || en.PreviousRate != 0 || en.PreviousUnlimited || en.UndoMTU != 0 {
			return fmt.Errorf("%s: %w", name, ErrDrift)
		}
		old := en.Desired.Options["bandwidth"]
		if en.AutoStage == "prepared" && t.Unlimited && old == 0 {
			continue
		}
		fastVerified := false
		if en.AutoStage == "prepared" && !t.Unlimited && t.Rate == old && live != nil {
			if lv, ok := live[name]; ok && lv.Valid && lv.Index == en.Queue.Index &&
				lv.Kind == "cake" && lv.Handle == "7f01:" && lv.Rate == old {
				if v, ok := w.verified[name]; ok && v.key == verifiedKey(en.Queue.Identity, old) {
					if age := w.clock().Sub(v.at); age >= 0 && age < verifyRefreshInterval {
						fastVerified = true
					}
				}
			}
		}
		if !fastVerified {
			if err := w.a.Execute(ctx, en, Verify); err != nil {
				delete(w.verified, name)
				if en.AutoStage == "prepared" && w.targetDisconnected(ctx, name, t) {
					delete(entries, name)
					if ferr := w.forget(w.path(en.Queue.Index)); ferr != nil && !os.IsNotExist(ferr) {
						return fmt.Errorf("%s: %w", name, ferr)
					}
					continue
				}
				return fmt.Errorf("%s: %w", name, err)
			}
			w.markVerified(name, en.Queue.Identity, old)
		}
		if !t.Unlimited && (old == 0 || t.Rate < old) {
			tighten = append(tighten, name)
		} else if t.Rate != old {
			relax = append(relax, name)
		}
	}
	for _, name := range append(tighten, relax...) {
		en := entries[name]
		if err := w.set(ctx, en, targets[name].Rate); err != nil {
			delete(w.verified, name)
			if en.AutoStage == "prepared" && w.targetDisconnected(ctx, name, targets[name]) {
				delete(entries, name)
				if ferr := w.forget(w.path(en.Queue.Index)); ferr != nil && !os.IsNotExist(ferr) {
					return fmt.Errorf("%s: %w", name, ferr)
				}
				continue
			}
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for name, en := range entries {
		if _, keep := targets[name]; !keep {
			if en.AutoStage == "prepared" && en.Desired.Options["bandwidth"] == 0 && en.PreviousRate == 0 {
				continue
			}
			if err := w.undo(ctx, en); err != nil {
				if en.AutoStage == "prepared" && w.targetDisconnected(ctx, name, AutoTarget{Index: en.Queue.Index, Identity: en.Queue.Identity}) {
					if ferr := w.forget(w.path(en.Queue.Index)); ferr != nil && !os.IsNotExist(ferr) {
						return fmt.Errorf("%s: %w", name, ferr)
					}
					continue
				}
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	return ctx.Err()
}

func (w *AutoWriter) set(ctx context.Context, en Entry, rate uint64) error {
	delete(w.verified, en.Queue.Device)
	before := en.Queue
	if old := en.Desired.Options["bandwidth"]; old != rate {
		before = en.Desired
		next := *before
		next.Options = map[string]uint64{"bandwidth": rate}
		en.Desired, en.PreviousRate, en.PreviousUnlimited = &next, old, old == 0
		en.Operation.Target = next.Value()
	}
	path := w.path(en.Queue.Index)
	if err := save(path, en); err != nil {
		return err
	}
	change := en
	change.Queue = before // Trial checks the live root, Undo retains the implicit root.
	if err := w.a.Execute(ctx, change, Trial); err != nil {
		return err
	}
	// Trial includes exact readback. Only then retire the prior rate.
	if en.PreviousRate != 0 || en.PreviousUnlimited {
		en.PreviousRate, en.PreviousUnlimited = 0, false
		if err := save(path, en); err != nil {
			return err
		}
	}
	w.markVerified(en.Queue.Device, en.Queue.Identity, rate)
	return nil
}
