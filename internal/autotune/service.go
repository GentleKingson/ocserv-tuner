package autotune

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

const stateFile = "/run/ocserv-tuner/autotune.json"

func Current() (Status, error) {
	var st Status
	raw, err := system.Read(stateFile)
	if err != nil {
		return st, err
	}
	if err = json.Unmarshal([]byte(raw), &st, json.RejectUnknownMembers(true)); err != nil {
		return Status{}, err
	}
	if age := time.Since(st.At); age < 0 || age > 15*time.Second || !system.Unit(st.Service) || st.ReadOnly {
		return Status{}, errors.New("invalid or stale autotune status")
	}
	return st, nil
}

func publish(st Status) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if len(b) > 4<<20 {
		return errors.New("autotune status too large")
	}
	f, err := os.CreateTemp(filepath.Dir(stateFile), ".autotune-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), stateFile)
}

func clearStatus() error {
	err := os.Remove(stateFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func Recover(ctx context.Context) error {
	store, err := transaction.Open(transaction.DefaultRoot)
	if err != nil {
		return err
	}
	if err = store.RecoverAuto(ctx); err != nil {
		return err
	}
	return clearStatus()
}

// Observe returns one read-only snapshot after the requested number of intervals.
func Observe(ctx context.Context, service, socket string, intervals int) (Status, error) {
	var e engine
	defer e.udp.stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for i := 0; ; i++ {
		rows, err := e.collect(ctx, service, socket)
		if err != nil {
			return Status{}, err
		}
		at := time.Now()
		views, _ := e.step(at, rows, true)
		if i >= intervals || len(rows) == 0 {
			return Status{At: at, Service: service, ReadOnly: true, Sessions: views, Resources: e.resources, CollectUS: at.Sub(e.started).Microseconds()}, nil
		}
		select {
		case <-ctx.Done():
			return Status{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func Run(ctx context.Context, service, socket string) (err error) {
	return run(ctx, service, socket, false)
}

func RunPrepareOnly(ctx context.Context, service, socket string) error {
	return run(ctx, service, socket, true)
}

func run(ctx context.Context, service, socket string, prepareOnly bool) (err error) {
	group, err := system.Read("/proc/self/cgroup")
	if err != nil || group != "0::/system.slice/ocserv-tuner-autotune.service" || os.Getenv("WATCHDOG_USEC") != "15000000" || os.Getenv("NOTIFY_SOCKET") == "" {
		return errors.New("start the supervised ocserv-tuner-autotune.service unit")
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: os.Getenv("NOTIFY_SOCKET"), Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	store, err := transaction.Open(transaction.DefaultRoot)
	if err != nil {
		return err
	}
	w, err := store.BeginAuto(ctx)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		err = errors.Join(err, clearStatus(), w.Close(cleanup))
	}()
	// Only the exclusive writer can remove a socket left by a killed writer.
	if err := os.Remove(hookSocket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: hookSocket, Net: "unixpacket"})
	if err != nil {
		return err
	}
	defer listener.Close()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	var e engine
	defer e.udp.stop()
	ready := false
	const maxCollectFailures = 3
	collectFailures := 0
	for {
		next := time.Now().Add(time.Second)
		e.prepared, err = w.Prepared()
		if err != nil {
			return err
		}
		rows, err := e.collect(ctx, service, socket)
		// SIGTERM may interrupt a read-only helper such as ss. Discard the
		// incomplete sample; the deferred restore still reports any failure.
		if ctx.Err() == context.Canceled {
			return nil
		}
		if err != nil {
			collectFailures++
			fmt.Fprintf(os.Stderr, "autotune collect warning (%d/%d): %v\n", collectFailures, maxCollectFailures, err)
			if collectFailures >= maxCollectFailures {
				return err
			}
			if ready {
				if _, werr := conn.Write([]byte("WATCHDOG=1")); werr != nil {
					return werr
				}
			}
		} else {
			collectFailures = 0
			at := time.Now()
			views, targets := e.step(at, rows, prepareOnly)
			// Finish an in-flight queue transaction before restoring on stop.
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			err = w.SyncWithLive(writeCtx, targets, e.live)
			cancel()
			if err != nil {
				return err
			}
			if err = publish(Status{At: at, Service: service, Sessions: views, Resources: e.resources, CollectUS: at.Sub(e.started).Microseconds(), AppliedAt: time.Now()}); err != nil {
				return err
			}
			msg := "WATCHDOG=1"
			if !ready {
				msg = "READY=1\nWATCHDOG=1"
				ready = true
			}
			if _, err = conn.Write([]byte(msg)); err != nil {
				return err
			}
		}
		// Serialize admission with journal updates. Never process a queued
		// request after the connecting script has already returned.
		if err := listener.SetDeadline(next); err != nil && ctx.Err() == nil {
			return err
		}
		for time.Now().Before(next) && ctx.Err() == nil {
			client, err := listener.AcceptUnix()
			if errors.Is(err, os.ErrDeadlineExceeded) || ctx.Err() != nil {
				if client != nil {
					client.Close()
				}
				break
			}
			if err != nil {
				return err
			}
			if err := e.admit(ctx, client, service, w); err != nil {
				fmt.Fprintln(os.Stderr, "autotune prepare skipped:", err)
			}
			client.Close()
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}
