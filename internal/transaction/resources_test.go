package transaction

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func fixtureFile(t *testing.T, p, v string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(v), 0600); e != nil {
		t.Fatal(e)
	}
}

func sysctlScope(t *testing.T, root, manager string) tuning.ScopeKey {
	t.Helper()
	for pid, ns := range map[string]string{"self": "net:[8]", "1": manager} {
		dir := filepath.Join(root, "proc", pid, "ns")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(ns, filepath.Join(dir, "net")); err != nil {
			t.Fatal(err)
		}
	}
	return tuning.ScopeKey{Namespace: "net:[8]"}
}

func TestSysctlRecoveryNamespace(t *testing.T) {
	a := Adapter{Root: t.TempDir()}
	op := tuning.Operation{Kind: "sysctl", Key: "net.ipv4.tcp_slow_start_after_idle", Before: "1", Target: "0", Scope: sysctlScope(t, a.Root, "net:[7]")}
	fixtureFile(t, a.kernel(op.Key), "0")
	if _, err := a.Prepare(t.Context(), op, false); !errors.Is(err, ErrAuthorization) {
		t.Fatal("timer cannot reach trial namespace", err)
	}
	op.Scope.Namespace = "net:[7]"
	if err := a.Execute(t.Context(), Entry{Operation: op}, Undo); !errors.Is(err, ErrDrift) {
		t.Fatal("wrong namespace accepted", err)
	}
	if v, err := readValue(a.kernel(op.Key)); err != nil || v != "0" {
		t.Fatal(v, err)
	}
}

func TestSysctlBootRecovery(t *testing.T) {
	for _, scenario := range []string{"runtime-only", "prepared", "persisted", "unknown", "mismatch", "conflict", "truncated"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			a := Adapter{Root: t.TempDir()}
			s.Runtime = fakeRuntime("")
			s.Runtime.Prepare, s.Runtime.Execute = a.Prepare, a.Execute
			p := trialPlan()
			op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4096", Target: "16384", Risk: "high", Activation: "runtime", Scope: sysctlScope(t, a.Root, "net:[8]")}
			p.Operations[0] = op
			p.Digest = p.Hash()
			path := filepath.Join(a.Root, "etc/sysctl.d", network.Managed)
			fixtureFile(t, a.kernel(op.Key), op.Before)
			old := "# managed by ocserv-tuner\n"
			if scenario != "runtime-only" && scenario != "unknown" {
				old += op.Key + " = 8192\n"
			}
			fixtureFile(t, path, old)
			id, err := s.Apply(ctx, p, Options{Authorized: true, AlternateAccess: true})
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "runtime-only" {
				if err := s.arm(ctx, id, Committing, time.Minute); err != nil {
					t.Fatal(err)
				}
				en, err := a.Prepare(ctx, op, true)
				if err != nil {
					t.Fatal(err)
				}
				en.Stage = "prepared"
				if err := s.Record(id, en); err != nil {
					t.Fatal(err)
				}
				if scenario != "prepared" {
					if err := a.Execute(ctx, en, Persist); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "truncated" {
					if err := os.Remove(filepath.Join(s.dir(id), "journal", "00000004.json")); err != nil {
						t.Fatal(err)
					}
					old = string(en.Next)
				}
			}
			if scenario == "conflict" {
				old = "manual edit\n"
				fixtureFile(t, path, old)
			}
			kernel := "8192"
			if scenario == "mismatch" || scenario == "runtime-only" {
				kernel = op.Target
			}
			fixtureFile(t, a.kernel(op.Key), kernel)
			r, err := s.Status(id)
			if err != nil {
				t.Fatal(err)
			}
			r.Boot = "previous-boot"
			if err := s.put(r); err != nil {
				t.Fatal(err)
			}
			err = s.Recover(ctx, id)
			got, readErr := s.Status(id)
			if readErr != nil {
				t.Fatal(readErr)
			}
			switch scenario {
			case "runtime-only", "prepared", "persisted":
				if err != nil || got.State != RolledBack {
					t.Fatal(got, err)
				}
			default:
				if !errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), op.Key) || got.State != RecoveryRequired {
					t.Fatal(got, err)
				}
			}
			for file, want := range map[string]string{path: old, a.kernel(op.Key): kernel} {
				if b, err := os.ReadFile(file); err != nil || string(b) != want {
					t.Fatal(file, string(b), err)
				}
			}
		})
	}
}

type controlFixture struct {
	pid, socket                    int
	config                         string
	reloads, legacy, checks        int
	failReload, switchBeforeReload bool
	stopState                      string
	invalidConfig                  bool
}

func managedAdapter(t *testing.T, s *Store) (Adapter, *controlFixture) {
	t.Helper()
	c := &controlFixture{pid: 123, socket: 123, config: "/ocserv.conf"}
	a := Adapter{Root: t.TempDir(), Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name + " " + strings.Join(args, " ") {
		case "systemctl show -p LoadState,ActiveState,SubState,MainPID,ControlPID -- ocserv.service":
			if c.stopState == "" {
				return nil, errors.New("unit state unavailable")
			}
			return []byte(c.stopState), nil
		case "systemctl show -p LoadState,ActiveState,MainPID,ExecStart,EnvironmentFiles -- ocserv.service":
			return fmt.Appendf(nil, "LoadState=loaded\nActiveState=active\nMainPID=%d\nExecStart={ path=/usr/sbin/ocserv ; argv[]=/usr/sbin/ocserv --config %s ; }", c.pid, c.config), nil
		case "occtl --json show status":
			return fmt.Appendf(nil, `{"Server PID":%d}`, c.socket), nil
		case "occtl reload":
			c.reloads++
			if c.failReload && c.reloads == 1 {
				return nil, errors.New("reload failed")
			}
		case "systemctl reload ocserv.service":
			c.legacy++
		default:
			if name != "ocserv" || args[0] != "--test-config" {
				t.Fatal(name, args)
			}
			if c.invalidConfig {
				return nil, errors.New("invalid configuration")
			}
			c.checks++
			if c.switchBeforeReload && c.checks == 2 {
				c.pid, c.socket, c.config = 321, 321, "/other.conf"
			}
		}
		return nil, nil
	}}
	for _, pid := range []string{"123", "321"} {
		proc := filepath.Join(a.Root, "proc", pid)
		fixtureFile(t, filepath.Join(proc, "comm"), "ocserv-main\n")
		fixtureFile(t, filepath.Join(proc, "stat"), pid+" (ocserv-main) S "+strings.Repeat("0 ", 18)+"456")
		fixtureFile(t, filepath.Join(proc, "cmdline"), "ocserv\x00\x00")
		if err := os.Symlink("/usr/sbin/ocserv", filepath.Join(proc, "exe")); err != nil {
			t.Fatal(err)
		}
	}
	fixtureFile(t, filepath.Join(a.Root, c.config), "dpd = 90\n")
	fixtureFile(t, filepath.Join(a.Root, "other.conf"), "dpd = 75\n")
	fake := fakeRuntime("")
	s.Runtime = a.Runtime()
	s.Runtime.Arm, s.Runtime.Disarm, s.Runtime.Check = fake.Arm, fake.Disarm, fake.Check
	return a, c
}

func TestManagedControlDrift(t *testing.T) {
	for _, scenario := range []string{"before-write", "before-reload", "pid", "reused-pid", "config", "replacement", "stopped", "undo"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			a, c := managedAdapter(t, s)
			p, o := managedPlan()
			p, err := a.BindManaged(ctx, p, c.config)
			if err != nil {
				t.Fatal(err)
			}
			o.ApprovalDigest = p.ApprovalDigest("occtl")
			wantReloads := 1
			if scenario == "before-write" {
				c.pid, c.socket = 321, 321
				fresh, err := a.BindManaged(ctx, p, c.config)
				if err != nil || fresh.Approved("occtl", o.ApprovalDigest) {
					t.Fatal("replacement accepted", err)
				}
				if id, err := s.Apply(ctx, fresh, o); id != "" || !errors.Is(err, ErrDrift) {
					t.Fatal(id, err)
				}
			}
			c.switchBeforeReload = scenario == "before-reload"
			id, err := s.Apply(ctx, p, o)
			if scenario == "before-write" || scenario == "before-reload" {
				wantReloads = 0
			} else {
				if err != nil {
					t.Fatal(err)
				}
				switch scenario {
				case "pid":
					c.pid, c.socket = 321, 321
				case "reused-pid":
					fixtureFile(t, filepath.Join(a.Root, "proc/123/stat"), "123 (ocserv-main) S "+strings.Repeat("0 ", 18)+"987")
				case "config":
					c.config = "/other.conf"
				case "stopped":
					c.pid = 0
				default:
					c.pid, c.socket, c.config = 321, 321, "/other.conf"
				}
				if scenario == "undo" {
					err = s.RecoverRequest(ctx, id, requestID, false)
				} else {
					err = s.ConfirmRequest(ctx, id, requestID)
				}
			}
			if !errors.Is(err, ErrPartial) || c.reloads != wantReloads || c.legacy != 0 {
				t.Fatal(c, err)
			}
			checkReceipt(t, s, id, RecoveryRequired)
			for file, want := range map[string]string{"ocserv.conf": "dpd = 90\n", "other.conf": "dpd = 75\n"} {
				if b, err := os.ReadFile(filepath.Join(a.Root, file)); err != nil || string(b) != want {
					t.Fatal(file, string(b), err)
				}
			}
		})
	}
}

func TestManagedLocalRecovery(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	a, c := managedAdapter(t, s)
	p, o := managedPlan()
	p, err := a.BindManaged(ctx, p, c.config)
	if err != nil {
		t.Fatal(err)
	}
	o.ApprovalDigest = p.ApprovalDigest("occtl")
	id, err := s.Apply(ctx, p, o)
	if err != nil {
		t.Fatal(err)
	}
	const unit = "ocserv.service"
	const stopped = "LoadState=loaded\nActiveState=inactive\nSubState=dead\nMainPID=0\nControlPID=0\n"
	c.pid, c.socket = 0, 0
	if err := s.ConfirmRequest(ctx, id, requestID); !errors.Is(err, ErrPartial) {
		t.Fatal(err)
	}
	path := filepath.Join(a.Root, c.config)
	if b, err := os.ReadFile(path); err != nil || string(b) != "dpd = 90\n" {
		t.Fatal(string(b), err)
	}
	blocked := func(reason string) {
		t.Helper()
		if err := s.Recover(ctx, id); !errors.Is(err, ErrPartial) || !errors.Is(s.StartupCheck(unit), ErrPartial) {
			t.Fatal(reason, err)
		}
		checkReceipt(t, s, id, RecoveryRequired)
	}
	c.stopState = stopped
	unix := filepath.Join(a.Root, "proc/net/unix")
	fixtureFile(t, unix, "Num RefCount Protocol Flags Type St Inode Path\n")
	run := s.Runtime.Execute
	s.Runtime.Execute = func(ctx context.Context, en Entry, phase Phase) error {
		if !errors.Is(s.StartupCheck(unit), ErrPartial) {
			t.Fatal("retry released guard before validating the file")
		}
		return run(ctx, en, phase)
	}
	blocked("original process alive")
	if err := os.RemoveAll(filepath.Join(a.Root, "proc/123")); err != nil {
		t.Fatal(err)
	}
	blocked("replacement still running")
	if err := os.Rename(filepath.Join(a.Root, "proc/321"), filepath.Join(a.Root, "next")); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"", "MainPID=0", strings.Replace(stopped, "inactive", "activating", 1), strings.Replace(stopped, "ControlPID=0", "ControlPID=77", 1)} {
		c.stopState = state
		blocked("not proven stopped: " + state)
	}
	c.stopState = stopped
	fixtureFile(t, unix, "Num RefCount Protocol Flags Type St Inode Path\n00: 01 0 0 1 01 42 /var/run/occtl.socket\n")
	blocked("control socket still present")
	fixtureFile(t, unix, "Num RefCount Protocol Flags Type St Inode Path\n")
	c.invalidConfig = true
	blocked("config test failed")
	c.invalidConfig = false
	fixtureFile(t, path, "dpd = 75\n")
	blocked("conflicting value")
	fixtureFile(t, path, "dpd = 90\n")
	if err := s.Timeout(ctx, id, 4); err != nil || !errors.Is(s.StartupCheck(unit), ErrPartial) {
		t.Fatal("timer released startup guard", err)
	}
	if err := s.RecoverRequest(ctx, id, requestID, false); !errors.Is(err, ErrBusy) {
		t.Fatal("managed repair accepted", err)
	}
	if err := s.Recover(ctx, id); !errors.Is(err, ErrPartial) {
		t.Fatal("reported success while offline", err)
	}
	if err := s.StartupCheck(unit); err != nil {
		t.Fatal("restored configuration still blocked", err)
	}
	checkReceipt(t, s, id, RecoveryRequired)
	if err := os.Rename(filepath.Join(a.Root, "next"), filepath.Join(a.Root, "proc/321")); err != nil {
		t.Fatal(err)
	}
	c.pid, c.socket, c.config = 321, 321, "/other.conf"
	if err := s.Recover(ctx, id); !errors.Is(err, ErrPartial) {
		t.Fatal("accepted different configuration", err)
	}
	c.config = "/ocserv.conf"
	fixtureFile(t, path, "dpd = 30\n")
	if err := s.Recover(ctx, id); !errors.Is(err, ErrPartial) {
		t.Fatal("ignored edited configuration", err)
	}
	fixtureFile(t, path, "dpd = 90\n")
	check := s.Runtime.Check
	s.Runtime.Check = func(context.Context, tuning.Plan) (Health, error) { return Health{}, nil }
	if err := s.Recover(ctx, id); !errors.Is(err, ErrPartial) {
		t.Fatal("ignored failed health check", err)
	}
	checkReceipt(t, s, id, RecoveryRequired)
	s.Runtime.Check = check
	if err := s.Recover(ctx, id); err != nil || c.reloads != 1 || c.legacy != 0 {
		t.Fatal(err, c)
	}
	checkReceipt(t, s, id, RolledBack)
}

func TestManagedTransportLocalRecovery(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	a, c := managedAdapter(t, s)
	p, o := managedPlan()
	p.Intent.Module, p.Intent.Dedicated = "transport", true
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4096", Target: "16384", Risk: "high", Activation: "runtime", Scope: sysctlScope(t, a.Root, "net:[8]")}
	p.Operations = []tuning.Operation{op}
	fixtureFile(t, a.kernel(op.Key), op.Before)
	fixtureFile(t, filepath.Join(a.Root, "etc/sysctl.d", network.Managed), "# managed by ocserv-tuner\n")
	p, err := a.BindManaged(ctx, p, c.config)
	if err != nil {
		t.Fatal(err)
	}
	o.ApprovalDigest = p.ApprovalDigest("occtl")
	s.Runtime.Check = func(ctx context.Context, plan tuning.Plan) (Health, error) {
		return Health{Checks: map[string]bool{"service": true}}, a.checkControl(ctx, plan.Operations[0])
	}
	id, err := s.Apply(ctx, p, o)
	if err != nil {
		t.Fatal(err)
	}
	c.pid, c.socket = 321, 321
	if err := s.ConfirmRequest(ctx, id, requestID); !errors.Is(err, ErrPartial) {
		t.Fatal(err)
	}
	if got, err := readValue(a.kernel(op.Key)); err != nil || got != "4096" {
		t.Fatal(got, err)
	}
	fixtureFile(t, a.kernel(op.Key), "8192")
	if err := s.Recover(ctx, id); !errors.Is(err, ErrPartial) {
		t.Fatal("ignored kernel drift", err)
	}
	fixtureFile(t, a.kernel(op.Key), "4096")
	c.socket = 0
	if err := s.Recover(ctx, id); !errors.Is(err, ErrPartial) {
		t.Fatal("unverified socket", err)
	}
	c.socket = 321
	if err := s.Recover(ctx, id); err != nil || c.reloads != 0 {
		t.Fatal(err, c)
	}
	checkReceipt(t, s, id, RolledBack)
}

func TestManagedBootDefinition(t *testing.T) {
	const header = "# managed by ocserv-tuner\n"
	const original = header + "net.core.rmem_max = 8192\n"
	const changed = header + "net.core.rmem_max = 12288\n"
	for _, scenario := range []string{"value", "absent", "source", "added", "after-prepare", "during-trial", "other-key"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			a, c := managedAdapter(t, s)
			p, o := managedPlan()
			p.Intent.Module, p.Intent.Dedicated = "transport", true
			op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4096", Target: "16384", Risk: "high", Activation: "runtime", Scope: sysctlScope(t, a.Root, "net:[8]")}
			p.Operations = []tuning.Operation{op}
			path := filepath.Join(a.Root, "etc/sysctl.d", network.Managed)
			kernel := a.kernel(op.Key)
			fixtureFile(t, kernel, op.Before)
			fixtureFile(t, path, original)
			if scenario == "added" {
				fixtureFile(t, path, header)
			}
			p, err := a.BindManaged(ctx, p, c.config)
			if err != nil {
				t.Fatal(err)
			}
			o.ApprovalDigest = p.ApprovalDigest("occtl")
			wantFile, wantKernel := changed, op.Before
			switch scenario {
			case "after-prepare":
				en, err := a.Prepare(ctx, p.Operations[0], false)
				if err != nil {
					t.Fatal(err)
				}
				fixtureFile(t, path, changed)
				en.ReloadVia = "occtl"
				if err := a.Execute(ctx, en, Trial); !errors.Is(err, ErrDrift) {
					t.Fatal(err)
				}
			case "during-trial", "other-key":
				id, err := s.Apply(ctx, p, o)
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "other-key" {
					const other = "net.core.wmem_max = 9999\n"
					fixtureFile(t, path, original+other)
					fresh, err := a.BindManaged(ctx, p, c.config)
					if err != nil || !fresh.Approved("occtl", o.ApprovalDigest) {
						t.Fatal("unrelated key invalidated approval", err)
					}
					if err := s.ConfirmRequest(ctx, id, requestID); err != nil {
						t.Fatal(err)
					}
					wantFile, wantKernel = header+"net.core.rmem_max = 16384\n"+other, "16384\n"
					checkReceipt(t, s, id, Committed)
				} else {
					fixtureFile(t, path, changed)
					if err := s.ConfirmRequest(ctx, id, requestID); !errors.Is(err, ErrDrift) {
						t.Fatal(err)
					}
					wantKernel = "4096\n"
					checkReceipt(t, s, id, RolledBack)
				}
			default:
				if scenario == "absent" || scenario == "source" {
					wantFile = header
				}
				if scenario == "source" {
					fixtureFile(t, filepath.Join(a.Root, "etc/sysctl.d/50-other.conf"), "net.core.rmem_max = 8192\n")
				}
				fixtureFile(t, path, wantFile)
				fresh, err := a.BindManaged(ctx, p, c.config)
				if err != nil {
					t.Fatal(err)
				}
				if id, err := s.Apply(ctx, fresh, o); id != "" || !errors.Is(err, ErrDrift) {
					t.Fatal(id, err)
				}
				if rows, err := s.History(); err != nil || len(rows) != 0 {
					t.Fatal(rows, err)
				}
				if _, err := s.Apply(ctx, p, o); !errors.Is(err, ErrDrift) {
					t.Fatal("executed stale plan", err)
				}
			}
			for file, want := range map[string]string{path: wantFile, kernel: wantKernel} {
				if got, err := os.ReadFile(file); err != nil || string(got) != want {
					t.Fatal(file, string(got), err)
				}
			}
		})
	}
}

func TestManagedTransportRecovery(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	a, _ := managedAdapter(t, s)
	p, o := managedPlan()
	p.Intent.Module, p.Intent.Dedicated = "transport", true
	scope := sysctlScope(t, a.Root, "net:[8]")
	p.Operations = []tuning.Operation{
		{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4096", Target: "16384", Risk: "high", Activation: "runtime", Scope: scope},
		{Kind: "sysctl", Key: "net.core.wmem_max", Before: "8192", Target: "32768", Risk: "high", Activation: "runtime", Scope: scope},
	}
	path := filepath.Join(a.Root, "etc/sysctl.d", network.Managed)
	original := "# managed by ocserv-tuner\nnet.core.rmem_max = 6000\nnet.core.wmem_max = 9000\n"
	fixtureFile(t, path, original)
	for _, op := range p.Operations {
		fixtureFile(t, a.kernel(op.Key), op.Before)
	}
	p, err := a.BindManaged(ctx, p, "/ocserv.conf")
	if err != nil {
		t.Fatal(err)
	}
	o.ApprovalDigest = p.ApprovalDigest("occtl")
	id, err := s.Apply(ctx, p, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.arm(ctx, id, Committing, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, op := range p.Operations {
		if err := s.step(ctx, id, op, true, o.ReloadVia); err != nil {
			t.Fatal(err)
		}
	}
	// Both keys share one file. The reboot loaded only the second new value.
	r, err := s.Status(id)
	if err != nil {
		t.Fatal(err)
	}
	r.Boot = "previous-boot"
	if err := s.put(r); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, a.kernel("net.core.rmem_max"), "6000")
	if err := s.Recover(ctx, id); !errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "net.core.wmem_max") {
		t.Fatal(err)
	}
	checkReceipt(t, s, id, RecoveryRequired)
	for file, want := range map[string]string{path: original, a.kernel("net.core.rmem_max"): "6000", a.kernel("net.core.wmem_max"): "32768\n"} {
		if got, err := os.ReadFile(file); err != nil || string(got) != want {
			t.Fatal(file, string(got), err)
		}
	}
	fixtureFile(t, a.kernel("net.core.wmem_max"), "9000")
	if err := s.Recover(ctx, id); err != nil {
		t.Fatal(err)
	}
	checkReceipt(t, s, id, RolledBack)
}

func TestManagedReload(t *testing.T) {
	for _, scenario := range []string{"manual", "timer", "failed", "wrong-socket", "boot", "legacy", "confirm"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			a, c := managedAdapter(t, s)
			p, o := managedPlan()
			if scenario == "legacy" {
				o = Options{Authorized: true, AlternateAccess: true}
				p.Operations[0].Control = nil
				p.Digest = p.Hash()
			} else {
				var err error
				p, err = a.BindManaged(ctx, p, c.config)
				if err != nil {
					t.Fatal(err)
				}
				o.ApprovalDigest = p.ApprovalDigest("occtl")
			}
			c.failReload = scenario == "failed"
			if scenario == "wrong-socket" {
				c.socket = 321
			}
			path := filepath.Join(a.Root, "ocserv.conf")
			id, err := s.Apply(ctx, p, o)
			if scenario == "failed" {
				if !errors.Is(err, ErrReverted) {
					t.Fatal(err)
				}
			} else if scenario == "wrong-socket" {
				if err == nil || c.reloads != 0 || c.legacy != 0 {
					t.Fatal(err, c)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				r, err := s.Status(id)
				if err != nil {
					t.Fatal(err)
				}
				switch scenario {
				case "confirm":
					if err := s.ConfirmRequest(ctx, id, requestID); err != nil {
						t.Fatal(err)
					}
					checkReceipt(t, s, id, Committed)
					if b, err := os.ReadFile(path); err != nil || string(b) != "dpd = 30\n" || c.reloads != 1 || c.legacy != 0 {
						t.Fatal(string(b), c, err)
					}
					return
				case "timer":
					r.Deadline = 1
					if err := s.put(r); err != nil {
						t.Fatal(err)
					}
					if err := s.ConfirmRequest(ctx, id, requestID); !errors.Is(err, ErrExpired) {
						t.Fatal(err)
					}
					if err := s.RecoverRequest(ctx, id, requestID, false); !errors.Is(err, ErrExpired) {
						t.Fatal(err)
					}
					err = s.Timeout(ctx, id, r.Generation)
				case "boot":
					c.pid, c.socket = 0, 0
					r.Boot = "previous-boot"
					if err := s.put(r); err != nil {
						t.Fatal(err)
					}
					err = s.Recover(ctx, id)
				default:
					err = s.Recover(ctx, id)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "dpd = 90\n" {
				t.Fatal(string(b), err)
			}
			if scenario == "legacy" {
				if c.legacy != 2 || c.reloads != 0 {
					t.Fatal(c)
				}
				return
			}
			if scenario == "wrong-socket" {
				return
			}
			want := 2
			if scenario == "boot" {
				want = 1
			}
			if c.checks != 4 || c.legacy != 0 || c.reloads != want {
				t.Fatal(c)
			}
			checkReceipt(t, s, id, RolledBack)
		})
	}
}

func TestPerUserTransport(t *testing.T) {
	a := Adapter{Root: t.TempDir()}
	main := a.Root + "/ocserv.conf"
	fixtureFile(t, main, "config-per-user = /users/\n")
	fixtureFile(t, a.Root+"/users/lab", "no-udp = false # keep\n")
	op := tuning.Operation{Kind: "ocserv", Key: "no-udp", Before: "false", Target: "true", Scope: tuning.ScopeKey{Service: "ocserv.service", MainConfig: "/ocserv.conf", Config: "/users/lab"}}
	en, err := a.Prepare(t.Context(), op, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []Phase{Trial, Verify, Undo} {
		if err := a.Execute(t.Context(), en, phase); err != nil {
			t.Fatal(phase, err)
		}
		want := "true"
		if phase == Undo {
			want = "false"
		}
		if data, err := os.ReadFile(en.Path); err != nil || string(data) != "no-udp = "+want+" # keep\n" {
			t.Fatal(phase, string(data), err)
		}
	}
	if err := os.Symlink("lab", a.Root+"/users/alias"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alias", "../lab", "missing"} {
		if _, _, err := UserConfig(a.Root, "/ocserv.conf", name); err == nil {
			t.Fatal(name)
		}
	}
	fixtureFile(t, main, "config-per-user = /users/\ndefault-user-config = /users/lab\n")
	if _, err := a.Prepare(t.Context(), op, false); err == nil {
		t.Fatal("shared fallback")
	}
}

func TestSeparateRuntime(t *testing.T) {
	root := t.TempDir()
	kernel := filepath.Join(root, "proc/sys/net/core/rmem_max")
	conf := filepath.Join(root, "etc/sysctl.d/90-ocserv-tuner.conf")
	old := "# managed by ocserv-tuner\nnet.core.rmem_max = 8388608\n"
	fixtureFile(t, kernel, "4194304")
	fixtureFile(t, conf, old)
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4194304", Target: "16777216"}
	op.Scope = sysctlScope(t, root, "net:[8]")
	a := Adapter{Root: root}
	ctx := t.Context()
	trial, e := a.Prepare(ctx, op, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Execute(ctx, trial, Trial); e != nil {
		t.Fatal(e)
	}
	if b, e := os.ReadFile(conf); e != nil || string(b) != old {
		t.Fatal(string(b), e)
	}
	commit, e := a.Prepare(ctx, op, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Execute(ctx, commit, Persist); e != nil {
		t.Fatal(e)
	}
	if b, e := os.ReadFile(conf); e != nil || !strings.Contains(string(b), op.Target) {
		t.Fatal(string(b), e)
	}
	for _, en := range []Entry{commit, trial} {
		if e = a.Execute(ctx, en, Undo); e != nil {
			t.Fatal(e)
		}
	}
	for p, want := range map[string]string{kernel: "4194304", conf: old} {
		b, e := os.ReadFile(p)
		if e != nil || strings.TrimSpace(string(b)) != strings.TrimSpace(want) {
			t.Fatal(string(b), e)
		}
	}
	fixtureFile(t, filepath.Join(root, "etc/sysctl.d/99-custom.conf"), "net.core.rmem_max=1")
	if _, e = network.ResolveSysctl(root, op.Key); e == nil {
		t.Fatal("shadowed")
	}
	restarted := false
	a.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		restarted = true
		return nil, nil
	}
	if _, e = a.Prepare(ctx, tuning.Operation{Kind: "systemd", Key: "LimitNOFILE", Target: "1024"}, false); e == nil || restarted {
		t.Fatal("restart")
	}
}

func TestMultiFieldVerify(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "etc/ocserv.conf")
	fixtureFile(t, path, "dpd = 90\nmobile-dpd = 600\n")
	a := Adapter{Root: root, Run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil }}
	var all []Entry
	for _, op := range []tuning.Operation{{Kind: "ocserv", Key: "dpd", Before: "90", Target: "30"}, {Kind: "ocserv", Key: "mobile-dpd", Before: "600", Target: "300"}} {
		op.Scope = tuning.ScopeKey{Service: "ocserv.service", Config: "/etc/ocserv.conf"}
		en, e := a.Prepare(t.Context(), op, false)
		if e != nil {
			t.Fatal(e)
		}
		if e = a.Execute(t.Context(), en, Trial); e != nil {
			t.Fatal(e)
		}
		all = append(all, en)
	}
	for _, en := range all {
		if e := a.Execute(t.Context(), en, Verify); e != nil {
			t.Fatal(e)
		}
	}
}

func TestHistoricalDefinition(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "etc/sysctl.d/90-ocserv-tuner.conf")
	fixtureFile(t, path, "# managed by ocserv-tuner\nnet.core.rmem_max = 16777216\n")
	fixtureFile(t, filepath.Join(root, "proc/sys/net/core/rmem_max"), "4194304")
	s := testStore(t)
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4194304", Target: "16777216"}
	op.Scope = sysctlScope(t, root, "net:[8]")
	a := Adapter{Root: root}
	if e := s.SaveSnapshot(Snapshot{ID: "snap-old", Operations: []tuning.Operation{op}, Images: map[string]FileImage{op.Identity(): {Exists: true, Data: []byte("# managed by ocserv-tuner\nnet.core.rmem_max = 8388608\n")}}}); e != nil {
		t.Fatal(e)
	}
	op.Before, op.Target = op.Target, op.Before
	op.Restore = "snap-old"
	en, e := a.Prepare(t.Context(), op, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.historical(&en); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(en.Next), "8388608") {
		t.Fatal(string(en.Next))
	}
}

func TestQueueExternalEdit(t *testing.T) {
	writes := 0
	a := Adapter{Run: func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		if cmd == "ip" {
			return []byte(`[{"ifname":"eth0","ifindex":2,"address":"aa"}]`), nil
		}
		if args[0] == "qdisc" {
			writes++
			return nil, nil
		}
		if args[1] == "-d" {
			return []byte(`[{"root":true,"kind":"fq","options":{"limit":42}}]`), nil
		}
		return []byte("[]"), nil
	}}
	q := network.QueueImage{Index: 2, Device: "eth0", Identity: "aa", Kind: "fq_codel", Options: map[string]uint64{"limit": 100}, Classes: []byte("[]"), Filters: []byte("[]"), Ingress: []byte("[]")}
	target := q
	target.Kind = "fq"
	target.Options = map[string]uint64{}
	en := Entry{Queue: &q, Desired: &target, Operation: tuning.Operation{Kind: "qdisc"}}
	if e := a.Execute(t.Context(), en, Undo); e == nil || writes != 0 {
		t.Fatal(e, writes)
	}
}

func TestTrialPersistentDrift(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "etc/sysctl.d/90-ocserv-tuner.conf")
	fixtureFile(t, path, "# managed by ocserv-tuner\nnet.core.rmem_max = 8388608\n")
	fixtureFile(t, filepath.Join(root, "proc/sys/net/core/rmem_max"), "4194304")
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4194304", Target: "16777216"}
	op.Scope = sysctlScope(t, root, "net:[8]")
	a := Adapter{Root: root}
	en, e := a.Prepare(t.Context(), op, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Execute(t.Context(), en, Trial); e != nil {
		t.Fatal(e)
	}
	fixtureFile(t, path, "# managed by ocserv-tuner\nnet.core.rmem_max = 123456\n")
	if e = a.Execute(t.Context(), en, Verify); e == nil {
		t.Fatal("external edit hidden")
	}
}

func TestHistoricalLinkSwitch(t *testing.T) {
	s := testStore(t)
	op := tuning.Operation{Kind: "ocserv", Key: "dpd", Restore: "snap-old"}
	if e := s.SaveSnapshot(Snapshot{ID: "snap-old", Images: map[string]FileImage{op.Identity(): {Path: "/old"}}}); e != nil {
		t.Fatal(e)
	}
	if e := s.historical(&Entry{Operation: op, Image: &FileImage{Path: "/new"}}); e == nil {
		t.Fatal("link drift")
	}
}

func TestDiskTransactionRestore(t *testing.T) {
	root := t.TempDir()
	conf := filepath.Join(root, "etc/sysctl.d/90-ocserv-tuner.conf")
	kernel := filepath.Join(root, "proc/sys/net/core/rmem_max")
	header := "# managed by ocserv-tuner\nnet.core.rmem_max = "
	fixtureFile(t, conf, header+"8388608\n")
	fixtureFile(t, kernel, "4194304")
	s := testStore(t)
	a := Adapter{Root: root}
	s.Runtime = fakeRuntime(kernel)
	s.Runtime.Prepare = a.Prepare
	s.Runtime.Execute = a.Execute
	p := trialPlan()
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4194304", Target: "16777216", Activation: "runtime", Risk: "high"}
	op.Scope = sysctlScope(t, root, "net:[8]")
	p.Operations = []tuning.Operation{op}
	p.Digest = p.Hash()
	opts := Options{Authorized: true, AlternateAccess: true}
	id, e := s.Apply(t.Context(), p, opts)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Confirm(t.Context(), id); e != nil {
		t.Fatal(e)
	}
	op.Restore = string(id)
	op.Before, op.Target = op.Target, op.Before
	p.Operations = []tuning.Operation{op}
	p.Digest = p.Hash()
	id, e = s.Apply(t.Context(), p, opts)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Confirm(t.Context(), id); e != nil {
		t.Fatal(e)
	}
	for path, want := range map[string]string{conf: header + "8388608\n", kernel: "4194304\n"} {
		b, e := os.ReadFile(path)
		if e != nil || string(b) != want {
			t.Fatal(string(b), e)
		}
	}
}

func TestTunnelQueueTemporaryOnly(t *testing.T) {
	s := testStore(t)
	s.Runtime = fakeRuntime(filepath.Join(t.TempDir(), "unused"))
	p := trialPlan()
	p.Operations = []tuning.Operation{{Key: "qdisc", Kind: "qdisc", Activation: "runtime", Risk: "high", Target: "fq maxrate 240000000"}}
	p.Digest = p.Hash()
	if id, err := s.Apply(t.Context(), p, Options{Authorized: true, AlternateAccess: true}); id != "" || err != ErrAuthorization {
		t.Fatalf("unexpected trial %q %v", id, err)
	}
}

func TestTunnelQueueRoundTrip(t *testing.T) {
	const codel = `[{"kind":"fq_codel","handle":"0:","root":true,"refcnt":2,"options":{"limit":10240,"flows":1024,"quantum":1334,"target":4999,"interval":99999,"memory_limit":33554432,"ecn":true,"drop_batch":64}}]`
	const limited = `[{"kind":"fq","handle":"8051:","root":true,"refcnt":2,"options":{"limit":10000,"flow_limit":100,"buckets":1024,"orphan_mask":1023,"bands":3,"priomap ":[1,2,2,2,1,2,0,0,1,1,1,1,1,1,1,1],"weights ":[589824,196608,65536],"quantum":2668,"initial_quantum":13340,"maxrate":30000000,"low_rate_threshold":68750,"refill_delay":40000,"timer_slack":10000,"horizon":10000000,"horizon_drop":null,"offload_horizon":0}}]`
	unlimited := strings.Replace(limited, `"maxrate":30000000,`, "", 1)
	root := t.TempDir()
	fixtureFile(t, filepath.Join(root, "proc/sys/kernel/random/boot_id"), "boot")
	ns := filepath.Join(root, "proc/self/ns/net")
	if err := os.MkdirAll(filepath.Dir(ns), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("net:[7]", ns); err != nil {
		t.Fatal(err)
	}
	dev := filepath.Join(root, "sys/class/net/vpns0")
	fixtureFile(t, filepath.Join(dev, "ifindex"), "3")
	queue, filters := limited, "[]"
	mtu := 1334
	writes := 0
	fail := false
	a := Adapter{Root: root, Run: func(_ context.Context, cmd string, args ...string) ([]byte, error) {
		if cmd == "ip" {
			return fmt.Appendf(nil, `[{"ifname":"vpns0","ifindex":3,"mtu":%d,"link_type":"none","linkinfo":{"info_kind":"tun","info_data":{"type":"tun","persist":false}}}]`, mtu), nil
		}
		if args[0] == "-j" {
			switch args[1] {
			case "-d":
				return []byte(queue), nil
			case "filter":
				return []byte(filters), nil
			case "class":
				return []byte("[]"), nil
			}
		}
		return nil, fmt.Errorf("unexpected name-based write %s %v", cmd, args)
	}}
	a.sendQueue = func(_ context.Context, msg []byte) error {
		writes++
		order := binary.NativeEndian
		if len(msg) < 36 || order.Uint32(msg) != uint32(len(msg)) || order.Uint32(msg[20:]) != 3 || order.Uint32(msg[28:]) != 0xffffffff {
			t.Fatalf("wrong device or parent %x", msg)
		}
		switch order.Uint16(msg[4:]) {
		case 37:
			if len(msg) != 44 || order.Uint16(msg[6:]) != 5 || order.Uint32(msg[24:]) != 0x7f010000 ||
				order.Uint16(msg[36:]) != 7 || order.Uint16(msg[38:]) != 1 || string(msg[40:43]) != "fq\x00" {
				t.Fatal("invalid delete", msg)
			}
			queue = strings.Replace(codel, "1334", fmt.Sprint(mtu), 1)
		case 36:
			flags := uint16(5) // change only
			if order.Uint32(msg[24:]) == 0x7f010000 {
				flags = 0x605 // exclusive creation over the implicit root
			}
			if len(msg) != 88 || order.Uint16(msg[6:]) != flags || string(msg[40:43]) != "fq\x00" || order.Uint16(msg[44:]) != 44 || order.Uint16(msg[46:]) != 2 {
				t.Fatal("invalid fq", msg)
			}
			for pos, want := range []uint32{10000, 100, 2668, 13340} {
				attr := msg[48+8*pos:]
				if order.Uint16(attr) != 8 || order.Uint16(attr[2:]) != uint16(pos+1) || order.Uint32(attr[4:]) != want {
					t.Fatal("unexpected fq option", attr)
				}
			}
			if order.Uint16(msg[82:]) != 7 {
				t.Fatal("missing maxrate")
			}
			handle := order.Uint32(msg[24:])
			switch order.Uint32(msg[84:]) {
			case 0xffffffff:
				if handle != 0x80510000 {
					t.Fatal("wrong unlimited handle")
				}
				queue = unlimited
			case 30000000:
				queue = strings.Replace(limited, "8051:", fmt.Sprintf("%x:", handle>>16), 1)
			default:
				t.Fatal("wrong maxrate", msg)
			}
		default:
			t.Fatal("unexpected action", msg)
		}
		if fail {
			return context.DeadlineExceeded
		}
		return nil
	}
	ctx := t.Context()
	q, err := network.ReadQueueAt(ctx, a.Run, "vpns0", root)
	if err != nil || !q.Tunnel || q.Identity == "" || q.Value() != "fq maxrate 240000000" {
		t.Fatal(q, err)
	}
	op := tuning.Operation{Key: "qdisc", Kind: "qdisc", Before: q.Value(), Target: "fq", Scope: tuning.ScopeKey{Device: q.Device, Index: q.Index, Host: "boot", Namespace: "net:[7]", Identity: q.Identity}}
	if _, err = a.Prepare(ctx, op, true); err == nil {
		t.Fatal("persistent tunnel")
	}
	en, err := a.Prepare(ctx, op, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []Phase{Trial, Verify, Undo} {
		if err = a.Execute(ctx, en, phase); err != nil {
			t.Fatal(phase, err)
		}
		if phase == Trial && queue != unlimited {
			t.Fatal(queue)
		}
	}
	if queue != limited {
		t.Fatal("failed to restore original rate")
	}
	t.Run("ExplicitFQMTU", func(t *testing.T) {
		defer func() { mtu, queue = 1334, limited }()
		mtu = 1400
		if err := a.Execute(ctx, en, Trial); !errors.Is(err, ErrDrift) {
			t.Fatal("trial accepted MTU drift", err)
		}
		mtu = 1334
		if err := a.Execute(ctx, en, Trial); err != nil {
			t.Fatal(err)
		}
		mtu = 1400
		queue = strings.Replace(unlimited, "2668", "2800", 1)
		if err := a.Execute(ctx, en, Undo); !errors.Is(err, ErrDrift) {
			t.Fatal("ignored option drift", err)
		}
		queue = unlimited
		if err := a.Execute(ctx, en, Undo); err != nil || queue != limited || en.Queue.MTU != 1334 || en.Desired.MTU != 1334 {
			t.Fatal(queue, err)
		}
	})
	queue = strings.NewReplacer(`"priomap "`, `"priomap"`, `"weights "`, `"weights"`).Replace(limited)
	if actual, err := network.ReadQueueAt(ctx, a.Run, "vpns0", root); err != nil || !actual.Equal(q) {
		t.Fatal(actual, err)
	}
	for _, bad := range []string{strings.Replace(limited, "30000000", "4294967296", 1), strings.Replace(limited, "orphan_mask", "custom", 1), strings.Replace(limited, "589824", "1", 1), strings.Replace(queue, "589824", "1", 1)} {
		queue = bad
		if _, err = network.ReadQueueAt(ctx, a.Run, "vpns0", root); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	queue = codel
	defaultPath := filepath.Join(root, "proc/sys/net/core/default_qdisc")
	if _, err := network.ReadQueueAt(ctx, a.Run, "vpns0", root); err == nil {
		t.Error("missing default_qdisc accepted")
	}
	fixtureFile(t, defaultPath, "fq")
	if _, err := network.ReadQueueAt(ctx, a.Run, "vpns0", root); err == nil {
		t.Error("wrong default_qdisc accepted")
	}
	fixtureFile(t, defaultPath, "fq_codel\n")
	t.Run("LegacyClassDump", func(t *testing.T) {
		var plain string
		var dumpErr error
		run := func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "-j class show dev vpns0":
				return nil, nil
			case "class show dev vpns0":
				return []byte(plain), dumpErr
			}
			return a.Run(ctx, cmd, args...)
		}
		if q, err := network.ReadQueueAt(ctx, run, "vpns0", root); err != nil || string(q.Classes) != "[]" {
			t.Fatal(q, err)
		}
		plain = "class htb 1:1 root\n"
		if _, err := network.ReadQueueAt(ctx, run, "vpns0", root); err == nil {
			t.Fatal("ignored class")
		}
		plainTextRun := func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
			if strings.Join(args, " ") == "-j class show dev vpns0" {
				return []byte("class htb 1:1 root\n"), nil
			}
			return a.Run(ctx, cmd, args...)
		}
		if _, err := network.ReadQueueAt(ctx, plainTextRun, "vpns0", root); err == nil {
			t.Fatal("ignored plain-text class from -j class show")
		}
		plain, dumpErr = "", os.ErrPermission
		if _, err := network.ReadQueueAt(ctx, run, "vpns0", root); !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}
	})
	filters = ""
	if _, err = network.ReadQueueAt(ctx, a.Run, "vpns0", root); err == nil {
		t.Fatal("missing filter evidence accepted")
	}
	filters = "[{}]"
	if _, err = network.ReadQueueAt(ctx, a.Run, "vpns0", root); err == nil {
		t.Fatal("filter ignored")
	}
	filters = "[]"
	op.Before, op.Target = "fq_codel", "fq maxrate 240000000"
	t.Run("AggregateCAKE", func(t *testing.T) {
		const cake = `[{"kind":"cake","handle":"7f01:","root":true,"options":{"bandwidth":300000,"diffserv":"besteffort","flowmode":"flows","nat":false,"wash":false,"ingress":false,"ack-filter":"disabled","split_gso":true,"rtt":200000,"raw":true,"overhead":0,"fwmark":"0"}}]`
		adapter, trial := a, op
		trial.Target = "cake 2400000"
		classes := `[{"class":"cake","handle":"7f01:17e","parent":"7f01:"}]`
		adapter.Run = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
			if queue == cake && strings.Join(args, " ") == "-j class show dev vpns0" {
				return []byte(classes), nil
			}
			return a.Run(ctx, cmd, args...)
		}
		adapter.sendQueue = func(_ context.Context, msg []byte) error {
			order := binary.NativeEndian
			if string(msg[40:45]) != "cake\x00" || order.Uint32(msg[24:]) != 0x7f010000 {
				t.Fatal("wrong root")
			}
			if order.Uint16(msg[4:]) == 37 {
				queue = codel
			} else {
				if order.Uint16(msg[6:]) != 0x605 || order.Uint64(msg[56:]) != 300000 {
					t.Fatal("wrong rate or flags")
				}
				queue = cake
			}
			return nil
		}
		en, err := adapter.Prepare(ctx, trial, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, phase := range []Phase{Trial, Verify, Undo} {
			if err := adapter.Execute(ctx, en, phase); err != nil {
				t.Fatal(phase, err)
			}
			if phase == Verify {
				original := classes
				classes = strings.Replace(original, "cake", "htb", 1)
				if err := adapter.Execute(ctx, en, Undo); err == nil {
					t.Fatal("ignored foreign class")
				}
				classes = original
				queue = strings.Replace(cake, "besteffort", "diffserv3", 1)
				if err := adapter.Execute(ctx, en, Undo); err == nil {
					t.Fatal("removed modified queue")
				}
				queue = strings.Replace(cake, `"raw":true`, `"raw":true,"memlimit":4194304`, 1)
				if err := adapter.Execute(ctx, en, Undo); err == nil {
					t.Fatal("accepted custom CAKE memlimit")
				}
				queue = strings.Replace(cake, `"raw":true`, `"raw":true,"memlimit":8388608`, 1)
				if err := adapter.Execute(ctx, en, Verify); err != nil {
					t.Fatalf("rejected 8MiB CAKE memlimit: %v", err)
				}
				queue = cake
			}
		}
		if queue != codel {
			t.Fatal(queue)
		}
		// iproute2 6.1 (Ubuntu 24.04 / Debian 12) ignores -j for `tc class show`
		// and prints plain text directly whenever active CAKE flows exist.
		classes = "class cake 7f01:17e parent 7f01: \nclass cake 7f01:2a parent 7f01: \n"
		if err := adapter.Execute(ctx, en, Trial); err != nil {
			t.Fatal("trial with plain-text CAKE classes:", err)
		}
		if err := adapter.Execute(ctx, en, Verify); err != nil {
			t.Fatal("verify with plain-text CAKE classes:", err)
		}
		classes = "class htb 7f01:17e parent 7f01:\n"
		if err := adapter.Execute(ctx, en, Verify); err == nil {
			t.Fatal("ignored foreign plain-text class on CAKE")
		}
		classes = "class cake 7f01:17e parent 7f01:\n"
		if err := adapter.Execute(ctx, en, Undo); err != nil {
			t.Fatal("undo with plain-text CAKE classes:", err)
		}
	})
	t.Run("NegotiatedMTU", func(t *testing.T) {
		defer func() { queue, fail = codel, false }()
		initial := strings.Replace(codel, "1334", "1500", 1)
		for _, bad := range []string{
			strings.Replace(codel, "1334", "1400", 1),
			strings.Replace(initial, "4999", "4998", 1),
			strings.Replace(initial, `"ecn":true`, `"ecn":false`, 1),
		} {
			queue = bad
			if _, err := a.Prepare(ctx, op, false); err == nil {
				t.Fatal("accepted", bad)
			}
		}
		queue = initial
		trial, err := a.Prepare(ctx, op, false)
		if err != nil {
			t.Fatal(err)
		}
		before := writes
		if err := a.Execute(ctx, trial, Undo); err != nil || writes != before {
			t.Fatal("untouched root", err)
		}
		queue = codel
		if err := a.Execute(ctx, trial, Trial); !errors.Is(err, ErrDrift) || writes != before {
			t.Fatal("trial accepted quantum drift", err)
		}
		queue = initial
		for _, lostACK := range []bool{false, true} {
			fail = lostACK
			for _, phase := range []Phase{Trial, Undo} {
				err := a.Execute(ctx, trial, phase)
				if lostACK && !errors.Is(err, context.DeadlineExceeded) || !lostACK && err != nil {
					t.Fatal(phase, err)
				}
			}
			before += 2
			if err := a.Execute(ctx, trial, Undo); err != nil || writes != before || queue != codel || trial.Queue.Options["quantum"] != 1500 {
				t.Fatal("recovery", err, queue, writes)
			}
			queue = initial
		}
		fail = false
		if err := a.Execute(ctx, trial, Trial); err != nil {
			t.Fatal(err)
		}
		stale := a
		stale.sendQueue = func(context.Context, []byte) error { queue = initial; return nil }
		if err := stale.Execute(ctx, trial, Undo); !errors.Is(err, ErrDrift) {
			t.Fatal("accepted stale quantum after delete", err)
		}
	})
	queue = codel
	en, err = a.Prepare(ctx, op, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("ImplicitRootDrift", func(t *testing.T) {
		defer func() { mtu, queue = 1334, codel; fixtureFile(t, defaultPath, "fq_codel") }()
		if err := a.Execute(ctx, en, Trial); err != nil {
			t.Fatal(err)
		}
		before := writes
		mtu = 1400
		if err := a.Execute(ctx, en, Verify); !errors.Is(err, ErrDrift) || writes != before {
			t.Fatal("verify ignored MTU change", err)
		}
		installed := queue
		queue = strings.Replace(installed, "2668", "2800", 1)
		if err := a.Execute(ctx, en, Undo); !errors.Is(err, ErrDrift) || writes != before {
			t.Fatal("ignored fq option drift", err)
		}
		queue = installed
		fixtureFile(t, defaultPath, "fq")
		if err := a.Execute(ctx, en, Undo); err == nil || writes != before {
			t.Fatal("deleted despite default change", err)
		}
		fixtureFile(t, defaultPath, "fq_codel")
		if err := a.Execute(ctx, en, Undo); err != nil || writes != before+1 || queue != strings.Replace(codel, "1334", "1400", 1) || en.Queue.MTU != 1334 || en.Desired.MTU != 1334 {
			t.Fatal("failed to restore at current MTU", err, queue)
		}
	})
	for _, scenario := range []string{"LostDeleteACK", "Disconnected"} {
		t.Run(scenario, func(t *testing.T) {
			defer func() { mtu, queue, fail = 1334, codel, false }()
			queue = strings.Replace(codel, "1334", "1500", 1)
			s := testStore(t)
			s.Runtime = fakeRuntime("")
			s.Runtime.Prepare, s.Runtime.Execute = a.Prepare, a.Execute
			p := trialPlan()
			p.Operations[0] = op
			p.Operations[0].Activation, p.Operations[0].Risk = "runtime", "high"
			p.Digest = p.Hash()
			id, err := s.Apply(ctx, p, Options{Authorized: true, AlternateAccess: true, Temporary: true})
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "LostDeleteACK" {
				fail = true
				if err := s.Recover(ctx, id); !errors.Is(err, context.DeadlineExceeded) || queue != codel {
					t.Fatal(err, queue)
				}
				mtu, fail = 1400, false
				queue = strings.Replace(codel, "1334", "1350", 1)
				if err := s.Recover(ctx, id); err == nil {
					t.Fatal("accepted unrecorded quantum")
				}
				queue = codel
			} else {
				gone := a
				links := `[{"ifindex":1,"ifname":"lo"},{"ifindex":3,"ifname":"renamed"}]`
				gone.Run = func(_ context.Context, cmd string, args ...string) ([]byte, error) {
					if cmd == "ip" && strings.Join(args, " ") == "-j link show" {
						return []byte(links), nil
					}
					return nil, os.ErrNotExist
				}
				s.Runtime.Execute = gone.Execute
				if err := s.Recover(ctx, id); err == nil {
					t.Fatal("ignored renamed tunnel")
				}
				links = `[{"ifindex":1,"ifname":"lo"},{"ifindex":5,"ifname":"vpns0"}]`
			}
			before := writes
			if err := s.Recover(ctx, id); err != nil || writes != before {
				t.Fatal(err, writes)
			}
			if active, err := s.Active(); err != nil || active.ID != "" {
				t.Fatal(active, err)
			}
		})
	}
	t.Run("TUNAfterReboot", func(t *testing.T) {
		booted := a
		booted.Boot = true
		booted.Run = func(context.Context, string, ...string) ([]byte, error) { return nil, os.ErrNotExist }
		if err := booted.Execute(ctx, en, Undo); err == nil {
			t.Fatal("ignored same-boot replacement")
		}
		path := filepath.Join(root, "proc/sys/kernel/random/boot_id")
		fixtureFile(t, path, "new-boot")
		defer fixtureFile(t, path, "boot")
		if err := booted.Execute(ctx, en, Undo); err != nil {
			t.Fatal(err)
		}
	})

	fail = true
	if err = a.Execute(ctx, en, Trial); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	fail = false
	if err = a.Execute(ctx, en, Undo); err != nil || queue != codel {
		t.Fatal(queue, err)
	}
	if err = a.Execute(ctx, en, Trial); err != nil {
		t.Fatal(err)
	}
	before := writes
	if err = os.Rename(dev, dev+"-old"); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, filepath.Join(dev, "ifindex"), "3")
	if err = a.Execute(ctx, en, Undo); err == nil || writes != before {
		t.Fatal("touched replacement", err)
	}
}

func TestTunnelQueueExcludedFromBootBaseline(t *testing.T) {
	s := testStore(t)
	if err := s.baseline([]tuning.Operation{{Kind: "qdisc", Key: "qdisc", Scope: tuning.ScopeKey{Identity: "boot/net:[7]/501"}}, {Kind: "sysctl", Key: "net.core.rmem_max"}}); err != nil {
		t.Fatal(err)
	}
	b, err := s.LoadSnapshot("baseline")
	if err != nil || len(b.Operations) != 1 || b.Operations[0].Kind != "sysctl" {
		t.Fatal(b, err)
	}
}
