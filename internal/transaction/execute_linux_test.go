package transaction

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestManagedAbortLock(t *testing.T) {
	for _, stage := range []string{"apply", "confirm", "expired-confirm"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			path := filepath.Join(s.Root, "value")
			fixtureFile(t, path, "90")
			s.Runtime = fakeRuntime(path)
			// Detect even a close followed by immediate reacquisition. Racing
			// two goroutines alone can miss that gap on a quiet machine.
			fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
			if err != nil {
				t.Fatal(err)
			}
			defer syscall.Close(fd)
			var failed ID
			cause := errors.New("arm failed")
			s.Runtime.Arm = func(_ context.Context, tx string, gen uint64, _ time.Duration) error {
				if stage == "apply" && gen != 3 || stage != "apply" && gen != 4 {
					return nil
				}
				failed = ID(tx)
				if stage == "expired-confirm" {
					r, err := s.Status(failed)
					if err != nil {
						t.Fatal(err)
					}
					r.Deadline = 1
					if err := s.put(r); err != nil {
						t.Fatal(err)
					}
					if err := s.Timeout(ctx, failed, 3); !errors.Is(err, ErrBusy) {
						t.Fatal(err)
					}
					cause = ErrExpired
				}
				if _, err := syscall.InotifyAddWatch(fd, filepath.Join(s.dir(failed), "executor.lock"), syscall.IN_CLOSE_WRITE); err != nil {
					t.Fatal(err)
				}
				if stage == "expired-confirm" {
					return nil
				}
				return cause
			}
			execute := s.Runtime.Execute
			undos := 0
			s.Runtime.Execute = func(ctx context.Context, en Entry, phase Phase) error {
				if phase == Undo {
					undos++
					var events [4096]byte
					if n, err := syscall.Read(fd, events[:]); !errors.Is(err, syscall.EAGAIN) {
						t.Errorf("executor closed before undo: %d bytes, %v", n, err)
					}
					if err := s.ConfirmRequest(ctx, failed, requestID); !errors.Is(err, ErrBusy) {
						t.Fatal(err)
					}
					if err := s.Recover(ctx, failed); !errors.Is(err, ErrBusy) {
						t.Fatal(err)
					}
				}
				return execute(ctx, en, phase)
			}
			p, o := managedPlan()
			id, err := s.Apply(ctx, p, o)
			if stage != "apply" && err == nil {
				err = s.ConfirmRequest(ctx, id, requestID)
			}
			if !errors.Is(err, cause) || !errors.Is(err, ErrReverted) || errors.Is(err, ErrPartial) || undos != 1 {
				t.Fatal(err, undos)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "90" {
				t.Fatal(string(b), err)
			}
			checkReceipt(t, s, id, RolledBack)
		})
	}
}
