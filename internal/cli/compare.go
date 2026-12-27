package cli

import (
	"context"
	"errors"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
	"net/netip"
	"os"
	"runtime"
	"time"
)

type measureFunc func(context.Context, benchmark.Profile) (benchmark.Summary, error)

func runTrial(ctx context.Context, s *transaction.Store, p tuning.Plan, profile benchmark.Profile, opts transaction.Options, measure measureFunc) (benchmark.Comparison, error) {
	if len(p.Operations) == 0 {
		return benchmark.Comparison{}, transaction.ErrAuthorization
	}
	return pairedTrial(ctx, s, profile, opts, measure, func(benchmark.Summary) (tuning.Plan, error) { return p, nil })
}

type planForBaseline func(benchmark.Summary) (tuning.Plan, error)

func pairedTrial(ctx context.Context, s *transaction.Store, profile benchmark.Profile, opts transaction.Options, measure measureFunc, plan planForBaseline) (benchmark.Comparison, error) {
	var result benchmark.Comparison
	if !opts.Authorized || !opts.AlternateAccess || opts.AutoConfirm {
		return result, transaction.ErrAuthorization
	}
	parts := profile.Split()
	if e := parts[0].Validate(); e != nil {
		return result, e
	}
	before, e := measure(ctx, parts[0])
	if e != nil {
		return result, e
	}
	if !before.Complete {
		return result, fmt.Errorf("incomplete baseline")
	}
	p, e := plan(before)
	if e != nil {
		return result, e
	}
	if len(p.Operations) == 0 {
		if p.Intent.Set["qdisc"] != "fq-auto" {
			return result, transaction.ErrAuthorization
		}
		result = benchmark.Comparison{ID: string(transaction.NewID("bench")), Before: before, Mode: string(p.Mode), Verdict: "Skipped"}
		for _, d := range p.Decisions {
			if d.Key == "qdisc" {
				result.Reason = d.Reason
			}
		}
		return result, nil
	}
	if e = checkTunnelTimer(p, opts); e != nil {
		return result, e
	}
	var after benchmark.Summary
	// The transfer budget starts only after the second client pairs.
	opts.Verification = profile.Duration + 30*time.Second
	revert := errors.New("no verified performance improvement")
	opts.Verify = func(ctx context.Context) error {
		var err error
		after, err = measure(ctx, parts[1])
		if err != nil {
			return err
		}
		if !after.Complete {
			return fmt.Errorf("incomplete retest")
		}
		result = benchmark.Compare(before, after, string(p.Mode))
		if !opts.Temporary && result.Verdict != "Improved" {
			return revert
		}
		return nil
	}
	id, e := s.Apply(ctx, p, opts)
	if result.Verdict == "" {
		result = benchmark.Compare(before, after, string(p.Mode))
	}
	if p.Intent.Set["qdisc"] == "fq-auto" {
		result.Trial = "fq-auto"
		result.QueueTarget = p.Operations[0].Target
	} else if p.Intent.TunnelIdentity != "" {
		result.Trial = "manual"
	}
	result.ID = string(transaction.NewID("bench"))
	result.Transaction = string(id)
	if errors.Is(e, revert) && errors.Is(e, transaction.ErrReverted) && !errors.Is(e, transaction.ErrPartial) {
		return result, nil
	}
	if e != nil {
		return result, e
	}
	if opts.Temporary {
		if e = s.Recover(context.WithoutCancel(ctx), id); e != nil {
			return result, errors.Join(transaction.ErrPartial, e)
		}
		r, e := s.Status(id)
		if e != nil || r.State != transaction.RolledBack {
			return result, errors.Join(transaction.ErrPartial, e)
		}
	}
	return result, nil
}
func Trial(ctx context.Context, p tuning.Plan, profile benchmark.Profile, temporary bool) (benchmark.Comparison, error) {
	o := benchOptions{bind: profile.Bind, cred: profile.CredentialFile}
	return o.trial(ctx, p, profile, transaction.Options{Temporary: temporary, Authorized: profile.Consent, AlternateAccess: profile.AlternateAccess})
}
func (o benchOptions) trial(ctx context.Context, p tuning.Plan, profile benchmark.Profile, opts transaction.Options) (benchmark.Comparison, error) {
	if len(p.Operations) == 0 {
		return benchmark.Comparison{}, transaction.ErrAuthorization
	}
	if p.Intent.TunnelIdentity != "" {
		if o.device != "" && o.device != p.Intent.Device || profile.Path != "B" {
			return benchmark.Comparison{}, errArgs
		}
		o.device = p.Intent.Device
	}
	return o.measureTrial(ctx, profile, opts, func(before benchmark.Summary) (tuning.Plan, error) {
		if p.Intent.TunnelIdentity != "" && (before.Tunnel == nil || before.Tunnel.Identity != p.Intent.TunnelIdentity) {
			return tuning.Plan{}, transaction.ErrDrift
		}
		return p, nil
	})
}
func (o benchOptions) measureTrial(ctx context.Context, profile benchmark.Profile, opts transaction.Options, plan planForBaseline) (benchmark.Comparison, error) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" || os.Geteuid() != 0 || o.bind == "" || o.cred == "" {
		return benchmark.Comparison{}, transaction.ErrAuthorization
	}
	store, e := transaction.Open(transaction.DefaultRoot)
	if e != nil {
		return benchmark.Comparison{}, e
	}
	store.Runtime = transaction.Adapter{Root: "/", Run: system.Exec, AllowRestart: opts.AllowRestart}.Runtime()
	return pairedTrial(ctx, store, profile, opts, o.serve, plan)
}
func (o benchOptions) serve(ctx context.Context, p benchmark.Profile) (benchmark.Summary, error) {
	var empty benchmark.Summary
	if o.cred == "" || p.Path != "A" && p.Path != "B" {
		return empty, errArgs
	}
	ip, e := netip.ParseAddr(o.bind)
	if e != nil {
		return empty, e
	}
	var probe benchmark.TunnelProbe
	if o.device != "" && p.Path == "B" {
		probe = func(ctx context.Context, peer netip.Addr) (benchmark.TunnelPath, error) {
			return tunnelPath(ctx, o.device, ip.String(), peer.String())
		}
	}
	s, e := benchmark.ListenWithTunnel(ctx, ip, p, probe)
	if e != nil {
		return empty, e
	}
	defer s.Close()
	f, e := os.OpenFile(o.cred, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return empty, e
	}
	defer os.Remove(o.cred)
	if _, e = f.Write(s.Credential()); e != nil {
		f.Close()
		return empty, e
	}
	if e = f.Close(); e != nil {
		return empty, e
	}
	fmt.Fprintf(os.Stderr, "Listening %s path=%s bytes=%d duration=%s\n", s.Addr(), p.Path, p.Bytes, p.Duration)
	return s.Result()
}
func (o benchOptions) integrate(ctx context.Context, pf planFlags, co CollectOptions, opts transaction.Options) (report.Envelope, error) {
	env := report.New("benchmark", nil)
	if co.Replay != "" || pf.dry || !opts.Authorized || !opts.AlternateAccess {
		return env, transaction.ErrAuthorization
	}
	u, e := pf.intent(co.Module)
	if e != nil {
		return env, e
	}
	if u.AdaptiveFloor != 0 {
		return env, fmt.Errorf("use apply --temporary for adaptive CAKE, not --compare")
	}
	profile, e := o.profile()
	if e != nil {
		return env, e
	}
	var c benchmark.Comparison
	if u.Set["qdisc"] == "fq-auto" {
		if !opts.Temporary || pf.baseline != "" || profile.Path != "B" || o.engine != "native" || u.Device == "" || o.device != "" && o.device != u.Device {
			return env, errArgs
		}
		o.device = u.Device
		c, e = o.measureTrial(ctx, profile, opts, func(before benchmark.Summary) (tuning.Plan, error) {
			return pf.build(ctx, co, u, &before)
		})
	} else {
		p, err := pf.build(ctx, co, u, nil)
		if err != nil {
			return env, err
		}
		c, e = o.trial(ctx, p, profile, opts)
	}
	env.Data = c
	if e != nil {
		return env, e
	}
	if !opts.Temporary && c.Verdict == "Improved" {
		env.Status = "pending"
	} else if c.Transaction != "" {
		env.Status = "rolled_back"
	}
	return env, SaveBenchmark(o.root, c)
}
