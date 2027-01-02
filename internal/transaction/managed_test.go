package transaction

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

const requestID = "35af2695-7125-4506-87c9-353b94a22f06"
const otherRequest = "35af2695-7125-4506-87c9-353b94a22f07"

func managedPlan() (tuning.Plan, Options) {
	p := trialPlan()
	p.Intent = tuning.Intent{Module: "ocserv", ApplyRecommended: true}
	p.Operations[0].Scope = tuning.ScopeKey{Service: "ocserv.service", Config: "/ocserv.conf"}
	p.Operations[0].Control = &ocserv.Control{PID: 123, StartTicks: 456, Config: "/ocserv.conf", Resolved: "/ocserv.conf"}
	p.Digest = p.Hash()
	return p, Options{RequestID: requestID, ApprovalDigest: p.ApprovalDigest("occtl"), ReloadVia: "occtl", Timeout: 120 * time.Second, Authorized: true, AlternateAccess: true}
}

func checkReceipt(t *testing.T, s *Store, id ID, state State) {
	t.Helper()
	r, err := s.Status(id)
	if err != nil || r.State != state {
		t.Fatal(r, err)
	}
	path := filepath.Join(s.Root+"-receipts", requestID+".json")
	img, err := Capture(path)
	var receipt Receipt
	var fields map[string]json.RawMessage
	if err != nil || img.Mode.Perm() != 0640 || json.Unmarshal(img.Data, &fields) != nil || len(fields) != 6 || json.Unmarshal(img.Data, &receipt) != nil || receipt != r.receipt() || receipt.Owner != "ocservpilot" {
		t.Fatal(string(img.Data), err)
	}
}

func TestManagedUncertainTimer(t *testing.T) {
	for generation, state := range map[uint64]State{2: Verifying, 3: AwaitingConfirm, 4: Committing} {
		t.Run(string(state), func(t *testing.T) {
			s := testStore(t)
			ctx := t.Context()
			path := filepath.Join(s.Root, "value")
			fixtureFile(t, path, "90")
			s.Runtime = fakeRuntime(path)
			timers := map[uint64]bool{}
			s.Runtime.Arm = func(_ context.Context, _ string, g uint64, _ time.Duration) error {
				timers[g] = true
				return nil
			}
			s.Runtime.Disarm = func(_ context.Context, _ string, g uint64) error {
				delete(timers, g)
				return nil
			}
			failures := 0
			s.syncStateDir = func(dir string) error {
				r, err := s.Status(ID(filepath.Base(dir)))
				if err != nil {
					t.Fatal(err)
				}
				if r.Generation == generation && failures < 2 {
					failures++
					return syscall.EIO
				}
				return syncDir(dir)
			}
			p, o := managedPlan()
			id, err := s.Apply(ctx, p, o)
			if generation == 4 && err == nil {
				err = s.ConfirmRequest(ctx, id, requestID)
			}
			if !errors.Is(err, ErrUncertain) || !errors.Is(err, syscall.EIO) || failures != 2 {
				t.Fatal(failures, err)
			}
			r, err := s.Status(id)
			if err != nil || r.State != RollingBack || r.Generation != generation {
				t.Fatal(r, err)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "30" {
				t.Fatal(string(b), err)
			}
			// Advance the deadline and deliver only timers still registered.
			r.Deadline = 1
			if err := s.put(r); err != nil {
				t.Fatal(err)
			}
			for g := generation - 1; g <= generation; g++ {
				if timers[g] {
					if err := s.Timeout(ctx, id, g); err != nil {
						t.Fatal(err)
					}
				}
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "90" {
				t.Fatal(string(b), timers, err)
			}
			checkReceipt(t, s, id, RolledBack)
		})
	}
}

func TestManagedUncertainCommit(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	path := filepath.Join(s.Root, "value")
	fixtureFile(t, path, "90")
	s.Runtime = fakeRuntime(path)
	p, o := managedPlan()
	id, err := s.Apply(ctx, p, o)
	if err != nil {
		t.Fatal(err)
	}
	s.syncStateDir = func(dir string) error {
		r, err := s.Status(id)
		if err != nil {
			t.Fatal(err)
		}
		if r.State == Committed {
			return syscall.EIO
		}
		return syncDir(dir)
	}
	err = s.ConfirmRequest(ctx, id, requestID)
	if !errors.Is(err, ErrUncertain) || !errors.Is(err, syscall.EIO) || errors.Is(err, ErrReverted) || errors.Is(err, ErrPartial) {
		t.Fatal(err)
	}
	s.syncStateDir = syncDir
	if err := s.Recover(ctx, id); err != nil {
		t.Fatal(err)
	}
	checkReceipt(t, s, id, Committed)
	if b, err := os.ReadFile(path); err != nil || string(b) != "30" {
		t.Fatal(string(b), err)
	}
}

func TestManagedTerminalCrash(t *testing.T) {
	ctx := t.Context()
	if root := os.Getenv("TUNER_TERMINAL_CRASH"); root != "" {
		s, err := Open(root)
		if err != nil {
			t.Fatal(err)
		}
		s.Runtime = fakeRuntime(filepath.Join(root, "value"))
		p, o := managedPlan()
		id, err := s.Apply(ctx, p, o)
		if err != nil {
			t.Fatal(err)
		}
		want := State(os.Getenv("TUNER_TERMINAL_STATE"))
		s.syncStateDir = func(dir string) error {
			if err := syncDir(dir); err != nil {
				return err
			}
			r, err := s.Status(id)
			if err == nil && r.State == want {
				os.Exit(42)
			}
			return err
		}
		if want == Committed {
			err = s.ConfirmRequest(ctx, id, requestID)
		} else {
			err = s.RecoverRequest(ctx, id, requestID, false)
		}
		t.Fatal("did not stop after state sync", err)
	}
	for _, state := range []State{Committed, RolledBack} {
		for _, entry := range []string{"boot", "timer", "manual"} {
			t.Run(string(state)+"/"+entry, func(t *testing.T) {
				root := testStore(t).Root
				path := filepath.Join(root, "value")
				fixtureFile(t, path, "90")
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedTerminalCrash$")
				cmd.Env = append(os.Environ(), "TUNER_TERMINAL_CRASH="+root, "TUNER_TERMINAL_STATE="+string(state))
				if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState.ExitCode() != 42 {
					t.Fatal(string(out), err)
				}
				s, err := Open(root)
				if err != nil {
					t.Fatal(err)
				}
				s.Runtime = &Runtime{Execute: func(context.Context, Entry, Phase) error {
					t.Fatal("terminal replay touched a resource")
					return nil
				}}
				r, err := s.FindRequest(requestID, "")
				if err != nil || r.State != state {
					t.Fatal(r, err)
				}
				history := filepath.Join(root, "history", string(r.ID)+".json")
				if x, err := s.LoadSnapshot(r.ID); err != nil || !x.Protected {
					t.Fatal(x, err)
				}
				if _, err := os.Stat(history); !os.IsNotExist(err) {
					t.Fatal(err)
				}
				switch entry {
				case "boot":
					err = s.Republish()
				case "timer":
					err = s.Timeout(ctx, r.ID, r.Generation)
				case "manual":
					err = s.Recover(ctx, r.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
				checkReceipt(t, s, r.ID, state)
				if x, err := s.LoadSnapshot(r.ID); err != nil || x.Protected {
					t.Fatal(x, err)
				}
				var saved Status
				if err := load(history, &saved); err != nil || saved.State != state || saved.ID != r.ID {
					t.Fatal(saved, err)
				}
				old, err := os.Stat(history)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Republish(); err != nil {
					t.Fatal(err)
				}
				if now, err := os.Stat(history); err != nil || !os.SameFile(old, now) || old.ModTime() != now.ModTime() {
					t.Fatal("history refreshed", err)
				}
				if err := s.Prune(time.Now().AddDate(0, 0, 100)); err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(s.Republish(), s.Timeout(ctx, r.ID, r.Generation)); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(history); !os.IsNotExist(err) {
					t.Fatal("pruned history recreated", err)
				}
			})
		}
	}
}

func TestManagedCrash(t *testing.T) {
	p, o := managedPlan()
	ctx := t.Context()
	if root := os.Getenv("TUNER_MANAGED_CRASH"); root != "" {
		s, err := Open(root)
		if err != nil {
			t.Fatal(err)
		}
		s.Runtime = fakeRuntime(filepath.Join(root, "value"))
		switch os.Getenv("TUNER_CRASH_PHASE") {
		case "created":
			_, lock, err := s.claim("apply", o)
			if err != nil || lock == nil {
				t.Fatal(err)
			}
			os.Exit(42)
		case "preparing":
			s.Runtime.Check = func(context.Context, tuning.Plan) (Health, error) { os.Exit(42); return Health{}, nil }
		case "timer":
			s.Runtime.Arm = func(context.Context, string, uint64, time.Duration) error {
				fixtureFile(t, filepath.Join(root, "timer"), "1")
				os.Exit(42)
				return nil
			}
		case "write":
			run := s.Runtime.Execute
			s.Runtime.Execute = func(ctx context.Context, en Entry, phase Phase) error {
				err := run(ctx, en, phase)
				if phase == Trial && err == nil {
					os.Exit(42)
				}
				return err
			}
		}
		id, err := s.Apply(ctx, p, o)
		if err != nil {
			t.Fatal(err)
		}
		if os.Getenv("TUNER_CRASH_PHASE") == "commit" {
			// Block receipt publication after the durable commit.
			fixtureFile(t, root+"-receipts", "unavailable")
			if err := s.ConfirmRequest(ctx, id, requestID); !errors.Is(err, ErrIntegrity) {
				t.Fatal("expected publication failure", err)
			}
		}
		os.Exit(42)
	}
	for phase, state := range map[string]State{"created": Created, "preparing": Preparing, "timer": Preparing, "write": Applying, "pending": AwaitingConfirm, "commit": Committed} {
		t.Run(phase, func(t *testing.T) {
			s := testStore(t)
			path := filepath.Join(s.Root, "value")
			fixtureFile(t, path, "90")
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedCrash$")
			cmd.Env = append(os.Environ(), "TUNER_MANAGED_CRASH="+s.Root, "TUNER_CRASH_PHASE="+phase)
			if output, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState.ExitCode() != 42 {
				t.Fatal(string(output), err)
			}
			s.Runtime = fakeRuntime(path)
			r, err := s.FindRequest(requestID, o.ApprovalDigest)
			if err != nil || r.State != state || r.ReloadVia != "occtl" {
				t.Fatal(r, err)
			}
			status, err := s.RequestStatus(r.ID, requestID)
			if err != nil || status.ExecutorActive || status.State != state {
				t.Fatal(status, err)
			}
			if _, err := s.FindRequest(requestID, strings.Repeat("a", 64)); !errors.Is(err, ErrDrift) {
				t.Fatal(err)
			}
			if id, err := s.Apply(ctx, tuning.Plan{}, o); err != nil || id != r.ID {
				t.Fatal(id, err)
			}
			if r.Generation == 0 {
				if err := s.RecoverRequest(ctx, r.ID, requestID, false); !errors.Is(err, ErrBusy) {
					t.Fatal(err)
				}
				if err := s.RecoverRequest(ctx, r.ID, requestID, true); err != nil {
					t.Fatal(err)
				}
				status, err = s.RequestStatus(r.ID, requestID)
				if err != nil || !status.NotExecuted {
					t.Fatal(status, err)
				}
				if phase == "timer" {
					if x, err := s.LoadSnapshot(r.ID); err != nil || x.Protected {
						t.Fatal(x, err)
					}
					if err := s.Timeout(ctx, r.ID, 1); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				if data, err := os.ReadFile(path); err != nil || string(data) != "30" {
					t.Fatal(string(data), err)
				}
				if err := s.RecoverRequest(ctx, r.ID, requestID, true); !errors.Is(err, ErrBusy) {
					t.Fatal(err)
				}
				if state == Committed {
					if err := os.Remove(s.Root + "-receipts"); err != nil {
						t.Fatal(err)
					}
					if err := s.Republish(); err != nil {
						t.Fatal(err)
					}
				} else if err := s.Recover(ctx, r.ID); err != nil {
					t.Fatal(err)
				}
			}
			want, value := RolledBack, "90"
			if state == Committed {
				want, value = Committed, "30"
			}
			checkReceipt(t, s, r.ID, want)
			if err := s.Prune(time.Now().AddDate(0, 0, 100)); err != nil {
				t.Fatal(err)
			}
			if id, err := s.Apply(ctx, p, o); err != nil || id != r.ID {
				t.Fatal(id, err)
			}
			if rows, err := s.History(); err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != value {
				t.Fatal(string(data), err)
			}
		})
	}
}

func TestManagedUnarmedEvidence(t *testing.T) {
	s := testStore(t)
	p, o := managedPlan()
	s.Runtime = fakeRuntime("")
	id, lock, err := s.claim("apply", o)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := s.RequestStatus(id, requestID); err != nil || !r.ExecutorActive || r.State != Created {
		t.Fatal(r, err)
	}
	if err := s.RecoverRequest(t.Context(), id, requestID, true); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if other, exec, err := s.claim("apply", o); err != nil || other != id || exec != nil {
		t.Fatal(other, exec, err)
	}
	if err := s.Prepare(id, p); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(id, Entry{Stage: "prepared", Operation: p.Operations[0]}); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if err := s.RecoverRequest(t.Context(), id, requestID, true); !errors.Is(err, ErrIntegrity) {
		t.Fatal(err)
	}
	checkReceipt(t, s, id, RecoveryRequired)
	if _, err := s.Claim("apply"); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}

func TestManagedRepairReceipt(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	p, o := managedPlan()
	path := filepath.Join(s.Root, "value")
	fixtureFile(t, path, "90")
	s.Runtime = fakeRuntime(path)
	id, err := s.Apply(ctx, p, o)
	if err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, path, "75")
	if err := s.RecoverRequest(ctx, id, requestID, false); !errors.Is(err, ErrPartial) {
		t.Fatal(err)
	}
	if err := errors.Join(s.Republish(), s.Timeout(ctx, id, 3)); err != nil {
		t.Fatal(err)
	}
	if x, err := s.LoadSnapshot(id); err != nil || !x.Protected {
		t.Fatal(x, err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, "history", string(id)+".json")); !os.IsNotExist(err) {
		t.Fatal("recovery failure was finalized", err)
	}
	checkReceipt(t, s, id, RecoveryRequired)
	if b, err := os.ReadFile(path); err != nil || string(b) != "75" {
		t.Fatal(string(b), err)
	}
	fixtureFile(t, path, "30")
	if err := s.Recover(ctx, id); err != nil {
		t.Fatal(err)
	}
	checkReceipt(t, s, id, RolledBack)
	if b, err := os.ReadFile(path); err != nil || string(b) != "90" {
		t.Fatal(string(b), err)
	}
}

func TestManagedConcurrentApply(t *testing.T) {
	s := testStore(t)
	p, o := managedPlan()
	path := filepath.Join(s.Root, "value")
	fixtureFile(t, path, "90")
	s.Runtime = fakeRuntime(path)
	start := make(chan struct{})
	type result struct {
		id  ID
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			id, err := s.Apply(t.Context(), p, o)
			results <- result{id, err}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.id == "" || a.id != b.id {
		t.Fatal(a, b)
	}
	if rows, err := s.History(); err != nil || len(rows) != 1 || rows[0].State != AwaitingConfirm {
		t.Fatal(rows, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "30" {
		t.Fatal(string(data), err)
	}
}

func TestManagedOwnership(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	p, o := managedPlan()
	path := filepath.Join(s.Root, "value")
	fixtureFile(t, path, "90")
	s.Runtime = fakeRuntime(path)
	id, err := s.Apply(ctx, p, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmRequest(ctx, id, otherRequest); !errors.Is(err, ErrAuthorization) {
		t.Fatal(err)
	}
	if err := s.RecoverRequest(ctx, id, otherRequest, false); !errors.Is(err, ErrAuthorization) {
		t.Fatal(err)
	}
	if err := s.Extend(ctx, id, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if err := s.ConfirmRequest(ctx, id, requestID); err != nil {
		t.Fatal(err)
	}
	checkReceipt(t, s, id, Committed)
	if err := s.RecoverRequest(ctx, id, requestID, false); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "30" {
		t.Fatal(string(data), err)
	}
	manual, err := s.Claim("apply")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverRequest(ctx, manual, requestID, true); !errors.Is(err, ErrAuthorization) {
		t.Fatal(err)
	}
	if r, err := s.Active(); err != nil || r.ID != manual || r.State != Created {
		t.Fatal(r, err)
	}
}
