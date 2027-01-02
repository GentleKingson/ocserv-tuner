package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/installer"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
)

type commonFlags struct {
	lang, config  string
	machine, help bool
}

func maintenanceCommand(ctx context.Context, cmd string, args []string, common commonFlags, out, stderr io.Writer) int {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		version                string
		lang                   = common.lang
		config                 = common.config
		machine                = common.machine
		help                   = common.help
		yes, check, dry        bool
		restore, allow, retain bool
	)
	fs.StringVar(&lang, "lang", lang, "en | zh-CN")
	fs.StringVar(&config, "tuner-config", config, "preferences")
	fs.BoolVar(&machine, "json", machine, "JSON")
	fs.BoolVar(&help, "help", help, "help")
	fs.BoolVar(&yes, "yes", false, "execute")
	fs.BoolVar(&dry, "dry-run", false, "preview")
	if cmd == "update" {
		fs.StringVar(&version, "version", "", "release tag")
		fs.BoolVar(&check, "check", false, "check only")
	} else {
		fs.BoolVar(&restore, "restore", false, "restore baseline first")
		fs.BoolVar(&allow, "allow-restart", false, "allow restart during restore")
		fs.BoolVar(&retain, "retain-components", false, "keep binary for recovery units")
	}
	fail := func(code int, err error) int {
		if machine {
			e := report.New(cmd, nil)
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
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			help = true
		} else {
			return fail(Invalid, err)
		}
	}
	if !help && fs.NArg() > 0 {
		return fail(Invalid, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	zh, err := language(lang, config)
	if err != nil {
		return fail(Invalid, err)
	}
	if help {
		var text string
		if cmd == "update" {
			text = msg(zh, "Usage: ocserv-tuner update [--check | --yes] [--version vX.Y.Z] [--json]", "用法: ocserv-tuner update [--check | --yes] [--version vX.Y.Z] [--json]")
		} else {
			text = msg(zh, "Usage: ocserv-tuner uninstall [--yes] [--restore] [--allow-restart] [--retain-components] [--dry-run] [--json]", "用法: ocserv-tuner uninstall [--yes] [--restore] [--allow-restart] [--retain-components] [--dry-run] [--json]")
		}
		if machine {
			if err := report.Write(out, report.New(cmd, text)); err != nil {
				fmt.Fprintln(stderr, err)
				return Failure
			}
		} else {
			fmt.Fprintln(out, text)
		}
		return OK
	}
	var data any
	if cmd == "update" {
		data, err = installer.Update(ctx, version, check || dry || !yes)
	} else if retain || !yes || dry {
		data = "Retain ocserv, accounts, history and executable for recovery"
	} else {
		data = "Retain ocserv, accounts and history"
		err = installer.UninstallWithRestart(ctx, restore, allow)
	}
	if err != nil {
		code := Failure
		if strings.Contains(err.Error(), "invalid version") {
			code = Invalid
		} else if strings.Contains(err.Error(), "root required") {
			code = Denied
		}
		return fail(code, err)
	}
	env := report.New(cmd, data)
	if machine {
		if err := report.Write(out, env); err != nil {
			fmt.Fprintln(stderr, err)
			return Failure
		}
	} else {
		fmt.Fprintln(out, data)
	}
	return OK
}
