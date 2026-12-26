package client

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"io"
	"net/netip"
	"os"
	"runtime"
)

func Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) < 2 || args[0] != "connect" {
		fmt.Fprintln(stderr, "connect IP:PORT --credential-file PATH --interface NAME --yes")
		return 2
	}
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("credential-file", "", "private file")
	dev := fs.String("interface", "", "expected interface")
	yes := fs.Bool("yes", false, "authorize traffic")
	samples := fs.Int("samples", 100, "echo count")
	direct := fs.Bool("direct", false, "authorize path A")
	outer := fs.String("outer", "unknown", "observed VPN protocol")
	limit := fs.Uint64("max-bytes", 5<<20, "local payload cap")
	addr, e := netip.ParseAddrPort(args[1])
	if e != nil || fs.Parse(args[2:]) != nil || fs.NArg() != 0 || !*yes || *samples < 1 || *samples > 1000 || *path == "" || *outer != "unknown" && *outer != "TLS" && *outer != "DTLS" {
		fmt.Fprintln(stderr, "invalid client options or missing authorization")
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(stderr, err); return 12 }
	route, e := system.TransportRoute(ctx, "tcp", addr)
	if e != nil {
		return fail(e)
	}
	if !addr.Addr().IsLoopback() && system.VerifyPath(route, *dev) != nil {
		return fail(fmt.Errorf("interface mismatch"))
	}
	f, e := os.Open(*path)
	if e != nil {
		return fail(e)
	}
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		f.Close()
		return fail(fmt.Errorf("private credential file required"))
	}
	raw, e := io.ReadAll(io.LimitReader(f, 8193))
	f.Close()
	if e != nil {
		return fail(e)
	}
	c, e := benchmark.PairOn(ctx, args[1], raw, *dev)
	clear(raw)
	if e != nil {
		return fail(e)
	}
	defer c.Close()
	p := c.Profile
	if p.Bytes > *limit || p.Path == "A" && !*direct || p.Path != "A" && p.Path != "B" {
		return fail(fmt.Errorf("path or payload exceeds client consent"))
	}
	fmt.Fprintf(stderr, "path %s, budget %d bytes, deadline %s\n", p.Path, p.Bytes, p.Duration)
	result, e := c.Run(ctx, *dev, *outer, *samples)
	if e != nil {
		return fail(e)
	}
	after, e := system.TransportRoute(ctx, "tcp", addr)
	if e != nil || !route.SameRoute(after) {
		return fail(fmt.Errorf("route changed"))
	}
	if e = c.Finish(result); e != nil {
		return fail(e)
	}
	if e = json.NewEncoder(out).Encode(result); e != nil {
		return fail(e)
	}
	return 0
}
