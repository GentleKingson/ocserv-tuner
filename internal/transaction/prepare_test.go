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
		if len(f.writes) == 0 && (len(msg) != 96 || binary.NativeEndian.Uint16(msg[6:]) != 0x605 || binary.NativeEndian.Uint64(msg[56:]) != 0) {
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
		if err := f.w.sync(ctx, f.targets); !errors.Is(err, context.DeadlineExceeded) {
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
