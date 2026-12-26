package cli

import (
	"context"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"net/netip"
	"runtime"
	"time"
)

func dfSize(mtu uint64, v6 bool) int {
	header := 28
	if v6 {
		header = 48
	}
	return max(0, int(min(mtu, 1500))-header)
}

// Observe the authorized endpoint before evaluation so normal filters and
// severity thresholds also apply to live probes.
func (o benchOptions) observe(ctx context.Context) (system.Path, error) {
	var path system.Path
	p, e := o.profile()
	if e != nil {
		return path, e
	}
	ap, e := netip.ParseAddrPort(o.target)
	if e != nil {
		return path, e
	}
	if o.path == "" {
		p.Path = "D"
	}
	if (p.Path == "B" || p.Path == "C") && o.device == "" {
		return path, fmt.Errorf("expected interface required")
	}
	ctx, cancel := context.WithTimeout(ctx, p.Duration)
	defer cancel()
	path, e = system.TransportRoute(ctx, "tcp", ap)
	if e != nil {
		return path, e
	}
	path.Name = p.Path
	metrics := path.Metrics
	if o.device != "" && path.Device != o.device {
		metrics["bypass"] = system.Valid("tcp route", uint64(1))
		return path, nil
	}
	env, e := o.execute(ctx, "", nil)
	if e != nil {
		return path, e
	}
	sample, ok := env.Data.(benchmark.Sample)
	if !ok {
		return path, errArgs
	}
	if sample.Status != "complete" {
		metrics["connect_us"] = system.Missing[uint64](o.engine, nil)
		return path, nil
	}
	metrics["ip_success"] = system.Valid(o.engine, uint64(1))
	if o.engine == "iperf3" {
		metrics["goodput_bps"] = system.Valid(o.engine, uint64(sample.BPS))
		return path, nil
	}
	metrics["connect_us"] = system.Valid("tcp", uint64(sample.Duration/time.Microsecond))
	if p.Name != "full" {
		return path, nil
	}
	size := dfSize(metrics["mtu"].Value, ap.Addr().Is6())
	if runtime.GOOS != "linux" || size <= 56 || p.Bytes < uint64(2*(56+2*size)) || p.Rate > 0 {
		metrics["large_failures"] = system.Missing[uint64]("df", nil)
		return path, nil
	}
	var missed uint64
	for _, size := range []int{56, size, size} {
		r := sample.Round
		r.Target = ap.Addr().String()
		r.Device = path.Device
		r.Size = size
		r.Probe = "df"
		if size == 56 {
			r.Probe = "icmp"
		}
		probe, e := benchmark.Probe(ctx, r)
		if e != nil {
			return path, e
		}
		if size == 56 {
			if probe.Status != "complete" {
				metrics["small_success"] = system.Missing[uint64]("icmp", nil)
				return path, nil
			}
			metrics["small_success"] = system.Valid("icmp", uint64(1))
		} else if probe.Status == "no-reply" {
			missed++
		} else if probe.Status != "complete" {
			metrics["large_failures"] = system.Missing[uint64]("df", nil)
			return path, nil
		}
	}
	metrics["large_failures"] = system.Valid("df", missed)
	return path, nil
}
