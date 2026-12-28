package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/diagnose"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

const (
	OK = iota
	Failure
	Invalid
	Denied
	Unsupported
	BadConfig
	Missing
	Conflict
	Busy
	Reverted
	Partial
	Unhealthy
	InvalidTest
	PackageError
	Integrity
	Timeout
	Pending
)

func Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	command := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	switch command {
	case "autotune":
		return autoCommand(ctx, args, out, stderr)
	case "install", "upgrade", "migrate", "update", "uninstall":
		return packageCommand(ctx, command, args, in, out, stderr)
	}
	fs := flag.NewFlagSet("ocserv-tuner", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	lang := fs.String("lang", "", "en | zh-CN")
	config := fs.String("tuner-config", "", "preferences")
	machine := fs.Bool("json", false, "JSON")
	help := fs.Bool("help", false, "help")
	var o CollectOptions
	var bo benchOptions
	bo.bindFlags(fs)
	deep := fs.Bool("deep", false, "active diagnostic")
	var pf planFlags
	pf.bind(fs)
	var tf txFlags
	tf.bind(fs)
	// Keep the diagnostic string flag separate from the read-only recovery switch.
	normalizeRecovery := func(args []string) []string {
		args = slices.Clone(args)
		for i, v := range args {
			if v == "--check" || v == "-check" || v == "--check=true" || v == "-check=true" {
				args[i] = "--check-recovery"
			}
		}
		return args
	}
	if command == "recover" {
		args = normalizeRecovery(args)
	}
	fs.StringVar(&o.Replay, "replay", "", "snapshot")
	fs.StringVar(&o.Config, "config", "", "ocserv configuration")
	fs.StringVar(&o.Service, "service", "", "unit")
	fs.StringVar(&o.Module, "module", "", "layer")
	fs.StringVar(&o.Check, "check", "", "symptom")
	fs.BoolVar(&o.Quick, "quick", false, "static")
	fs.DurationVar(&o.Watch, "watch", 0, "sampling window")
	threshold := fs.String("fail-on", "", "severity")
	format := fs.String("format", "text", "text | markdown | json")
	redact := fs.Bool("redact", false, "share")
	quiet := fs.Bool("quiet", false, "summary")
	verbose := fs.Bool("verbose", false, "details")
	debug := fs.Bool("debug", false, "details")
	batch := fs.Bool("non-interactive", false, "batch")
	fs.Bool("no-color", false, "plain text")
	jsonRequested := slices.Contains(args, "--json") || slices.Contains(args, "--json=true") || slices.Contains(args, "--format=json")
	for i, v := range args {
		if v == "--format" && i+1 < len(args) && args[i+1] == "json" {
			jsonRequested = true
		}
	}
	fail := func(code int, err error) int {
		if *redact && (command == "benchmark" || *deep || bo.compare) {
			err = fmt.Errorf("measurement failed (redacted)")
		}
		if *machine || *format == "json" || jsonRequested {
			e := report.New(command, nil)
			e.Status = "error"
			e.Errors = []string{err.Error()}
			if werr := report.Write(out, e); werr != nil {
				fmt.Fprintln(stderr, werr)
				return Failure
			}
		}
		fmt.Fprintln(stderr, err)
		return code
	}
	sub := ""
	if command == "benchmark" && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil && err != flag.ErrHelp {
		return fail(Invalid, err)
	} else if err == flag.ErrHelp {
		*help = true
	}
	if command == "" && fs.NArg() > 0 {
		command = fs.Arg(0)
		rest := fs.Args()[1:]
		if command == "recover" {
			rest = normalizeRecovery(rest)
		}
		if err := fs.Parse(rest); err != nil && err != flag.ErrHelp {
			return fail(Invalid, err)
		} else if err == flag.ErrHelp {
			*help = true
		}
	}
	if fs.NArg() > 0 && !txCommand(command) && command != "benchmark" {
		return fail(Invalid, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	pf.reports = bo.root
	*machine = *machine || *format == "json"
	if command == "recover" {
		if o.Check != "" {
			return fail(Invalid, errArgs)
		}
		if *lang == "" {
			*lang = "en"
		}
	}
	zh, err := language(*lang, *config)
	if err != nil {
		return fail(Invalid, err)
	}
	if command == "" && !*batch && !*machine && !*help {
		if file, ok := in.(*os.File); ok {
			null, _ := os.Stat(os.DevNull)
			if stat, e := file.Stat(); e == nil && stat.Mode()&os.ModeCharDevice != 0 && !os.SameFile(stat, null) {
				command, o.Check, e = menu(in, stderr, zh)
				if e != nil {
					return fail(Invalid, e)
				}
				if command == "" {
					return OK
				}
			}
		}
	}
	if *machine {
		*format = "json"
	}
	if !*help && bo.compare && (command == "benchmark" || command == "apply") {
		if command == "benchmark" {
			tf.opts.Temporary = true
		}
		env, e := bo.integrate(ctx, pf, o, tf.opts)
		if e != nil {
			return fail(transactionCode(env, e), e)
		}
		env.Command = command
		if *redact {
			env = shareBenchmark(env)
		}
		if e = outputTransaction(out, env, *machine); e != nil {
			return Failure
		}
		return transactionCode(env, nil)
	}
	if !*help && command == "benchmark" {
		bo.yes = tf.opts.Authorized
		bo.mode = pf.mode
		if bo.mode == "" {
			bo.mode = "balanced"
		}
		if *deep && (!bo.yes || bo.target == "") {
			return fail(Invalid, errArgs)
		}
		if !slices.Contains([]string{"", "serve", "show", "history", "compare", "export"}, sub) {
			return fail(Invalid, errArgs)
		}
		env, e := bo.execute(ctx, sub, fs.Args())
		if e != nil {
			return fail(transactionCode(env, e), e)
		}
		env.Command = command
		if *redact {
			env = shareBenchmark(env)
		}
		if sub == "export" && !*machine {
			_, e = fmt.Fprint(out, env.Data)
		} else {
			e = outputTransaction(out, env, *machine)
		}
		if e != nil {
			return Failure
		}
		return OK
	}
	if command == "plan" || command == "apply" {
		invalid := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "clients" && pf.clients == 0 || f.Name == "rtt" && pf.rtt <= 0 {
				invalid = true
			}
		})
		if invalid || fs.NArg() > 0 {
			return fail(Invalid, errArgs)
		}
	}
	if !*help && (command == "plan" || command == "apply" && pf.dry) {
		if o.Check != "" && command == "plan" {
			if module, pair, custom := strings.Cut(o.Check, ":"); custom {
				key, v, ok := strings.Cut(pair, "=")
				if !ok {
					return fail(Invalid, errArgs)
				}
				o.Module = module
				pf.set[key] = v
			} else {
				pf.mode = o.Check
			}
			o.Check = ""
		}
		p, e := pf.preview(ctx, o)
		if e != nil {
			return fail(Invalid, e)
		}
		if *machine {
			e = report.Write(out, report.New(command, p))
		} else {
			e = printPlan(out, p, zh)
		}
		if e != nil {
			return Failure
		}
		return OK
	}
	if !*help && txCommand(command) {
		env, txErr := tf.run(ctx, command, fs.Args(), pf, o, in, stderr, *batch || *machine, zh)
		code := transactionCode(env, txErr)
		env.Command = command
		if txErr != nil {
			env.Status = "error"
			env.Errors = []string{txErr.Error()}
			fmt.Fprintln(stderr, txErr)
		}
		if err = outputTransaction(out, env, *machine); err != nil {
			return Failure
		}
		return code
	}
	if !*help && (command == "diagnose" || command == "status") {
		_, known := checks[o.Check]
		watchSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "watch" {
				watchSet = true
			}
		})
		if watchSet && o.Watch <= 0 || !known || !slices.Contains([]string{"", "ocserv", "queue", "client", "business", "transport", "host", "path"}, o.Module) || (*threshold != "" && diagnose.Rank(*threshold) == 0) || o.Watch < 0 || o.Watch > 0 && (o.Quick || command == "status" || o.Replay != "") || !slices.Contains([]string{"json", "text", "markdown"}, *format) {
			return fail(Invalid, fmt.Errorf("%s", msg(zh, "invalid diagnostic options", "诊断参数无效")))
		}
		if command == "status" {
			o.Quick = true
		}
		var path *system.Path
		if command == "diagnose" && *deep {
			bo.yes = tf.opts.Authorized
			if !bo.yes || bo.target == "" || bo.compare || fs.NArg() != 0 || o.Replay != "" {
				return fail(Invalid, errArgs)
			}
			observed, err := bo.observe(ctx)
			if err != nil {
				return fail(transactionCode(report.Envelope{}, err), err)
			}
			path = &observed
		}
		e, err := diagnoseWithPath(ctx, o, path)
		if err != nil {
			code := Failure
			if errors.Is(err, os.ErrPermission) {
				code = Denied
			} else if errors.Is(err, context.DeadlineExceeded) {
				code = Timeout
			} else if o.Replay != "" {
				code = BadConfig
			} else if !system.SupportedServer {
				code = Unsupported
			}
			return fail(code, err)
		}
		e.Command = command
		r := e.Data.(report.Result)
		r.Chinese = zh
		r.Quiet = *quiet
		r.Verbose = *verbose || *debug
		if command == "status" {
			r.Findings = []diagnose.Finding{}
			r.Grades = nil
		}
		code := OK
		for _, f := range r.Findings {
			if *threshold != "" && diagnose.Rank(f.Severity) >= diagnose.Rank(*threshold) {
				code = Unhealthy
				e.Status = "unhealthy"
			}
		}
		e.Data = r
		if *debug {
			fmt.Fprintln(stderr, "elapsed", r.Snapshot.End.Sub(r.Snapshot.Start).Round(time.Millisecond))
		}
		if err = report.Render(out, e, *format, *redact || *format == "markdown"); err != nil {
			fmt.Fprintln(stderr, err)
			return Failure
		}
		return code
	}
	var data any
	var text string
	switch {
	case command == "" || *help:
		text = msg(zh, "Usage", "用法") + "  ocserv-tuner {version|status|diagnose|plan|apply|confirm|transaction|rollback|restore|recover|snapshot|history|drift|benchmark|install|upgrade|migrate|update|uninstall} [--json] [--lang en|zh-CN]\n  diagnose [--quick | --watch 10m] [--check dtls] [--module host] [--fail-on high]\n  --config FILE --service UNIT --replay FILE --format text|json|markdown --redact\n  --tuner-config FILE --quiet --verbose --debug --non-interactive --no-color"
		text += "\n  autotune {observe|status|connect|run|recover} [--help]"
		data = text
	case command == "version":
		data = map[string]string{"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH}
		text = "ocserv-tuner " + report.Version + " " + runtime.GOOS + "/" + runtime.GOARCH
	default:
		return fail(Invalid, fmt.Errorf("%s %q", msg(zh, "unknown command", "未知命令"), command))
	}
	if *machine {
		err = report.Write(out, report.New(command, data))
	} else {
		_, err = fmt.Fprintln(out, text)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Failure
	}
	return OK
}
