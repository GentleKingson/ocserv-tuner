package cli

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type CollectOptions struct {
	Root, Config, Service, Module, Check, Replay string
	Quick                                        bool
	Watch                                        time.Duration
	Wait                                         func(context.Context, time.Duration) error
}

func wait(ctx context.Context, window time.Duration) error {
	timer := time.NewTimer(window)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func Collect(ctx context.Context, o CollectOptions) (system.Snapshot, error) {
	if o.Root == "" {
		o.Root = "/"
	}
	if o.Wait == nil {
		o.Wait = wait
	}
	s := system.Snapshot{Schema: 1, Start: time.Now().UTC(), Deltas: map[string]system.Measurement[uint64]{}}
	if err := ctx.Err(); err != nil {
		return s, err
	}
	first, err := network.Sample(ctx, o.Root)
	if err != nil {
		return s, err
	}
	s.NetworkSample = first
	if !o.Quick {
		duration := o.Watch
		if duration == 0 {
			duration = 20 * time.Second
		}
		if err = o.Wait(ctx, duration); err != nil {
			return s, err
		}
		s.NetworkSample, err = network.Sample(ctx, o.Root)
		if err != nil {
			return s, err
		}
		for k, b := range s.Counters {
			a, ok := first.Counters[k]
			if !ok {
				s.Deltas[k] = system.Missing[uint64](k, nil)
				continue
			}
			s.Deltas[k] = network.Delta(a, b)
		}
		cores := 0
		for key := range s.Deltas {
			if strings.HasPrefix(key, "cpu") && key != "cpu.total" && strings.HasSuffix(key, ".total") {
				cores++
			}
		}
		workerShare(s.Deltas, cores)
		for k, m := range first.Gauges {
			if m.Status == "valid" {
				s.Gauges["initial."+k] = m
			}
		}
	}
	s.BootID, err = system.Read(filepath.Join(o.Root, "proc/sys/kernel/random/boot_id"))
	if err != nil {
		s.Capabilities["boot"] = system.Missing[bool]("boot", err)
	}
	s.Host, err = system.Host(ctx, o.Root)
	if err != nil {
		return s, err
	}
	s.Instances, err = ocserv.Discover(ctx, ocserv.Options{Root: o.Root, Config: o.Config, Service: o.Service})
	s.End = time.Now().UTC()
	return s, err
}

func workerShare(d map[string]system.Measurement[uint64], cores int) {
	total := d["cpu.total"]
	if total.Status != "valid" || total.Value == 0 || cores < 1 {
		return
	}
	for key, m := range d {
		if strings.HasPrefix(key, "worker.") && strings.HasSuffix(key, ".ticks") && m.Status == "valid" {
			m.Value = uint64(float64(m.Value) / float64(total.Value) * float64(cores) * 100)
			d[strings.TrimSuffix(key, ".ticks")+".busy_pct"] = m
		}
	}
}
