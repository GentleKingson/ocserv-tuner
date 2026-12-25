package transaction

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, e := Open(filepath.Join(t.TempDir(), "state"))
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func TestDeadlineRace(t *testing.T) {
	if root := os.Getenv("TUNER_CLAIM_TEST"); root != "" {
		s, e := Open(root)
		if e != nil {
			t.Fatal(e)
		}
		var b [1]byte
		if _, e = os.Stdin.Read(b[:]); e != nil {
			t.Fatal(e)
		}
		_, e = s.Claim("apply")
		if errors.Is(e, ErrBusy) {
			os.Exit(8)
		}
		if e != nil {
			t.Fatal(e)
		}
		return
	}
	s := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r, w, e := os.Pipe()
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	var cmds []*exec.Cmd
	for range 2 {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDeadlineRace$")
		cmd.Env = append(os.Environ(), "TUNER_CLAIM_TEST="+s.Root)
		cmd.Stdin = r
		if e = cmd.Start(); e != nil {
			t.Fatal(e)
		}
		cmds = append(cmds, cmd)
	}
	if _, e = w.Write([]byte("xx")); e != nil {
		t.Fatal(e)
	}
	w.Close()
	wins := 0
	for _, cmd := range cmds {
		if e = cmd.Wait(); e == nil {
			wins++
		} else if cmd.ProcessState.ExitCode() != 8 {
			t.Fatal(e)
		}
	}
	if wins != 1 {
		t.Fatal(wins)
	}
	rec, e := s.Active()
	if e != nil {
		t.Fatal(e)
	}
	for _, state := range []State{Preparing, Armed, Applying, Verifying, AwaitingConfirm} {
		if _, e = s.Transition(rec.ID, Event{To: state, Deadline: 120 * time.Second, Generation: 1}, 0); e != nil {
			t.Fatal(e)
		}
	}
	var wg sync.WaitGroup
	for _, state := range []State{Committing, RollingBack} {
		wg.Go(func() { s.Transition(rec.ID, Event{To: state, Generation: 1}, 120*time.Second) })
	}
	wg.Wait()
	got, e := s.Active()
	if e != nil || got.State != RollingBack {
		t.Fatal(got, e)
	}
	if _, e = s.Transition(rec.ID, Event{To: RolledBack}, 0); e != nil {
		t.Fatal(e)
	}
	id, e := s.Claim("apply")
	if e != nil {
		t.Fatal(e)
	}
	for _, state := range []State{Preparing, Armed, Applying, Verifying, AwaitingConfirm, Committing, Committed} {
		if _, e = s.Transition(id, Event{To: state, Generation: 2, Deadline: time.Minute}, 0); e != nil {
			t.Fatal(e)
		}
	}
	if state, _ := s.Transition(id, Event{To: RollingBack, Generation: 1}, time.Hour); state != Committed {
		t.Fatal(state)
	}
}

func TestMissingJournal(t *testing.T) {
	s := testStore(t)
	id, e := s.Claim("apply")
	if e != nil {
		t.Fatal(e)
	}
	if e = mkdir(filepath.Join(s.dir(id), "journal")); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e = s.Record(id, Entry{Stage: "prepared"}); e != nil {
			t.Fatal(e)
		}
	}
	if e = os.Remove(filepath.Join(s.dir(id), "journal", "00000001.json")); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Entries(id); e == nil {
		t.Fatal("missing prepared journal accepted")
	}
}

func TestTruncatedJournal(t *testing.T) {
	s := testStore(t)
	id, e := s.Claim("apply")
	if e != nil {
		t.Fatal(e)
	}
	if e = mkdir(filepath.Join(s.dir(id), "journal")); e != nil {
		t.Fatal(e)
	}
	if e = s.Record(id, Entry{Stage: "prepared"}); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(filepath.Join(s.dir(id), "journal", "00000001.json")); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Entries(id); e == nil {
		t.Fatal("lost final prepared record")
	}
}

func TestExpiredConfirmation(t *testing.T) {
	s := testStore(t)
	s.Runtime = fakeRuntime(filepath.Join(s.Root, "value"))
	id, e := s.Claim("apply")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Prepare(id, trialPlan()); e != nil {
		t.Fatal(e)
	}
	for _, st := range []State{Preparing, Armed, Applying, Verifying, AwaitingConfirm} {
		if _, e = s.Transition(id, Event{To: st, Deadline: 1, Generation: 1}, 0); e != nil {
			t.Fatal(e)
		}
	}
	if e = s.Extend(t.Context(), id, time.Minute); !errors.Is(e, ErrExpired) {
		t.Fatal(e)
	}
	r, e := s.Status(id)
	if e != nil || r.State != RolledBack {
		t.Fatal(r.State, e)
	}
}
func TestStateLossBlocksClaim(t *testing.T) {
	s := testStore(t)
	id, e := s.Claim("apply")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Prepare(id, trialPlan()); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(filepath.Join(s.dir(id), "state.json")); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Claim("apply"); e == nil {
		t.Fatal("state loss bypassed active writer")
	}
}
