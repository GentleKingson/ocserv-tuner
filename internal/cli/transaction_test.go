package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func TestManagedCLI(t *testing.T) {
	const request = "35af2695-7125-4506-87c9-353b94a22f06"
	const input = "apply --recommended --reload-via occtl --mode stability --download 500Mbps --upload 100Mbps --rtt 160ms --clients 4 --json "
	const preview = input + "--dry-run --module ocserv "
	const write = input + "--module ocserv --yes --alternate-access --rollback-timeout 120s --request-id " + request
	for _, command := range []string{
		preview + "--auto-confirm", preview + "--temporary", preview + "--allow-restart",
		preview + "--module transport --dedicated-host", preview + "--service ocserv@other.service",
		preview + "--replay ../system/testdata/tuning.json", preview + "--set dpd=60",
		input + "--dry-run --module transport", input + "--dry-run --module queue",
		write, write + " --expect-approval invalid", write + " --expect-approval " + strings.Repeat("a", 64) + " --auto-confirm",
		"transaction status --json --request-id 00000000-0000-0000-0000-000000000000",
		"transaction status --request-id " + request, "transaction extend 30s --json --request-id " + request,
		"rollback tx-one --json --request-id " + request, "restore baseline --json --request-id " + request,
		"confirm tx-one --unarmed-only --json --request-id " + request, "recover tx-one --boot --json --request-id " + request,
	} {
		if code, out, stderr := invoke(t, strings.Fields(command)...); code != Invalid {
			t.Fatalf("%s: %d %s %s", command, code, out, stderr)
		}
	}
	s, err := transaction.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	query := []string{"transaction", "status", "--request-id", request, "--json"}
	if code := transactionCode(Transaction(t.Context(), query, s)); code != Missing {
		t.Fatal(code)
	}
	id, err := s.Claim("apply")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "transactions", string(id), "state.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if code := transactionCode(Transaction(t.Context(), query, s)); code != Integrity {
		t.Fatal(code)
	}
}

func TestManagedAbortResult(t *testing.T) {
	const request = "35af2695-7125-4506-87c9-353b94a22f06"
	ctx := t.Context()
	p := tuning.Plan{Schema: 1, Tool: report.Version, Rules: 1, BootID: transaction.BootID(),
		Intent: tuning.Intent{Module: "ocserv", ApplyRecommended: true},
		Operations: []tuning.Operation{{Kind: "ocserv", Key: "dpd", Before: "90", Target: "30", Activation: "reload", Risk: "medium",
			Scope: tuning.ScopeKey{Service: "ocserv.service", Config: "/ocserv.conf"}, Control: &ocserv.Control{Config: "/ocserv.conf"}}}}
	p.Digest = p.Hash()
	o := transaction.Options{RequestID: request, ReloadVia: "occtl", ApprovalDigest: p.ApprovalDigest("occtl"),
		Authorized: true, AlternateAccess: true, Timeout: 120 * time.Second}
	armErr, stopErr := errors.New("arm failed"), errors.New("stop failed")
	for fault, want := range map[string]int{"none": Reverted, "receipt": Integrity, "cleanup": Failure, "conflict": Partial} {
		t.Run(fault, func(t *testing.T) {
			s, err := transaction.Open(filepath.Join(t.TempDir(), "store"))
			if err != nil {
				t.Fatal(err)
			}
			var confirm []string
			undos := 0
			s.Runtime = &transaction.Runtime{
				Arm: func(_ context.Context, _ string, gen uint64, _ time.Duration) error {
					if gen == 4 {
						return armErr
					}
					return nil
				},
				Disarm: func(_ context.Context, _ string, gen uint64) error {
					if gen == 3 && fault == "cleanup" {
						return stopErr
					}
					return nil
				},
				Check: func(context.Context, tuning.Plan) (transaction.Health, error) { return transaction.Health{}, nil },
				Prepare: func(context.Context, tuning.Operation, bool) (transaction.Entry, error) {
					return transaction.Entry{}, nil
				},
				Execute: func(_ context.Context, _ transaction.Entry, phase transaction.Phase) error {
					if phase == transaction.Undo {
						undos++
						if code := transactionCode(Transaction(ctx, confirm, s)); code != Busy {
							t.Fatal("competing confirm", code)
						}
						if fault == "conflict" {
							return transaction.ErrDrift
						}
					}
					return nil
				},
			}
			id, err := s.Apply(ctx, p, o)
			if err != nil {
				t.Fatal(err)
			}
			dir := s.Root + "-receipts"
			if fault == "receipt" {
				if err := os.WriteFile(dir, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			confirm = []string{"confirm", string(id), "--json", "--request-id", request}
			env, err := Transaction(ctx, confirm, s)
			if code := transactionCode(env, err); code != want || !errors.Is(err, armErr) || undos != 1 {
				t.Errorf("got %d want %d, undos=%d: %v", code, want, undos, err)
			}
			state := env.Data.(transaction.RequestStatus).State
			if fault == "conflict" {
				if state != transaction.RecoveryRequired || !errors.Is(err, transaction.ErrDrift) {
					t.Fatal(state, err)
				}
				checkConflict := func(want int) {
					t.Helper()
					for _, args := range [][]string{
						confirm, {"recover", string(id), "--json", "--request-id", request},
						{"confirm", string(id)}, {"recover", string(id)},
					} {
						env, err := Transaction(ctx, args, s)
						if code := transactionCode(env, err); code != want || want == Busy && !errors.Is(err, transaction.ErrBusy) {
							t.Errorf("%v: got %d want %d: %v", args, code, want, err)
						}
					}
					env, err := Transaction(ctx, []string{"transaction", "status", "--json", "--request-id", request}, s)
					if err != nil || env.Data.(transaction.RequestStatus).State != transaction.RecoveryRequired {
						t.Fatal(env, err)
					}
				}
				checkConflict(Partial)
				// A local repair owns the executor but has not yet changed state.
				lock, err := os.Open(filepath.Join(s.Root, "transactions", string(id), "executor.lock"))
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Fatal(err)
				}
				checkConflict(Busy)
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
					t.Fatal(err)
				}
				checkConflict(Partial)
				if undos != 3 {
					t.Fatal("only unlocked local recovery may retry undo", undos)
				}
				return
			}
			if state != transaction.RolledBack || fault == "cleanup" && !errors.Is(err, stopErr) {
				t.Fatal(state, err)
			}
			if fault == "receipt" {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				if code := transactionCode(Transaction(ctx, []string{"recover", string(id)}, s)); code != OK || undos != 1 {
					t.Fatal(code, undos)
				}
				if b, err := os.ReadFile(filepath.Join(dir, request+".json")); err != nil || !bytes.Contains(b, []byte(`"state":"ROLLED_BACK"`)) {
					t.Fatal(string(b), err)
				}
			}
		})
	}
}

func TestWriteCommands(t *testing.T) {
	ctx := t.Context()
	s, e := transaction.Open(filepath.Join(t.TempDir(), "store"))
	if e != nil {
		t.Fatal(e)
	}
	changed := false
	failed := false
	s.Runtime = &transaction.Runtime{Arm: func(context.Context, string, uint64, time.Duration) error { return nil }, Disarm: func(context.Context, string, uint64) error { return nil }, Check: func(context.Context, tuning.Plan) (transaction.Health, error) { return transaction.Health{}, nil }, Prepare: func(context.Context, tuning.Operation, bool) (transaction.Entry, error) {
		return transaction.Entry{}, nil
	}, Execute: func(_ context.Context, _ transaction.Entry, phase transaction.Phase) error {
		if phase == transaction.Undo && failed {
			return transaction.ErrDrift
		}
		if phase == transaction.Trial {
			changed = true
		}
		if phase == transaction.Undo {
			changed = false
		}
		return nil
	}}
	p := tuning.Plan{Schema: 1, Tool: report.Version, Rules: 1, BootID: transaction.BootID()}
	o := transaction.Options{Authorized: true, Temporary: true}
	if id, e := s.Apply(ctx, p, o); e != nil || id != "" {
		t.Fatal(id, e)
	}
	p.Operations = []tuning.Operation{{Kind: "ocserv", Key: "dpd", Before: "90", Target: "30", Activation: "reload", Risk: "medium"}}
	p.Digest = p.Hash()
	if _, e = s.Apply(ctx, p, o); !errors.Is(e, transaction.ErrAuthorization) || changed {
		t.Fatal(e)
	}
	o.AlternateAccess = true
	env, e := startPlan(ctx, s, p, o)
	if e != nil || transactionCode(env, e) != 16 || !changed {
		t.Fatal(env, e)
	}
	if _, e = Transaction(ctx, []string{"confirm"}, s); e == nil {
		t.Fatal("trial committed")
	}
	failed = true
	env, e = Transaction(ctx, []string{"rollback"}, s)
	if transactionCode(env, e) != 10 {
		t.Fatal(env, e)
	}
	failed = false
	if _, e = Transaction(ctx, []string{"recover"}, s); e != nil || changed {
		t.Fatal(e)
	}
	if _, e = Transaction(ctx, []string{"transaction", "status"}, s); e != nil {
		t.Fatal(e)
	}
	if _, e = Transaction(ctx, []string{"transaction", "extend", "30s"}, s); e == nil {
		t.Fatal("extend without active transaction")
	}
}

func TestTrailingFlags(t *testing.T) {
	ctx := t.Context()
	s, e := transaction.Open(filepath.Join(t.TempDir(), "store"))
	if e != nil {
		t.Fatal(e)
	}
	s.Runtime = &transaction.Runtime{
		Arm:    func(context.Context, string, uint64, time.Duration) error { return nil },
		Disarm: func(context.Context, string, uint64) error { return nil },
		Check:  func(context.Context, tuning.Plan) (transaction.Health, error) { return transaction.Health{}, nil },
		Prepare: func(context.Context, tuning.Operation, bool) (transaction.Entry, error) {
			return transaction.Entry{}, nil
		},
		Execute: func(context.Context, transaction.Entry, transaction.Phase) error { return nil },
	}
	p := tuning.Plan{
		Schema:     1,
		Tool:       report.Version,
		Rules:      1,
		BootID:     transaction.BootID(),
		Operations: []tuning.Operation{{Kind: "ocserv", Key: "dpd", Before: "90", Target: "30", Activation: "reload", Risk: "medium"}},
	}
	p.Digest = p.Hash()
	env, e := startPlan(ctx, s, p, transaction.Options{Authorized: true, AlternateAccess: true, Temporary: true})
	if e != nil {
		t.Fatal(e)
	}
	id := string(env.Data.(transaction.Status).ID)

	// Trailing flags on Transaction helper work after positional subcommands/IDs.
	if env, e = Transaction(ctx, []string{"transaction", "extend", "30s", "--rollback-timeout", "60s"}, s); e != nil || env.Data.(transaction.Status).Generation != 4 {
		t.Fatalf("trailing flag on transaction extend failed: env=%+v err=%v", env, e)
	}
	if _, e = Transaction(ctx, []string{"confirm", id, "--yes"}, s); !errors.Is(e, transaction.ErrBusy) {
		t.Fatalf("expected ErrBusy for temporary confirm with trailing flag, got %v", e)
	}
	if env, e = Transaction(ctx, []string{"rollback", id, "--yes"}, s); e != nil || env.Data.(transaction.Status).State != transaction.RolledBack {
		t.Fatalf("trailing flag on rollback failed: env=%+v err=%v", env, e)
	}
	active, err := s.Claim("apply")
	if err != nil {
		t.Fatal(err)
	}
	if env, e = Transaction(ctx, []string{"recover", id, "--json"}, s); e != nil || env.Data.(transaction.Status).State != transaction.RolledBack {
		t.Fatal(env, e)
	}
	if got, err := s.Active(); err != nil || got.ID != active || got.State != transaction.Created {
		t.Fatal(got, err)
	}

	// Trailing --json / --lang / --help through Run for positional transaction commands.
	for _, args := range [][]string{
		{"transaction", "status", "--help", "--json"},
		{"confirm", id, "--help", "--json"},
		{"rollback", id, "--help", "--json"},
		{"snapshot", "show", "snap-1", "--help", "--json"},
		{"--lang", "zh-CN", "transaction", "extend", "30s", "--help", "--json"},
	} {
		code, out, errOut := invoke(t, args...)
		if code != OK || errOut != "" || !strings.Contains(out, `"status":"success"`) {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errOut)
		}
	}

	// Unknown trailing flag fails as Invalid with JSON envelope.
	if code, out, _ := invoke(t, "transaction", "status", "--bogus", "--json"); code != Invalid || !strings.Contains(out, `"status":"error"`) {
		t.Fatalf("unknown trailing flag: code=%d out=%q", code, out)
	}

	// POSIX -- stops flag parsing so a following flag stays positional.
	if _, e = Transaction(ctx, []string{"transaction", "status", "--", "--yes"}, s); !errors.Is(e, errArgs) {
		t.Fatalf("expected errArgs after -- terminator, got %v", e)
	}
	if code, _, _ := invoke(t, "version", "--", "--json"); code != Invalid {
		t.Fatalf("expected Invalid for positional --json after --, got %d", code)
	}

	// Non-root Run with trailing --json reaches permission check rather than failing flag parsing.
	if os.Geteuid() != 0 {
		for _, args := range [][]string{
			{"transaction", "status", "--json"},
			{"transaction", "extend", "30s", "--json"},
			{"confirm", id, "--json"},
			{"rollback", id, "--json"},
			{"snapshot", "list", "--json"},
			{"restore", "baseline", "--yes", "--alternate-access", "--json"},
		} {
			code, out, _ := invoke(t, args...)
			if code != Denied || !strings.Contains(out, `"status":"error"`) {
				t.Fatalf("%v: expected Denied JSON envelope, got code=%d out=%q", args, code, out)
			}
		}
	}
}

func TestLiveBudgetSignals(t *testing.T) {
	s := system.Snapshot{Deltas: map[string]system.Measurement[uint64]{}}
	s.Gauges = map[string]system.Measurement[uint64]{}
	for k, v := range map[string]uint64{"cpu.steal": 0, "cpu.idle": 30, "cpu.total": 100} {
		s.Deltas[k] = system.Valid("test", v)
	}
	budgetSignals(&s, "some avg10=0.00 avg60=0.00 avg300=0.00 total=100", tuning.Intent{Dedicated: true})
	if s.Gauges["cpu_safe"].Value != 1 || s.Gauges["memory_safe"].Value != 1 || s.Gauges["impact_known"].Value != 1 {
		t.Fatal(s.Gauges)
	}
}

func TestRecoveryFlags(t *testing.T) {
	for _, a := range [][]string{{"recover", "--check=true", "--json"}, {"--json", "recover", "--check"}, {"recover", "--check=false"}} {
		var b bytes.Buffer
		code := Run(t.Context(), append(a, "--tuner-config", "/missing/preferences"), nil, &b, &b)
		if a[len(a)-1] == "--check=false" {
			if code != Invalid {
				t.Fatal(code)
			}
		} else if code == Invalid || strings.Contains(b.String(), "preferences") {
			t.Fatal(code, b.String())
		}
	}
}

func TestNoRecoveryMutationOnBadArgs(t *testing.T) {
	s, e := transaction.Open(filepath.Join(t.TempDir(), "store"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = Transaction(t.Context(), []string{"recover", "--generation", "5"}, s); e == nil {
		t.Fatal("missing timer id")
	}
}

func TestPendingObservation(t *testing.T) {
	root := t.TempDir()
	if warning := transactionWarning(root); warning != "" {
		t.Fatal(warning)
	}
	if _, e := os.Stat(filepath.Join(root, "var")); !os.IsNotExist(e) {
		t.Fatal("read created state")
	}
	path := filepath.Join(root, "var/lib/ocserv-tuner")
	if e := os.MkdirAll(path, 0700); e != nil {
		t.Fatal(e)
	}
	s, e := transaction.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	id, e := s.Claim("trial")
	if e != nil {
		t.Fatal(e)
	}
	if warning := transactionWarning(root); !strings.Contains(warning, string(id)) {
		t.Fatal(warning)
	}
}
