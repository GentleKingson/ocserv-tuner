package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/autotune"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

func autoCommand(ctx context.Context, args []string, out, stderr io.Writer) int {
	const usage = "ocserv-tuner autotune observe [--service UNIT] [--socket PATH] [--watch 8s] | status | connect | run --authorize [--prepare-only] [--service UNIT] [--socket PATH] | recover --authorize (JSON)"
	if len(args) == 0 || args[0] == "--help" {
		fmt.Fprintln(out, usage)
		return OK
	}
	action := args[0]
	fs := flag.NewFlagSet("autotune", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var service, socket string
	var watch time.Duration
	var authorize, prepareOnly bool
	if action == "run" {
		fs.BoolVar(&prepareOnly, "prepare-only", false, "prepare new tunnels without applying rate limits")
	}
	fs.Bool("json", true, "JSON")
	if action == "observe" || action == "run" {
		fs.StringVar(&service, "service", "ocserv.service", "instance")
		fs.StringVar(&socket, "socket", "", "occtl socket")
	}
	if action == "observe" {
		fs.DurationVar(&watch, "watch", 8*time.Second, "sampling time")
	}
	write := action == "run" || action == "recover"
	if write {
		fs.BoolVar(&authorize, "authorize", false, "allow automatic queue changes")
	}
	var status autotune.Status
	var err error
	code := Failure
	switch {
	case fs.Parse(args[1:]) != nil || fs.NArg() != 0 || (action == "observe" || action == "run") && !system.Unit(service) || socket != "" && !filepath.IsAbs(socket) || watch < 0 || watch > 15*time.Minute || watch%time.Second != 0:
		code, err = Invalid, errors.New(usage)
	case runtime.GOOS != "linux":
		code, err = Unsupported, errors.New("autotune requires Linux")
	case write && (!authorize || os.Geteuid() != 0):
		code, err = Denied, errors.New("requires root and --authorize")
	case action == "observe":
		status, err = autotune.Observe(ctx, service, socket, int(watch/time.Second))
	case action == "status":
		status, err = autotune.Current()
	case action == "connect":
		// ocserv rejects the login on nonzero exit. Optional tuning must
		// never veto authentication or hide the reason it was skipped.
		if err := autotune.Connect(ctx); err != nil {
			fmt.Fprintln(stderr, "autotune connect skipped:", err)
		}
		return OK
	case action == "run" && prepareOnly:
		err = autotune.RunPrepareOnly(ctx, service, socket)
	case action == "run":
		err = autotune.Run(ctx, service, socket)
	case action == "recover":
		err = autotune.Recover(ctx)
	default:
		code, err = Invalid, errors.New(usage)
	}
	env := report.New("autotune "+action, nil)
	if err != nil {
		if errors.Is(err, transaction.ErrBusy) {
			code = Busy
		} else if errors.Is(err, transaction.ErrPartial) {
			code = Partial
		}
		env.Status = "error"
		env.Errors = []string{err.Error()}
		fmt.Fprintln(stderr, err)
	} else {
		code = OK
		if !write {
			env.Data = status
		}
	}
	if err = report.Write(out, env); err != nil {
		fmt.Fprintln(stderr, err)
		return Failure
	}
	return code
}
