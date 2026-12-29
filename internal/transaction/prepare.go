package transaction

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

// Prepare exclusively installs the unlimited profile on an unused TUN.
func (w *AutoWriter) Prepare(ctx context.Context, target AutoTarget, device string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lock == nil || w.failed {
		return ErrBusy
	}
	w.preparedOnly = true
	if !target.Unlimited || target.Rate != 0 || target.Index <= 0 || target.Identity == "" {
		return ErrAuthorization
	}
	entries, err := w.liveEntries(ctx)
	if err != nil {
		return err
	}
	for name, en := range entries {
		if name == device || en.Queue.Index == target.Index {
			if en.AutoStage != "prepared" || name != device || en.Queue.Index != target.Index || en.Queue.Identity != target.Identity {
				return ErrDrift
			}
			return w.a.Execute(ctx, en, Verify)
		}
	}
	q, err := network.ReadImplicitTunnelForPrepareAt(ctx, w.a.Run, device, w.a.Root)
	if err != nil {
		return err
	}
	if !q.Tunnel || q.Index != target.Index || q.Identity != target.Identity || q.Handle != "0:" || (q.Kind != "fq_codel" && q.Kind != "fq") {
		return ErrDrift
	}
	d := q
	d.Kind, d.Handle, d.Options = "cake", "7f01:", map[string]uint64{"bandwidth": 0}
	host, rest, _ := strings.Cut(q.Identity, "/")
	ns, _, _ := strings.Cut(rest, "/")
	en := Entry{AutoStage: "preparing", Queue: &q, Desired: &d, Operation: tuning.Operation{
		Kind: "qdisc", Key: "qdisc", Before: q.Value(), Target: d.Value(),
		Scope: tuning.ScopeKey{Host: host, Namespace: ns, Device: device, Index: q.Index, Identity: q.Identity},
	}}
	path := w.path(q.Index)
	if err := save(path, en); err != nil {
		return err
	}
	if err := w.a.sendQueue.PrepareCAKEAt(ctx, w.a.Run, d, w.a.Root); err != nil {
		return errors.Join(err, w.forget(path))
	}
	en.AutoStage = "prepared"
	if err := w.a.Execute(ctx, en, Verify); err != nil {
		if w.a.tunnelGone(ctx, en) {
			return errors.Join(err, w.forget(path))
		}
		// PrepareCAKEAt already installed unlimited cake/7f01:; save the prepared
		// WAL entry so recovery/subsequent ticks continue tracking ownership.
		return errors.Join(err, save(path, en))
	}
	return save(path, en)
}

// Prepared returns authorized lifetimes, not live rates. Sync revalidates
// the complete profile before changing any rate.
func (w *AutoWriter) Prepared() (map[string]AutoTarget, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lock == nil || w.failed {
		return nil, ErrBusy
	}
	w.preparedOnly = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entries, err := w.liveEntries(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]AutoTarget)
	for name, en := range entries {
		if en.AutoStage == "prepared" {
			out[name] = AutoTarget{Index: en.Queue.Index, Identity: en.Queue.Identity, Unlimited: true}
		}
	}
	return out, nil
}

func (w *AutoWriter) liveEntries(ctx context.Context) (map[string]Entry, error) {
	entries, err := w.entries()
	for name, en := range entries {
		if en.AutoStage == "" {
			continue
		}
		w.preparedOnly = true
		// An interrupted exclusive add may have lost a race with an admin.
		// An intent alone never authorizes touching even an identical root.
		if en.AutoStage == "prepared" {
			id, e := network.TunnelIdentityAt(w.a.Root, name, en.Queue.Index)
			if e == nil && id == en.Queue.Identity {
				continue
			}
			boot, readErr := system.Read(filepath.Join(w.a.Root, "proc/sys/kernel/random/boot_id"))
			rebooted := readErr == nil && boot != "" && boot != en.Operation.Scope.Host
			reused := e == nil && strings.HasPrefix(id, en.Operation.Scope.Host+"/"+en.Operation.Scope.Namespace+"/")
			// A missing name alone may mean a rename, not a disconnect.
			if !rebooted && !reused && !w.a.tunnelGone(ctx, en) {
				err = errors.Join(err, ErrDrift, e, readErr)
				delete(entries, name)
				continue
			}
		}
		delete(entries, name)
		err = errors.Join(err, w.forget(w.path(en.Queue.Index)))
	}
	return entries, err
}

// Resolve either side of a journaled rate change, then use the ordinary
// rate-only WAL path. Never delete a prepared root.
func (w *AutoWriter) release(ctx context.Context, en Entry) error {
	q, err := network.ReadQueueAt(ctx, w.a.Run, en.Queue.Device, w.a.Root)
	if err != nil {
		return err
	}
	want := *en.Desired
	want.MTU = q.MTU
	pending := en.PreviousRate != 0 || en.PreviousUnlimited
	if !q.Equal(want) && pending {
		want.Options = map[string]uint64{"bandwidth": en.PreviousRate}
	}
	if !q.Equal(want) {
		return ErrDrift
	}
	en.Desired.Options, en.Operation.Target = q.Options, q.Value()
	en.PreviousRate, en.PreviousUnlimited = 0, false
	if q.Options["bandwidth"] != 0 {
		return w.set(ctx, en, 0)
	}
	if pending {
		return save(w.path(q.Index), en)
	}
	return nil
}
