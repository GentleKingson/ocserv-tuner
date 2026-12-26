package cli

import (
	"context"
	"flag"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"io"

	"os"
	"path/filepath"
	"slices"
	"time"
)

type benchOptions struct {
	bind, cred, preset, root, target, path, device, engine, direction, mode string
	bytes, rate                                                             uint64
	duration                                                                time.Duration
	flows, rounds                                                           int
	yes, direct, compare, sustained                                         bool
}

func (o *benchOptions) bindFlags(fs *flag.FlagSet) {
	fs.StringVar(&o.bind, "bind", "", "VPN IP")
	fs.StringVar(&o.cred, "credential-file", "", "private credentials")
	fs.StringVar(&o.preset, "preset", "quick", "profile")
	fs.StringVar(&o.root, "reports", filepath.Join(transaction.DefaultRoot, "reports"), "report root")
	fs.StringVar(&o.target, "target", "", "controlled IP:port")
	fs.StringVar(&o.path, "path", "", "A/B/C/D")
	fs.StringVar(&o.device, "interface", "", "expected interface")
	fs.StringVar(&o.engine, "engine", "native", "native or iperf3")
	fs.StringVar(&o.direction, "direction", "both", "upload/download/both")
	fs.Uint64Var(&o.bytes, "bytes", 0, "payload budget")
	fs.Uint64Var(&o.rate, "rate", 0, "bit/s")
	fs.DurationVar(&o.duration, "duration", 0, "time limit")
	fs.IntVar(&o.flows, "flows", 0, "streams")
	fs.IntVar(&o.rounds, "rounds", 0, "rounds")
	fs.BoolVar(&o.sustained, "sustained", false, "native paired TCP, 1s warmup and 4s measurement")
	fs.BoolVar(&o.direct, "direct", false, "authorize A")
	fs.BoolVar(&o.compare, "compare", false, "temporary comparison")
}
func (o benchOptions) profile() (benchmark.Profile, error) {
	p, e := benchmark.Preset(o.preset)
	if o.preset == "custom" && o.duration > 0 && o.bytes > 0 && o.flows > 0 && o.rounds > 0 {
		p = benchmark.Profile{Name: "custom", Path: "B"}
		e = nil
	}
	if e != nil {
		return p, e
	}
	if o.bytes != 0 {
		p.Bytes = o.bytes
	}
	if o.duration != 0 {
		p.Duration = o.duration
	}
	if o.flows != 0 {
		p.Flows = o.flows
	}
	if o.rounds != 0 {
		p.Rounds = o.rounds
	}
	p.Sustained = o.sustained
	if o.sustained && o.engine != "native" {
		return p, fmt.Errorf("--sustained needs paired native TCP")
	}
	p.Rate = o.rate
	p.Direction = o.direction
	if o.path != "" {
		p.Path = o.path
	}
	if p.Path == "A" && !o.direct {
		return p, fmt.Errorf("path A needs --direct")
	}
	return p, p.Validate()
}
func Benchmark(ctx context.Context, args []string) (report.Envelope, error) {
	var o benchOptions
	fs := flag.NewFlagSet("benchmark", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o.bindFlags(fs)
	fs.BoolVar(&o.yes, "yes", false, "consent")
	fs.StringVar(&o.mode, "mode", "balanced", "mode")
	fs.Bool("json", false, "JSON")
	sub := ""
	if len(args) > 0 && slices.Contains([]string{"serve", "history", "show", "compare", "export"}, args[0]) {
		sub, args = args[0], args[1:]
	}
	if e := fs.Parse(args); e != nil {
		return report.Envelope{}, e
	}
	return o.execute(ctx, sub, fs.Args())
}
func (o benchOptions) execute(ctx context.Context, sub string, args []string) (report.Envelope, error) {
	env := report.New("benchmark", nil)
	switch sub {
	case "history":
		items, e := os.ReadDir(o.root)
		if e != nil {
			return env, e
		}
		var ids []string
		for _, i := range items {
			if i.IsDir() && reportID(i.Name()) {
				if _, e = os.Stat(filepath.Join(o.root, i.Name(), "manifest.json")); e == nil {
					ids = append(ids, i.Name())
				}
			}
		}
		env.Data = ids
		return env, nil
	case "show", "export", "compare":
		if len(args) != 1 && sub != "compare" || sub == "compare" && len(args) != 2 {
			return env, errArgs
		}
		c, e := readBenchmark(o.root, args[0])
		if e != nil {
			return env, e
		}
		if sub == "export" {
			env.Data = markdown(c)
			return env, nil
		}
		if sub == "compare" {
			d, e := readBenchmark(o.root, args[1])
			if e != nil {
				return env, e
			}
			c = benchmark.Compare(c.Before, d.Before, o.mode)
			// Offline comparisons may read arbitrary files. Never promote them to server evidence.
			c.Before.Tunnel, c.After.Tunnel = nil, nil
			c.ID = string(transaction.NewID("bench"))
			if e = SaveBenchmark(o.root, c); e != nil {
				return env, e
			}
		}
		env.Data = c
		return env, nil
	}
	if len(args) > 0 || o.compare {
		return env, errArgs
	}
	if o.sustained && sub != "serve" {
		return env, fmt.Errorf("--sustained needs benchmark serve")
	}
	if sub == "" && o.target == "" {
		return Diagnose(ctx, CollectOptions{Quick: true})
	}
	if !o.yes {
		return env, transaction.ErrAuthorization
	}
	p, e := o.profile()
	if e != nil {
		return env, e
	}
	if sub == "serve" {
		result, e := o.serve(ctx, p)
		if e != nil {
			return env, e
		}
		c := benchmark.Comparison{ID: string(transaction.NewID("bench")), Before: result, Verdict: "Baseline"}
		env.Data = c
		return env, SaveBenchmark(o.root, c)
	}
	if o.path == "" {
		p.Path = "D"
	}
	r := benchmark.Round{Number: 1, Target: o.target, Path: p.Path, Device: o.device, Direction: p.Direction, Duration: p.Duration, Bytes: p.Bytes, Rate: p.Rate, Controlled: true, Probe: "tcp", Flows: 1}
	var sample benchmark.Sample
	switch o.engine {
	case "iperf3":
		sample, e = benchmark.IPerf(ctx, r)
	case "native":
		sample, e = benchmark.Probe(ctx, r)
	default:
		return env, errArgs
	}
	if e != nil {
		return env, e
	}
	env.Data = sample
	return env, nil
}
