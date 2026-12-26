package benchmark

import (
	"context"
	"errors"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"os/exec"

	"net/netip"
	"runtime"
	"strconv"
	"time"
)

func Probe(ctx context.Context, r Round) (Sample, error) {
	s := Sample{Round: r, Status: "skipped"}
	if r.Probe == "idle" {
		if r.Duration <= 0 || r.Duration > 30*time.Minute {
			return s, errFrame
		}
		if r.Keepalive {
			s.Reason = "keepalive observed"
			return s, nil
		}
		s.Reason = "idle interval alone cannot establish NAT expiry"
		return s, sleep(ctx, r.Duration)
	}
	if !r.Controlled {
		return s, fmt.Errorf("explicit authorization required")
	}
	if r.Probe == "tcp" {
		ap, e := netip.ParseAddrPort(r.Target)
		if e != nil {
			return s, e
		}
		p, e := system.TransportRoute(ctx, "tcp", ap)
		if e != nil {
			return s, e
		}
		if r.Device != "" || r.Path == "B" || r.Path == "C" {
			if e = system.VerifyPath(p, r.Device); e != nil {
				return s, e
			}
		}
		begin := time.Now()
		c, e := p.Dial(ctx, "tcp", r.Target, r.Device)
		if e != nil {
			return s, e
		}
		s.Duration = time.Since(begin)
		c.Close()
		s.Connect = Statistics([]time.Duration{s.Duration}, 1)
		after, e := system.TransportRoute(ctx, "tcp", ap)
		if e != nil || !p.SameRoute(after) {
			return s, fmt.Errorf("route changed")
		}
		s.Status = "complete"
		return s, nil
	}
	ip, e := netip.ParseAddr(r.Target)
	if e != nil {
		return s, e
	}
	if r.Size < 1 || r.Size > 65507 || r.Bytes < uint64(r.Size)*2 {
		return s, errFrame
	}
	args := []string{"-n", "-c", "1", "-s", strconv.Itoa(r.Size)}
	if runtime.GOOS == "windows" {
		args = []string{"-n", "1", "-l", strconv.Itoa(r.Size)}
	}
	switch r.Probe {
	case "df":
		if runtime.GOOS != "linux" {
			s.Reason = "DF unsupported"
			return s, nil
		}
		args = append(args, "-M", "do")
	case "icmp":
	default:
		return s, errFrame
	}
	if r.Device != "" {
		if runtime.GOOS != "linux" {
			s.Reason = "interface binding unavailable"
			return s, nil
		}
		args = append(args, "-I", r.Device, "-W", "1")
	}
	start := time.Now()
	_, e = system.Exec(ctx, "ping", append(args, ip.String())...)
	if e != nil {
		var exit *exec.ExitError
		if runtime.GOOS == "linux" && errors.As(e, &exit) && exit.ExitCode() == 1 {
			s.Status = "no-reply"
		}
		s.Reason = "unavailable or no reply"
		return s, ctx.Err()
	}
	s.Duration = time.Since(start)
	s.Status = "complete"
	s.Bytes = uint64(r.Size)
	s.Reason = "single payload verified, PMTU upper bound unknown"
	return s, nil
}
