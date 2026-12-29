package transaction

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
)

type autoFixture struct {
	*Store
	a       Adapter
	w       *AutoWriter
	targets map[string]AutoTarget
	rates   map[int]uint64
	writes  []uint64
}

func autoSetup(t *testing.T) *autoFixture {
	t.Helper()
	f := &autoFixture{Store: testStore(t), targets: map[string]AutoTarget{}, rates: map[int]uint64{}}
	root := t.TempDir()
	sysctlScope(t, root, "net:[8]")
	fixtureFile(t, filepath.Join(root, "proc/sys/kernel/random/boot_id"), "boot")
	fixtureFile(t, filepath.Join(root, "proc/sys/net/core/default_qdisc"), "fq_codel")
	indices := map[string]int{"tun0": 3, "tun1": 4}
	f.a = Adapter{Root: root, Boot: true, Run: func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		name := args[len(args)-1]
		idx := indices[name]
		if cmd == "ip" {
			return fmt.Appendf(nil, `[{"ifname":%q,"ifindex":%d,"mtu":1334,"link_type":"none","linkinfo":{"info_kind":"tun","info_data":{"type":"tun","persist":false}}}]`, name, idx), nil
		}
		if args[1] != "-d" {
			return []byte("[]"), nil
		}
		if rate, cake := f.rates[idx]; cake {
			bandwidth := strconv.FormatUint(rate/8, 10)
			if rate == 0 {
				bandwidth = `"unlimited"`
			}
			return fmt.Appendf(nil, `[{"kind":"cake","handle":"7f01:","root":true,"options":{"bandwidth":%s,"diffserv":"besteffort","flowmode":"flows","nat":false,"wash":false,"ingress":false,"ack-filter":"disabled","split_gso":true,"rtt":200000,"raw":true,"overhead":0}}]`, bandwidth), nil
		}
		return []byte(`[{"kind":"fq_codel","handle":"0:","root":true,"options":{"limit":10240,"flows":1024,"quantum":1334,"target":4999,"interval":99999,"memory_limit":33554432,"ecn":true,"drop_batch":64}}]`), nil
	}}
	f.a.sendQueue = func(_ context.Context, msg []byte) error {
		order := binary.NativeEndian
		idx := int(order.Uint32(msg[20:]))
		old, cake := f.rates[idx]
		remove := order.Uint16(msg[4:]) == 37
		var rate uint64
		if !remove {
			rate = order.Uint64(msg[56:]) * 8
			if cake && (order.Uint16(msg[6:]) != 5 || order.Uint32(msg[24:]) != 0x7f010000 || len(msg) != 64) {
				t.Fatal("expected same-handle rate change", msg)
			}
		}
		var en Entry
		if err := load(f.w.path(idx), &en); err != nil || en.Queue.Kind != "fq_codel" ||
			!remove && (en.Desired.Options["bandwidth"] != rate || en.PreviousRate != old || en.PreviousUnlimited != (cake && old == 0)) ||
			remove && en.UndoMTU != 1334 {
			t.Fatalf("missing write-ahead record for %d: %+v %v", idx, en, err)
		}
		f.writes = append(f.writes, rate)
		if remove {
			delete(f.rates, idx)
		} else {
			f.rates[idx] = rate
		}
		return nil
	}
	for name, idx := range indices {
		fixtureFile(t, filepath.Join(root, "sys/class/net", name, "ifindex"), strconv.Itoa(idx))
		q, err := network.ReadQueueAt(t.Context(), f.a.Run, name, root)
		if err != nil {
			t.Fatal(err)
		}
		f.targets[name] = AutoTarget{Index: idx, Identity: q.Identity, Rate: 800000}
	}
	var err error
	f.w, err = f.beginAuto(t.Context(), f.a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.w.Close(context.Background()) })
	return f
}

func TestAutoExclusion(t *testing.T) {
	f := autoSetup(t)
	ctx := t.Context()
	if _, err := f.BeginAuto(ctx); !errors.Is(err, ErrAuthorization) {
		t.Fatal("accepted alternate root", err)
	}
	if _, err := f.beginAuto(ctx, f.a); !errors.Is(err, ErrBusy) {
		t.Fatal("second daemon", err)
	}
	if _, err := f.Claim("trial"); !errors.Is(err, ErrBusy) {
		t.Fatal("manual trial", err)
	}
	if err := f.Maintenance(func() error { return nil }); !errors.Is(err, ErrBusy) {
		t.Fatal("maintenance", err)
	}
	if err := f.ReapplyQueue(ctx); !errors.Is(err, ErrBusy) {
		t.Fatal("queue reapply", err)
	}
	if err := f.w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Claim("trial"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.beginAuto(ctx, f.a); !errors.Is(err, ErrBusy) {
		t.Fatal("overlapped manual writer", err)
	}
}

func TestAutoRefusesUnsafeTakeover(t *testing.T) {
	for _, fault := range []string{"zero", "unlimited", "both", "foreign unlimited", "unaligned", "default", "existing", "journal"} {
		t.Run(fault, func(t *testing.T) {
			f := autoSetup(t)
			target := f.targets["tun0"]
			switch fault {
			case "zero":
				target.Rate = 0
			case "unlimited":
				target.Rate, target.Unlimited = 0, true
			case "both":
				target.Unlimited = true
			case "foreign unlimited":
				f.rates[3] = 0
			case "unaligned":
				target.Rate++
			case "default":
				fixtureFile(t, filepath.Join(f.a.Root, "proc/sys/net/core/default_qdisc"), "fq")
			case "existing":
				f.rates[3] = target.Rate
			case "journal":
				// Make the journal unwritable after discovery, before save.
				f.w.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
					if cmd == "ip" {
						if err := os.Mkdir(f.w.path(3), 0700); err != nil {
							t.Fatal(err)
						}
					}
					return f.a.Run(ctx, cmd, args...)
				}
			}
			if err := f.w.Sync(t.Context(), map[string]AutoTarget{"tun0": target}); err == nil || len(f.writes) != 0 {
				t.Fatal(err, f.writes)
			}
		})
	}
}

func (f *autoFixture) rebalance(t *testing.T) {
	t.Helper()
	if err := f.w.Sync(t.Context(), f.targets); err != nil {
		t.Fatal(err)
	}
	for name, rate := range map[string]uint64{"tun0": 1200000, "tun1": 400000} {
		target := f.targets[name]
		target.Rate = rate
		f.targets[name] = target
	}
}

func TestAutoRebalance(t *testing.T) {
	f := autoSetup(t)
	ctx := t.Context()
	f.rebalance(t)
	for range 2 {
		if err := f.w.Sync(ctx, f.targets); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(f.writes, []uint64{800000, 800000, 400000, 1200000}) {
		t.Fatal(f.writes)
	}
	delete(f.targets, "tun1")
	if err := f.w.Sync(ctx, f.targets); err != nil || f.rates[4] != 0 || f.rates[3] != 1200000 {
		t.Fatal(err, f.rates)
	}
	if err := f.w.Close(ctx); err != nil || f.rates[3] != 0 {
		t.Fatal(err, f.rates)
	}
}

func TestAutoUnlimited(t *testing.T) {
	f := autoSetup(t)
	ctx := t.Context()
	limited := f.targets["tun0"]
	free := limited
	free.Rate, free.Unlimited = 0, true
	for _, target := range []AutoTarget{limited, free, free, limited, free} {
		if err := f.w.Sync(ctx, map[string]AutoTarget{"tun0": target}); err != nil {
			t.Fatal(err)
		}
		if rate, cake := f.rates[3]; !cake || rate != target.Rate {
			t.Fatal(f.rates)
		}
	}
	if !slices.Equal(f.writes, []uint64{800000, 0, 800000, 0}) {
		t.Fatal(f.writes)
	}
	if err := f.w.Sync(ctx, nil); err != nil || len(f.rates) != 0 {
		t.Fatal(err, f.rates)
	}
}

func TestAutoUnlimitedCrash(t *testing.T) {
	for _, fromUnlimited := range []bool{false, true} {
		for _, applied := range []bool{false, true} {
			t.Run(fmt.Sprintf("fromUnlimited=%t/applied=%t", fromUnlimited, applied), func(t *testing.T) {
				f := autoSetup(t)
				ctx := t.Context()
				delete(f.targets, "tun1")
				limited := f.targets["tun0"]
				if err := f.w.Sync(ctx, f.targets); err != nil {
					t.Fatal(err)
				}
				f.targets["tun0"] = AutoTarget{Index: limited.Index, Identity: limited.Identity, Unlimited: true}
				if fromUnlimited {
					if err := f.w.Sync(ctx, f.targets); err != nil {
						t.Fatal(err)
					}
					f.targets["tun0"] = limited
				}
				f.w.a.sendQueue = func(ctx context.Context, msg []byte) error {
					if applied {
						f.a.sendQueue(ctx, msg)
					}
					return context.DeadlineExceeded
				}
				// Simulate process death before Sync's cleanup or Close can run.
				if err := f.w.sync(ctx, f.targets, nil); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
				if err := f.w.lock.Close(); err != nil {
					t.Fatal(err)
				}
				w, err := f.beginAuto(ctx, f.a)
				if err != nil || len(f.rates) != 0 {
					t.Fatal(err, f.rates)
				}
				f.w = w
			})
		}
	}
}

func TestAutoUnlimitedReadback(t *testing.T) {
	for _, bad := range []string{"0", "null", `"0"`, `"unknown"`, "99999"} {
		t.Run(bad, func(t *testing.T) {
			f := autoSetup(t)
			delete(f.targets, "tun1")
			if err := f.w.Sync(t.Context(), f.targets); err != nil {
				t.Fatal(err)
			}
			f.w.a.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
				data, err := f.a.Run(ctx, cmd, args...)
				return []byte(strings.Replace(string(data), `"unlimited"`, bad, 1)), err
			}
			target := f.targets["tun0"]
			target.Rate, target.Unlimited = 0, true
			f.targets["tun0"] = target
			if err := f.w.Sync(t.Context(), f.targets); !errors.Is(err, ErrPartial) || len(f.rates) != 1 {
				t.Fatal(err, f.rates)
			}
			f.w.a = f.a
			if err := f.w.Close(t.Context()); err != nil || len(f.rates) != 0 {
				t.Fatal(err, f.rates)
			}
		})
	}
}

func TestAutoInterruptedChange(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(strconv.FormatBool(applied), func(t *testing.T) {
			f := autoSetup(t)
			ctx := t.Context()
			f.rebalance(t)
			f.w.a.sendQueue = func(ctx context.Context, msg []byte) error {
				if binary.NativeEndian.Uint32(msg[20:]) == 3 {
					if binary.NativeEndian.Uint16(msg[4:]) != 37 {
						t.Fatal("increased before confirmed decrease")
					}
					return f.a.sendQueue(ctx, msg)
				}
				if applied && binary.NativeEndian.Uint16(msg[4:]) != 37 {
					f.a.sendQueue(ctx, msg)
				}
				return context.DeadlineExceeded
			}
			if err := f.w.Sync(ctx, f.targets); !errors.Is(err, ErrPartial) || !errors.Is(err, context.DeadlineExceeded) || f.rates[3] != 0 {
				t.Fatal("failure did not roll back independent queue", err, f.rates)
			}
			if err := f.w.Sync(ctx, nil); !errors.Is(err, ErrBusy) {
				t.Fatal("failed writer kept allocating", err)
			}
			if err := f.w.lock.Close(); err != nil { // process death, no Close
				t.Fatal(err)
			}
			if _, err := f.Claim("apply"); !errors.Is(err, ErrBusy) {
				t.Fatal("ignored stale journal", err)
			}
			w, err := f.beginAuto(ctx, f.a)
			if err != nil || f.rates[4] != 0 {
				t.Fatal("restart did not restore default", err, f.rates)
			}
			f.w = w
		})
	}
}

func TestAutoPreservesForeignQueues(t *testing.T) {
	for _, fault := range []string{"identity", "rate", "checksum"} {
		t.Run(fault, func(t *testing.T) {
			f := autoSetup(t)
			if err := f.w.Sync(t.Context(), f.targets); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "identity":
				dev := filepath.Join(f.a.Root, "sys/class/net/tun0")
				if err := os.Rename(dev, dev+"-old"); err != nil {
					t.Fatal(err)
				}
				fixtureFile(t, filepath.Join(dev, "ifindex"), "3")
			case "rate":
				f.rates[3] = 1600000
			case "checksum":
				fixtureFile(t, f.w.path(3), "{}")
			}
			if err := f.w.Sync(t.Context(), f.targets); !errors.Is(err, ErrPartial) || f.rates[3] == 0 || f.rates[4] != 0 {
				t.Fatal(err, f.rates)
			}
			if err := f.w.Close(t.Context()); !errors.Is(err, ErrPartial) {
				t.Fatal(err)
			}
			if _, err := f.beginAuto(t.Context(), f.a); !errors.Is(err, ErrPartial) {
				t.Fatal("restarted over unresolved conflict", err)
			}
		})
	}
}
