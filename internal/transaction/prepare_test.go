package transaction

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func prepareSetup(t *testing.T) (*autoFixture, AutoTarget) {
	t.Helper()
	f := autoSetup(t)
	delete(f.targets, "tun1")
	free := f.targets["tun0"]
	free.Rate, free.Unlimited = 0, true
	for _, key := range []string{"rx_packets", "tx_packets", "rx_bytes", "tx_bytes"} {
		fixtureFile(t, filepath.Join(f.a.Root, "sys/class/net/tun0/statistics", key), "0")
	}
	run := f.a.Run
	f.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		if cmd == "tc" && args[1] == "-s" {
			return []byte(`[{"root":true,"kind":"fq_codel","handle":"0:","bytes":0,"packets":0,"backlog":0,"qlen":0}]`), nil
		}
		if cmd == "ip" && args[len(args)-1] == "show" {
			return []byte(`[{"ifindex":1,"ifname":"lo"}]`), nil
		}
		return run(ctx, cmd, args...)
	}
	send := f.a.sendQueue
	f.a.sendQueue = func(ctx context.Context, msg []byte) error {
		if len(f.writes) == 0 && (len(msg) != 104 || binary.NativeEndian.Uint16(msg[6:]) != 0x605 || binary.NativeEndian.Uint64(msg[56:]) != 0 ||
			binary.NativeEndian.Uint16(msg[98:]) != 10 || binary.NativeEndian.Uint32(msg[100:]) != 8<<20) {
			t.Fatal("not exclusive unlimited template", msg)
		}
		return send(ctx, msg)
	}
	f.w.a = f.a
	return f, free
}

func TestAutoPreparedExcludesLegacy(t *testing.T) {
	f := autoSetup(t)
	ctx := t.Context()
	if err := f.w.Sync(ctx, f.targets); err != nil {
		t.Fatal(err)
	}
	if got, err := f.w.Prepared(); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	if err := f.w.Close(ctx); err != nil || len(f.rates) != 0 {
		t.Fatal(err, f.rates)
	}
}

func TestAutoPreparedLifetime(t *testing.T) {
	f, free := prepareSetup(t)
	ctx := t.Context()
	for range 2 { // Repeated notification of the same lifetime must not allocate again.
		if err := f.w.Prepare(ctx, free, "tun0"); err != nil {
			t.Fatal(err)
		}
	}
	f.w.a.Run = func(context.Context, string, ...string) ([]byte, error) { t.Fatal("idle command"); return nil, nil }
	prepared, err := f.w.Prepared()
	if err != nil || len(prepared) != 1 || prepared["tun0"] != free {
		t.Fatal(prepared, err)
	}
	for _, set := range []map[string]AutoTarget{prepared, nil} {
		if err := f.w.Sync(ctx, set); err != nil {
			t.Fatal(err)
		}
	}
	f.w.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		b, e := f.a.Run(ctx, cmd, args...)
		return []byte(strings.Replace(string(b), `"mtu":1334`, `"mtu":1280`, 1)), e
	}
	for _, set := range []map[string]AutoTarget{f.targets, nil, f.targets} {
		if err := f.w.Sync(ctx, set); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.w.Close(ctx); err != nil || !slices.Equal(f.writes, []uint64{0, 800000, 0, 800000, 0}) || len(f.rates) != 1 {
		t.Fatal(err, f.writes, f.rates)
	}
	if err := f.Maintenance(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	w, err := f.beginAuto(ctx, f.a)
	if err != nil {
		t.Fatal(err)
	}
	f.w = w
	if got, err := w.Prepared(); err != nil || got["tun0"] != free {
		t.Fatal(err, got)
	}
	dev := filepath.Join(f.a.Root, "sys/class/net/tun0")
	if err := os.Rename(dev, dev+"-old"); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, filepath.Join(dev, "ifindex"), "3")
	if got, err := w.Prepared(); err != nil || len(got) != 0 || len(f.writes) != 5 {
		t.Fatal(err, got, f.writes)
	}
	if err := w.Sync(ctx, f.targets); !errors.Is(err, ErrAuthorization) {
		t.Fatal(err)
	}
}

func TestAutoPrepareRefusesTakeover(t *testing.T) {
	for _, fault := range []string{"identity", "traffic", "backlog", "existing", "lost ack"} {
		t.Run(fault, func(t *testing.T) {
			f, free := prepareSetup(t)
			switch fault {
			case "identity":
				free.Identity += "1"
			case "traffic":
				fixtureFile(t, filepath.Join(f.a.Root, "sys/class/net/tun0/statistics/rx_packets"), "1")
			case "backlog":
				f.w.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
					b, e := f.a.Run(ctx, cmd, args...)
					return []byte(strings.Replace(string(b), `"backlog":0`, `"backlog":1`, 1)), e
				}
			case "existing":
				f.rates[3] = 0
			case "lost ack":
				f.w.a.sendQueue = func(context.Context, []byte) error { f.rates[3] = 0; return context.DeadlineExceeded }
			}
			if err := f.w.Prepare(t.Context(), free, "tun0"); err == nil {
				t.Fatal("accepted")
			}
			if got, err := f.w.Prepared(); err != nil || len(got) != 0 || len(f.writes) != 0 {
				t.Fatal(err, got, f.writes)
			}
		})
	}
}

func TestAutoPreparedCrash(t *testing.T) {
	for _, applied := range []bool{true, false} {
		f, free := prepareSetup(t)
		ctx := t.Context()
		if err := f.w.Prepare(ctx, free, "tun0"); err != nil {
			t.Fatal(err)
		}
		f.w.a.sendQueue = func(ctx context.Context, msg []byte) error {
			if applied {
				f.a.sendQueue(ctx, msg)
			}
			return context.DeadlineExceeded
		}
		if err := f.w.sync(ctx, f.targets, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if err := f.w.lock.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Maintenance(func() error { return nil }); !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		w, err := f.beginAuto(ctx, f.a)
		if err != nil || f.rates[3] != 0 || len(f.rates) != 1 {
			t.Fatal(err, f.rates)
		}
		f.w = w
		if got, err := w.Prepared(); err != nil || got["tun0"] != free {
			t.Fatal(err, got)
		}
		if err := os.RemoveAll(filepath.Join(f.a.Root, "sys/class/net/tun0")); err != nil {
			t.Fatal(err)
		}
		if err := w.Sync(ctx, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(w.path(3)); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func TestAutoPreparedDisconnectDuringSync(t *testing.T) {
	f := autoSetup(t)
	ctx := t.Context()
	for _, name := range []string{"tun0", "tun1"} {
		for _, key := range []string{"rx_packets", "tx_packets", "rx_bytes", "tx_bytes"} {
			fixtureFile(t, filepath.Join(f.a.Root, "sys/class/net", name, "statistics", key), "0")
		}
	}
	run := f.a.Run
	tun0Gone := false
	f.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		if cmd == "tc" && args[1] == "-s" {
			return []byte(`[{"root":true,"kind":"fq_codel","handle":"0:","bytes":0,"packets":0,"backlog":0,"qlen":0}]`), nil
		}
		if cmd == "ip" && args[len(args)-1] == "show" {
			if tun0Gone {
				return []byte(`[{"ifindex":1,"ifname":"lo"},{"ifindex":4,"ifname":"tun1"}]`), nil
			}
			return []byte(`[{"ifindex":1,"ifname":"lo"},{"ifindex":3,"ifname":"tun0"},{"ifindex":4,"ifname":"tun1"}]`), nil
		}
		return run(ctx, cmd, args...)
	}
	f.w.a = f.a
	for _, name := range []string{"tun0", "tun1"} {
		free := f.targets[name]
		free.Rate, free.Unlimited = 0, true
		if err := f.w.Prepare(ctx, free, name); err != nil {
			t.Fatal(name, err)
		}
	}
	if err := f.w.Sync(ctx, f.targets); err != nil {
		t.Fatal(err)
	}
	// Disconnect tun0 between collect() and Sync() while targets still lists both.
	tun0Gone = true
	if err := os.RemoveAll(filepath.Join(f.a.Root, "sys/class/net/tun0")); err != nil {
		t.Fatal(err)
	}
	updated := map[string]AutoTarget{
		"tun0": f.targets["tun0"],
		"tun1": {Index: f.targets["tun1"].Index, Identity: f.targets["tun1"].Identity, Rate: 1200000},
	}
	if err := f.w.Sync(ctx, updated); err != nil {
		t.Fatalf("disconnect of tun0 aborted Sync: %v", err)
	}
	if f.rates[4] != 1200000 {
		t.Fatalf("tun1 rate lost on tun0 disconnect: %v", f.rates)
	}
	if _, err := os.Stat(f.w.path(3)); !os.IsNotExist(err) {
		t.Fatalf("stale journal remained for disconnected tun0: %v", err)
	}
}

func TestAutoPreparedDefaultFQ(t *testing.T) {
	f := autoSetup(t)
	ctx := t.Context()
	delete(f.targets, "tun1")
	fixtureFile(t, filepath.Join(f.a.Root, "proc/sys/net/core/default_qdisc"), "fq")
	for _, key := range []string{"rx_packets", "tx_packets", "rx_bytes", "tx_bytes"} {
		fixtureFile(t, filepath.Join(f.a.Root, "sys/class/net/tun0/statistics", key), "0")
	}
	const implicitFQ = `[{"kind":"fq","handle":"0:","root":true,"options":{"limit":10000,"flow_limit":100,"buckets":1024,"orphan_mask":1023,"bands":3,"priomap ":[1,2,2,2,1,2,0,0,1,1,1,1,1,1,1,1],"weights ":[589824,196608,65536],"quantum":2668,"initial_quantum":13340,"low_rate_threshold":68750,"refill_delay":40000,"timer_slack":10000,"horizon":10000000,"horizon_drop":null,"offload_horizon":0}}]`
	run := f.a.Run
	f.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		if cmd == "tc" && args[1] == "-s" {
			return []byte(`[{"root":true,"kind":"fq","handle":"0:","bytes":0,"packets":0,"backlog":0,"qlen":0}]`), nil
		}
		if cmd == "tc" && args[1] == "-d" {
			if _, cake := f.rates[3]; !cake {
				return []byte(implicitFQ), nil
			}
		}
		return run(ctx, cmd, args...)
	}
	f.a.sendQueue = func(_ context.Context, msg []byte) error {
		order := binary.NativeEndian
		idx := int(order.Uint32(msg[20:]))
		rate := order.Uint64(msg[56:]) * 8
		f.writes = append(f.writes, rate)
		f.rates[idx] = rate
		return nil
	}
	f.w.a = f.a
	free := f.targets["tun0"]
	free.Rate, free.Unlimited = 0, true
	if err := f.w.Prepare(ctx, free, "tun0"); err != nil {
		t.Fatalf("Prepare failed on default_qdisc=fq: %v", err)
	}
	if err := f.w.Sync(ctx, f.targets); err != nil {
		t.Fatalf("Sync failed on fq-prepared tunnel: %v", err)
	}
	if f.rates[3] != 800000 {
		t.Fatalf("unexpected rate: %v", f.rates)
	}
	if err := f.w.Close(ctx); err != nil || f.rates[3] != 0 {
		t.Fatalf("Close failed on fq-prepared tunnel: err=%v rates=%v", err, f.rates)
	}
}

func TestAutoSyncWithLiveFastPath(t *testing.T) {
	f, free := prepareSetup(t)
	ctx := t.Context()
	now := time.Unix(1_700_000_000, 0)
	f.w.now = func() time.Time { return now }
	if err := f.w.Prepare(ctx, free, "tun0"); err != nil {
		t.Fatal(err)
	}
	baseRun := f.w.a.Run
	calls := 0
	f.w.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		calls++
		return baseRun(ctx, cmd, args...)
	}
	// First Sync changes unlimited -> 800000: must run full Verify + Trial readback.
	if err := f.w.SyncWithLive(ctx, f.targets, nil); err != nil {
		t.Fatal(err)
	}
	if calls == 0 || f.rates[3] != 800000 {
		t.Fatalf("expected full verify+readback on initial rate set: calls=%d rates=%v", calls, f.rates)
	}
	// Steady-state ticks within 60s with matching RTNL AutoLive: zero tc/ip forks!
	calls = 0
	live := map[string]AutoLive{
		"tun0": {Index: 3, Kind: "cake", Handle: "7f01:", Rate: 800000, Valid: true},
	}
	for range 5 {
		now = now.Add(10 * time.Second)
		if err := f.w.SyncWithLive(ctx, f.targets, live); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected 0 tc/ip subprocess calls within 50s fast-path window, got %d", calls)
	}
	// Reaching verifyRefreshInterval (60s) forces a periodic full Verify refresh.
	now = now.Add(10 * time.Second)
	if err := f.w.SyncWithLive(ctx, f.targets, live); err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("expected periodic full Verify refresh at 60s")
	}
	// Next tick immediately after refresh returns to zero-fork fast-path.
	calls = 0
	now = now.Add(5 * time.Second)
	if err := f.w.SyncWithLive(ctx, f.targets, live); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("expected fast-path immediately after periodic refresh, got %d calls", calls)
	}
	// Rate change must still invoke full Verify + Trial readback.
	changed := map[string]AutoTarget{"tun0": f.targets["tun0"]}
	t0 := changed["tun0"]
	t0.Rate = 640000
	changed["tun0"] = t0
	if err := f.w.SyncWithLive(ctx, changed, live); err != nil {
		t.Fatal(err)
	}
	if calls == 0 || f.rates[3] != 640000 {
		t.Fatalf("expected full verify on rate change: calls=%d rates=%v", calls, f.rates)
	}
	// External drift reflected in RTNL live snapshot must fall back to Verify immediately and fail with ErrDrift.
	calls = 0
	f.rates[3] = 1200000
	driftedLive := map[string]AutoLive{
		"tun0": {Index: 3, Kind: "cake", Handle: "7f01:", Rate: 1200000, Valid: true},
	}
	if err := f.w.SyncWithLive(ctx, changed, driftedLive); !errors.Is(err, ErrDrift) || calls == 0 {
		t.Fatalf("expected ErrDrift via Verify fallback, got err=%v calls=%d", err, calls)
	}
	// External tc filter added while RTNL qdisc snapshot still matches: caught on next 60s refresh.
	f2, free2 := prepareSetup(t)
	now2 := time.Unix(1_700_000_000, 0)
	f2.w.now = func() time.Time { return now2 }
	if err := f2.w.Prepare(ctx, free2, "tun0"); err != nil {
		t.Fatal(err)
	}
	baseRun2 := f2.w.a.Run
	calls2 := 0
	externalFilter := false
	f2.w.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		calls2++
		if externalFilter && cmd == "tc" && len(args) >= 2 && args[1] == "filter" {
			return []byte(`[{"protocol":"ip","pref":49152,"kind":"u32"}]`), nil
		}
		return baseRun2(ctx, cmd, args...)
	}
	if err := f2.w.SyncWithLive(ctx, f2.targets, nil); err != nil {
		t.Fatal(err)
	}
	calls2 = 0
	externalFilter = true
	now2 = now2.Add(verifyRefreshInterval)
	live800 := map[string]AutoLive{
		"tun0": {Index: 3, Kind: "cake", Handle: "7f01:", Rate: 800000, Valid: true},
	}
	err := f2.w.SyncWithLive(ctx, f2.targets, live800)
	if err == nil || !strings.Contains(err.Error(), "queue has dependent objects") || calls2 == 0 {
		t.Fatalf("expected periodic Verify to catch external tc filter, got err=%v calls=%d", err, calls2)
	}
}
