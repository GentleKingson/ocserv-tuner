package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

type outerSample struct {
	at                    time.Time
	cookie, acked, unsent uint64
}

// Match the live worker by its TUN fd, not just the shared listening port.
func sampleOuter(ctx context.Context, u tuning.Intent) (outerSample, error) {
	var sample outerSample
	port, err := strconv.ParseUint(u.Port, 10, 16)
	if err != nil || port == 0 {
		return sample, fmt.Errorf("missing ocserv TCP port")
	}
	raw, err := system.Exec(ctx, "ss", "-HtinpeO", "state", "established", "sport", "=", ":"+strconv.FormatUint(port, 10))
	if err != nil {
		return sample, err
	}
	sample.at = time.Now()
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || !slices.ContainsFunc(fields[5:], func(f string) bool { return strings.HasPrefix(f, "cgroup:/") && filepath.Base(f) == u.Service }) {
			continue
		}
		_, owner, ok := strings.Cut(fields[4], `("ocserv-worker",pid=`)
		if !ok {
			continue
		}
		pid, _, _ := strings.Cut(owner, ",")
		if n, err := strconv.ParseUint(pid, 10, 31); err != nil || n == 0 {
			continue
		}
		dir := "/proc/" + pid + "/fdinfo"
		fds, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		matched := false
		for _, fd := range fds {
			data, err := os.ReadFile(filepath.Join(dir, fd.Name()))
			if err == nil && slices.Contains(strings.Split(string(data), "\n"), "iff:\t"+u.Device) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if sample.cookie != 0 || !slices.Contains(fields, "bbr") {
			return sample, fmt.Errorf("requires one BBR socket per TUN")
		}
		if err := sample.parse(fields[5:]); err != nil {
			return sample, err
		}
		udp, err := system.Exec(ctx, "ss", "-Hunap")
		if err != nil {
			return sample, err
		}
		if strings.Contains(string(udp), "pid="+pid+",") {
			return sample, fmt.Errorf("worker has UDP socket; requires TLS-only session")
		}
	}
	if sample.cookie == 0 {
		return sample, fmt.Errorf("no matching ocserv-worker socket for %s", u.Device)
	}
	return sample, nil
}

func (s *outerSample) parse(fields []string) error {
	for _, f := range fields {
		key, raw, _ := strings.Cut(f, ":")
		var err error
		switch key {
		case "sk":
			s.cookie, err = strconv.ParseUint(raw, 16, 64)
		case "bytes_acked":
			s.acked, err = strconv.ParseUint(raw, 10, 64)
		case "notsent":
			s.unsent, err = strconv.ParseUint(raw, 10, 32)
		}
		if err != nil {
			return err
		}
	}
	if s.cookie == 0 || s.acked == 0 {
		return fmt.Errorf("missing socket cookie or ACK counter")
	}
	return nil
}

type rateControl struct {
	previous        outerSample
	pressure, clear int
}

func (c *rateControl) next(now outerSample, rate, floor, ceiling uint64) (uint64, error) {
	prev := c.previous
	elapsed := now.at.Sub(prev.at)
	if now.cookie != prev.cookie || now.acked < prev.acked || elapsed <= 0 {
		return rate, transaction.ErrDrift
	}
	c.previous = now
	// Ignore stale samples and idle periods. Unsent bytes measure queueing
	// before outer TCP, unlike the RTT of packets already on the wire.
	if elapsed > 4*time.Second {
		c.pressure, c.clear = 0, 0
		return rate, nil
	}
	delivered := uint64(min(float64(ceiling), float64(now.acked-prev.acked)*8/elapsed.Seconds()))
	switch {
	case now.unsent > max(4096, delivered/40) && now.unsent < prev.unsent-prev.unsent/4:
		// A previous cut is already draining the backlog. Let it work.
		c.pressure, c.clear = 0, 0
	case now.unsent > max(4096, delivered/40): // over 200 ms of acknowledged throughput
		c.pressure++
		c.clear = 0
		if c.pressure >= 2 {
			c.pressure = 0
			target := min(rate-rate/8, delivered-delivered/10)
			return max(floor, max(rate/2, target)&^7), nil
		}
	case now.unsent <= max(1460, delivered/160) && delivered >= (rate+2)/3:
		c.clear++
		c.pressure = 0
		// Reclaim capacity quickly after a deep cut. Near the ceiling,
		// probe more cautiously to avoid repeatedly refilling the socket.
		windows, increment := 3, rate/8
		if rate < ceiling-ceiling/4 {
			windows, increment = 2, rate/4
		}
		if c.clear >= windows {
			c.clear = 0
			return min(ceiling, rate+(max(8, increment)&^7)), nil
		}
	default:
		c.pressure, c.clear = 0, 0
	}
	return rate, nil
}

func adaptiveTrial(ctx context.Context, s *transaction.Store, p tuning.Plan, opts transaction.Options, log io.Writer) (env report.Envelope, err error) {
	env = report.New("apply", nil)
	u := p.Intent
	if !opts.Temporary || opts.Timeout < 10*time.Second || opts.Timeout > 15*time.Minute || u.TunnelIdentity == "" {
		return env, fmt.Errorf("adaptive CAKE requires --temporary and rollback timeout 10s..15m")
	}
	first, err := sampleOuter(ctx, u)
	if err != nil {
		return env, err
	}
	id, err := s.Apply(ctx, p, opts)
	if err != nil {
		return env, err
	}
	defer func() {
		if e := s.Recover(context.WithoutCancel(ctx), id); e != nil {
			err = errors.Join(err, transaction.ErrPartial, e)
			return
		}
		env.Status = "rolled_back"
		status, e := s.Status(id)
		env.Data = status
		err = errors.Join(err, e)
	}()
	control := rateControl{previous: first}
	rate := u.CAKECeiling()
	deadline := time.NewTimer(opts.Timeout - 2*time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	fmt.Fprintf(log, "%s adaptive CAKE %d bit/s\n", id, rate)
	for {
		select {
		case <-ctx.Done():
			return env, ctx.Err()
		case <-deadline.C:
			return env, nil
		case <-ticker.C:
			status, e := s.Status(id)
			if e != nil {
				return env, e
			}
			if status.State == transaction.RolledBack {
				return env, nil
			}
			_, identity, e := network.TunnelLink(u.Device)
			if e != nil || identity != u.TunnelIdentity {
				return env, errors.Join(transaction.ErrDrift, e)
			}
			now, e := sampleOuter(ctx, u)
			if e != nil {
				return env, e
			}
			next, e := control.next(now, rate, u.AdaptiveFloor, u.CAKECeiling())
			if e != nil {
				return env, e
			}
			if next != rate {
				if e = s.AdjustCAKE(ctx, id, next); e != nil {
					return env, e
				}
				fmt.Fprintf(log, "%s CAKE %d -> %d bit/s, unsent %d B\n", now.at.UTC().Format(time.RFC3339), rate, next, now.unsent)
				rate = next
			}
		}
	}
}
