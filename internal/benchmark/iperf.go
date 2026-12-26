package benchmark

import (
	"context"
	"encoding/json"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func parseIPerf(b []byte) (Sample, error) {
	var x struct {
		Error string
		End   struct {
			Received struct {
				Bytes   uint64
				Seconds float64
			} `json:"sum_received"`
		}
	}
	if json.Unmarshal(b, &x) != nil || x.Error != "" {
		return Sample{}, errFrame
	}
	v := x.End.Received
	if v.Bytes == 0 || v.Seconds <= 0 || v.Seconds > 1800 {
		return Sample{}, errFrame
	}
	d := time.Duration(v.Seconds * 1e9)
	return Sample{Status: "complete", Duration: d, Bytes: v.Bytes, BPS: Goodput(v.Bytes, d)}, nil
}
func IPerf(ctx context.Context, r Round) (Sample, error) {
	skip := Sample{Round: r, Status: "skipped", Reason: "requires isolated endpoint and enforceable limits"}
	if !r.Controlled || r.Bytes < 1024 || r.Bytes > 1<<40 || r.Duration <= 0 || r.Direction != "download" && r.Direction != "upload" {
		return skip, nil
	}
	addr, e := netip.ParseAddrPort(r.Target)
	if e != nil {
		return skip, e
	}
	p, e := system.TransportRoute(ctx, "tcp", addr)
	if e != nil {
		return skip, e
	}
	if r.Device != "" || r.Path == "C" || r.Path == "B" {
		if e = system.VerifyPath(p, r.Device); e != nil {
			return skip, e
		}
	}
	if runtime.GOOS == "windows" {
		return skip, nil
	}
	help, e := system.Exec(ctx, "iperf3", "--help")
	if e != nil {
		return skip, ctx.Err()
	}
	for _, flag := range []string{"--bytes", "--json", "--reverse", "--length"} {
		if !strings.Contains(string(help), flag) {
			return skip, nil
		}
	}
	args := []string{"-B", p.Source, "-c", addr.Addr().String(), "-p", strconv.Itoa(int(addr.Port())), "-J", "-l", "1024", "-n", strconv.FormatUint(r.Bytes/1024*1024, 10)}
	if r.Rate > 0 {
		if !strings.Contains(string(help), "--bitrate") {
			return skip, nil
		}
		args = append(args, "-b", strconv.FormatUint(r.Rate, 10))
	}
	if r.Device != "" && !addr.Addr().IsLoopback() {
		if !strings.Contains(string(help), "--bind-dev") {
			return skip, nil
		}
		args = append(args, "--bind-dev", r.Device)
	}
	if r.Direction == "download" {
		args = append(args, "-R")
	}
	child, cancel := context.WithTimeout(ctx, r.Duration)
	defer cancel()
	b, e := system.Exec(child, "iperf3", args...)
	if e != nil {
		return skip, e
	}
	sample, e := parseIPerf(b)
	if e != nil || sample.Bytes > r.Bytes {
		return skip, errFrame
	}
	after, e := system.TransportRoute(ctx, "tcp", addr)
	if e != nil || !p.SameRoute(after) {
		return skip, errFrame
	}
	sample.Round = r
	return sample, nil
}
