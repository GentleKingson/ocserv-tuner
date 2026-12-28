package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

type txFlags struct {
	opts                   transaction.Options
	boot, queue, check     bool
	timer, instance, guard string
	generation             uint64
}

func (t *txFlags) bind(fs *flag.FlagSet) {
	fs.BoolVar(&t.opts.Authorized, "yes", false, "execute")
	fs.BoolVar(&t.opts.AllowRestart, "allow-restart", false, "restart affected service")
	fs.BoolVar(&t.opts.AlternateAccess, "alternate-access", false, "independent console verified")
	fs.BoolVar(&t.opts.Temporary, "temporary", false, "rollback only")
	fs.BoolVar(&t.opts.AutoConfirm, "auto-confirm", false, "low risk only")
	fs.DurationVar(&t.opts.Timeout, "rollback-timeout", 120*time.Second, "confirmation deadline")
	fs.BoolVar(&t.boot, "boot", false, "startup recovery")
	fs.BoolVar(&t.queue, "queue", false, "restore queue")
	fs.BoolVar(&t.check, "check-recovery", false, "inspect")
	fs.StringVar(&t.timer, "timer", "", "id")
	fs.StringVar(&t.guard, "startup-check", "", "service")
	fs.StringVar(&t.instance, "timer-instance", "", "id.generation")
	fs.Uint64Var(&t.generation, "generation", 0, "timer generation")
}

func txCommand(cmd string) bool {
	return slices.Contains([]string{"apply", "confirm", "transaction", "rollback", "recover", "restore", "history", "snapshot", "drift"}, cmd)
}

func transactionCode(env report.Envelope, e error) int {
	switch {
	case errors.Is(e, transaction.ErrPartial):
		return Partial
	case errors.Is(e, transaction.ErrReverted):
		return Reverted
	case errors.Is(e, transaction.ErrBusy):
		return Busy
	case errors.Is(e, transaction.ErrExpired):
		return Timeout
	case errors.Is(e, transaction.ErrIntegrity):
		return Integrity
	case errors.Is(e, transaction.ErrDrift):
		return Conflict
	case errors.Is(e, transaction.ErrAuthorization) || errors.Is(e, os.ErrPermission):
		return Denied
	case errors.Is(e, errArgs):
		return Invalid
	case e != nil:
		return Failure
	case env.Status == "pending":
		return Pending
	}
	return OK
}

var errArgs = errors.New("invalid transaction arguments")

func startPlan(ctx context.Context, s *transaction.Store, p tuning.Plan, o transaction.Options) (report.Envelope, error) {
	env := report.New("apply", p)
	id, e := s.Apply(ctx, p, o)
	if id != "" {
		r, err := s.Status(id)
		if err != nil {
			return env, errors.Join(e, err)
		}
		env.Data = r
		if r.State == transaction.AwaitingConfirm {
			env.Status = "pending"
		}
	}
	return env, e
}

func Transaction(ctx context.Context, args []string, s *transaction.Store) (report.Envelope, error) {
	if len(args) == 0 {
		return report.Envelope{}, errArgs
	}
	var t txFlags
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	t.bind(fs)
	if args[0] == "recover" {
		fs.BoolVar(&t.check, "check", false, "inspect")
	}
	if e := fs.Parse(args[1:]); e != nil {
		return report.Envelope{}, e
	}
	return t.dispatch(ctx, args[0], fs.Args(), s)
}

func (t txFlags) dispatch(ctx context.Context, cmd string, args []string, s *transaction.Store) (report.Envelope, error) {
	env := report.New(cmd, nil)
	modes := 0
	for _, on := range []bool{t.check, t.boot, t.queue, t.timer != "", t.instance != "", t.guard != ""} {
		if on {
			modes++
		}
	}
	if modes > 1 || modes == 1 && (cmd != "recover" || len(args) != 0) || (t.timer == "") != (t.generation == 0) {
		return env, errArgs
	}
	r, e := s.Active()
	if e != nil {
		return env, e
	}
	id := r.ID
	if len(args) > 2 {
		return env, errArgs
	}
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	if cmd != "transaction" && cmd != "snapshot" && len(args) > 1 {
		return env, errArgs
	}
	switch cmd {
	case "confirm", "rollback", "recover":
		if t.guard != "" {
			return env, s.StartupCheck(t.guard)
		}
		if t.queue {
			return env, s.ReapplyQueue(ctx)
		}
		if t.check {
			env.Data = r
			return env, nil
		}
		if t.instance != "" {
			var gen string
			t.timer, gen, _ = strings.Cut(t.instance, ".")
			t.generation, e = strconv.ParseUint(gen, 10, 64)
			if e != nil {
				return env, errArgs
			}
		}
		if t.timer != "" {
			if cmd != "recover" || t.generation == 0 {
				return env, errArgs
			}
			return env, s.Timeout(ctx, transaction.ID(t.timer), t.generation)
		}
		if t.boot && r.Boot == transaction.BootID() {
			return env, nil
		}
		if id == "" && cmd == "rollback" {
			last, e := s.Latest()
			if e != nil || last.ID == "" {
				return env, errors.Join(e, errArgs)
			}
			if len(args) > 0 && arg(0) != string(last.ID) {
				return env, errArgs
			}
			return t.restore(ctx, s, last.ID, false)
		}
		if id == "" && cmd == "recover" && len(args) == 0 {
			if t.boot && s.Root == transaction.DefaultRoot {
				return env, s.RecoverAuto(ctx)
			}
			return env, nil
		}
		if id == "" || len(args) > 0 && arg(0) != string(id) {
			return env, errArgs
		}
		if cmd == "confirm" {
			e = s.Confirm(ctx, id)
		} else {
			e = s.Recover(ctx, id)
		}
		status, readErr := s.Status(id)
		env.Data = status
		if status.State == transaction.RecoveryRequired {
			e = errors.Join(transaction.ErrPartial, e)
		}
		return env, errors.Join(e, readErr)
	case "transaction":
		if arg(0) == "extend" && len(args) == 2 {
			d, err := time.ParseDuration(arg(1))
			if err != nil || d <= 0 || id == "" {
				return env, errArgs
			}
			if e = s.Extend(ctx, id, d); e != nil {
				return env, e
			}
			r, e = s.Status(id)
		} else if arg(0) != "status" || len(args) != 1 {
			return env, errArgs
		}
		env.Data = r
	case "history":
		if len(args) != 0 {
			return env, errArgs
		}
		env.Data, e = s.History()
	case "snapshot":
		switch arg(0) {
		case "list":
			if len(args) != 1 {
				return env, errArgs
			}
			env.Data, e = s.ListSnapshots()
		case "create":
			if len(args) != 1 {
				return env, errArgs
			}
			env.Data, e = s.Manual(ctx)
		case "show":
			x, err := s.LoadSnapshot(transaction.ID(arg(1)))
			if err != nil {
				return env, err
			}
			x.Images = nil
			env.Data = x
		case "diff":
			env.Data, e = s.RestorePlan(ctx, transaction.ID(arg(1)), false)
		default:
			return env, errArgs
		}
	case "restore":
		target := transaction.ID(arg(0))
		if target == "" {
			target = "baseline"
		}
		return t.restore(ctx, s, target, false)
	case "drift":
		last, err := s.Latest()
		if err != nil || last.ID == "" {
			return env, errors.Join(err, errArgs)
		}
		return t.restore(ctx, s, last.ID, true)
	default:
		return env, errArgs
	}
	return env, e
}

func (t txFlags) restore(ctx context.Context, s *transaction.Store, id transaction.ID, drift bool) (report.Envelope, error) {
	p, e := s.RestorePlan(ctx, id, drift)
	if e != nil || drift || !t.opts.Authorized {
		return report.New("restore", p), e
	}
	return startPlan(ctx, s, p, t.opts)
}

func (t txFlags) run(ctx context.Context, cmd string, args []string, pf planFlags, o CollectOptions, in io.Reader, stderr io.Writer, batch, zh bool) (report.Envelope, error) {
	env := report.New(cmd, nil)
	if t.opts.Temporary && t.opts.AutoConfirm || t.opts.Timeout <= 0 || o.Replay != "" || pf.dry {
		return env, errArgs
	}
	if !system.SupportedServer {
		return env, fmt.Errorf("requires linux/amd64 or linux/arm64")
	}
	var p tuning.Plan
	if cmd == "apply" {
		if len(args) > 0 {
			return env, errArgs
		}
		var e error
		p, e = pf.preview(ctx, o)
		if e != nil {
			return env, errors.Join(errArgs, e)
		}
		if len(p.Operations) == 0 {
			return report.New(cmd, p), nil
		}
		if e = checkTunnelTimer(p, t.opts); e != nil {
			return env, e
		}
		if !t.opts.Authorized && !batch && in != nil {
			if e = printPlan(stderr, p, zh); e != nil {
				return env, e
			}
			fmt.Fprintln(stderr, msg(zh, "Type yes to apply", "输入 yes 应用"))
			var answer string
			if _, e = fmt.Fscanln(in, &answer); e != nil {
				return env, e
			}
			t.opts.Authorized = answer == "yes"
		}
		if !t.opts.Authorized {
			return env, transaction.ErrAuthorization
		}
	}
	if os.Geteuid() != 0 {
		return env, os.ErrPermission
	}
	s, e := transaction.Open(transaction.DefaultRoot)
	if e != nil {
		return env, e
	}
	r, e := s.Active()
	if e != nil {
		return env, e
	}
	s.Runtime = transaction.Adapter{Root: "/", Run: system.Exec, AllowRestart: t.opts.AllowRestart || cmd == "confirm", Boot: r.ID != "" && r.Boot != transaction.BootID()}.Runtime()
	if cmd == "apply" {
		if p.Intent.AdaptiveFloor != 0 {
			return adaptiveTrial(ctx, s, p, t.opts, stderr)
		}
		return startPlan(ctx, s, p, t.opts)
	}
	return t.dispatch(ctx, cmd, args, s)
}

func outputTransaction(out io.Writer, env report.Envelope, machine bool) error {
	if machine {
		return report.Write(out, env)
	}
	b, e := json.MarshalIndent(env.Data, "", "  ")
	if e != nil {
		return e
	}
	_, e = fmt.Fprintln(out, string(b))
	return e
}

// Production rollback runs under the system service manager in PID 1's network namespace.
func checkTunnelTimer(p tuning.Plan, opts transaction.Options) error {
	for _, op := range p.Operations {
		if op.Kind != "qdisc" || op.Scope.Identity == "" {
			continue
		}
		ns, err := os.Readlink("/proc/1/ns/net")
		if err != nil {
			return err
		}
		if !opts.Temporary || ns != op.Scope.Namespace {
			return fmt.Errorf("%w: tunnel trials need --temporary in the recovery service network namespace", transaction.ErrAuthorization)
		}
	}
	return nil
}
