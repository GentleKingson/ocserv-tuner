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
)

type measureFunc func(context.Context, benchmark.Profile) (benchmark.Summary, error)

func runTrial(ctx context.Context, s *transaction.Store, p tuning.Plan, profile benchmark.Profile, opts transaction.Options, measure measureFunc) (benchmark.Comparison, error) {
	var result benchmark.Comparison
	if len(p.Operations) == 0 || !opts.Authorized || !opts.AlternateAccess || opts.AutoConfirm {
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
	var after benchmark.Summary
	opts.Verification = profile.Duration
	opts.Verify = func(ctx context.Context) error {
		var err error
		after, err = measure(ctx, parts[1])
		if err != nil {
			return err
		}
		if !after.Complete {
			return fmt.Errorf("incomplete retest")
		}
		return nil
	}
	id, e := s.Apply(ctx, p, opts)
	result = benchmark.Compare(before, after, string(p.Mode))
	result.ID = string(transaction.NewID("bench"))
	result.Transaction = string(id)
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
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" || os.Geteuid() != 0 || o.bind == "" || o.cred == "" {
		return benchmark.Comparison{}, transaction.ErrAuthorization
	}
	store, e := transaction.Open(transaction.DefaultRoot)
	if e != nil {
		return benchmark.Comparison{}, e
	}
	store.Runtime = transaction.Adapter{Root: "/", Run: system.Exec, AllowRestart: opts.AllowRestart}.Runtime()
	return runTrial(ctx, store, p, profile, opts, o.serve)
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
	s, e := benchmark.Listen(ctx, ip, p)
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
	p, e := pf.preview(ctx, co)
	if e != nil {
		return env, e
	}
	profile, e := o.profile()
	if e != nil {
		return env, e
	}
	c, e := o.trial(ctx, p, profile, opts)
	env.Data = c
	if e != nil {
		return env, e
	}
	if !opts.Temporary {
		env.Status = "pending"
	}
	return env, SaveBenchmark(o.root, c)
}
