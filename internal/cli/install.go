package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/installer"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type packageOptions struct {
	alternate                                                                                                                 bool
	d                                                                                                                         installer.Draft
	source, file, version, to, service, lang                                                                                  string
	offline, trust, yes, dry, resume, manage, advanced, batch, machine, allow, dependencies, check, download, restore, retain bool
}

func options(args []string, out io.Writer) (packageOptions, error) {
	var o packageOptions
	f := flag.NewFlagSet("ocserv-tuner", flag.ContinueOnError)
	f.SetOutput(out)
	for _, x := range []struct {
		name string
		p    *bool
	}{
		{"alternate-access", &o.alternate}, {"offline", &o.offline},
		{"trust-local", &o.trust},
		{"yes", &o.yes},
		{"dry-run", &o.dry},
		{"resume", &o.resume},
		{"manage", &o.manage},
		{"advanced", &o.advanced},
		{"non-interactive", &o.batch},
		{"json", &o.machine},
		{"allow-restart", &o.allow},
		{"allow-dependencies", &o.dependencies},
		{"check", &o.check},
		{"download-only", &o.download},
		{"restore", &o.restore},
		{"retain-components", &o.retain},
		{"start", &o.d.Start},
		{"enable", &o.d.Enable},
		{"network-verified", &o.d.Verified}} {
		f.BoolVar(x.p, x.name, false, x.name)
	}
	for _, x := range []struct {
		name string
		p    *string
	}{
		{"source", &o.source},
		{"file", &o.file},
		{"version", &o.version},
		{"to", &o.to},
		{"service", &o.service},
		{"lang", &o.lang},
		{"domain", &o.d.Domain},
		{"cert", &o.d.Cert},
		{"key", &o.d.Key},
		{"ca", &o.d.CA}, {"server-ca", &o.d.ServerCA},
		{"auth", &o.d.Auth},
		{"account", &o.d.Account},
		{"pool", &o.d.Pool},
		{"ipv6", &o.d.IPv6},
		{"dns", &o.d.DNS},
		{"routes", &o.d.Routes},
		{"exclude", &o.d.Exclude}} {
		f.StringVar(x.p, x.name, "", x.name)
	}
	f.IntVar(&o.d.Port, "port", 0, "TCP and UDP port")
	f.IntVar(&o.d.MTU, "mtu", 0, "VPN MTU")
	if e := f.Parse(args); e != nil {
		return o, e
	}
	if f.NArg() != 0 {
		return o, fmt.Errorf("unexpected arguments")
	}
	if o.restore && (o.check || o.download || o.retain) || o.manage && o.resume || o.check && o.download || o.download && o.dry {
		return o, fmt.Errorf("conflicting maintenance actions")
	}
	return o, nil
}
func validAction(cmd string, o packageOptions) error {
	if o.restore && (o.check || o.download) || o.restore && cmd != "upgrade" && cmd != "uninstall" || o.check && cmd != "upgrade" && cmd != "update" || o.download && cmd != "upgrade" || o.retain && cmd != "uninstall" || cmd != "install" && (o.manage || o.resume || o.d.Start || o.d.Enable) || o.to != "" && cmd != "migrate" {
		return fmt.Errorf("option not supported for %s", cmd)
	}
	if cmd == "uninstall" && o.yes && o.restore && !o.dry && !o.alternate {
		return fmt.Errorf("verify alternate access and pass --alternate-access")
	}
	return nil
}
func packageCommand(ctx context.Context, cmd string, args []string, in io.Reader, out, stderr io.Writer) int {
	o, e := options(args, stderr)
	if e == flag.ErrHelp {
		return OK
	}
	if e == nil {
		e = validAction(cmd, o)
	}
	var data any
	if e == nil {
		switch cmd {
		case "upgrade", "migrate":
			data, e = upgrade(ctx, cmd, o)
		case "uninstall", "update":
			data, e = maintenance(ctx, cmd, o)
		case "install":
			data, e = install(ctx, o, in, stderr)
		default:
			e = fmt.Errorf("unsupported package command")
		}
	}
	env := report.New(cmd, data)
	if e != nil {
		env.Status = "error"
		env.Errors = []string{e.Error()}
		fmt.Fprintln(stderr, e)
	}
	if o.machine {
		if err := report.Write(out, env); err != nil {
			return Failure
		}
	} else if data != nil {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(data); err != nil {
			return Failure
		}
	}
	if e != nil {
		return PackageError
	}
	return OK
}
func Install(ctx context.Context, args []string) (report.Envelope, error) {
	o, e := options(args, io.Discard)
	if e != nil {
		return report.Envelope{}, e
	}
	if e = validAction("install", o); e != nil {
		return report.Envelope{}, e
	}
	data, e := install(ctx, o, os.Stdin, os.Stderr)
	return report.New("install", data), e
}
func request(ctx context.Context, o packageOptions, v installer.Inventory) (installer.Request, error) {
	r := installer.Request{Current: v.Installed, Offline: o.offline, AllowRestart: o.allow, AllowDependencies: o.dependencies}
	var e error
	switch {
	case o.file != "":
		if o.source == "apt" {
			return r, fmt.Errorf("conflicting sources")
		}
		r.File, e = filepath.Abs(o.file)
		if e != nil {
			return r, e
		}
		r.Artifact, e = installer.Local(ctx, r.File, v.Target, o.trust)
		if e == nil && o.version != "" && o.version != r.Artifact.Version {
			return r, fmt.Errorf("local version mismatch")
		}
	case o.offline:
		return r, fmt.Errorf("--offline requires --file")
	case o.source == "apt":
		b, err := system.Exec(ctx, "apt-cache", "policy", "ocserv")
		if err != nil {
			return r, err
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			if candidate, ok := strings.CutPrefix(strings.TrimSpace(line), "Candidate: "); ok && candidate != "(none)" {
				if o.version != "" && o.version != candidate {
					return r, fmt.Errorf("requested version differs from APT candidate")
				}
				r.Artifact = installer.Artifact{Version: candidate, Channel: "apt"}
				return r, nil
			}
		}
		return r, fmt.Errorf("no APT candidate, check indexes")
	case o.source == "" || o.source == "ocserv-pkg":
		r.Artifact, e = installer.Published(ctx, o.version, v.Target)
	default:
		return r, fmt.Errorf("unknown source")
	}
	if e == nil && (!o.check || o.download) && (o.file == "" || o.yes && !o.dry) {
		r.File, e = installer.Cache(ctx, r.Artifact, r.File)
	}
	return r, e
}
func install(ctx context.Context, o packageOptions, in io.Reader, out io.Writer) (any, error) {
	v, e := installer.Discover(ctx)
	if e != nil {
		return nil, e
	}
	if o.manage {
		if o.yes && !o.dry {
			e = installer.Manage(v, o.service)
			if e == nil {
				v.Mode = "manage"
			}
		}
		return v, e
	}
	if !o.resume && (v.Installed != "" || len(v.Affected) > 0) {
		return v, nil
	}
	if o.check || o.download || o.restore {
		return nil, fmt.Errorf("use install --dry-run for preview")
	}
	zh := o.lang == "zh-CN" || o.lang == "" && strings.HasPrefix(os.Getenv("LANG"), "zh")
	interactive := !o.batch && !o.machine && !o.yes && !o.dry
	scan := bufio.NewScanner(in)
	ask := func(en, cn string, field *string) error {
		fmt.Fprintf(out, "%s [%s] ", msg(zh, en, cn), *field)
		if !scan.Scan() {
			return io.EOF
		}
		if v := strings.TrimSpace(scan.Text()); v != "" {
			*field = v
		}
		return nil
	}
	d := o.d
	if o.resume {
		prev, e := installer.Resume(ctx, installer.DraftPath)
		if e != nil {
			return v, e
		}
		if prev.Version != v.Installed || len(v.Affected) != 1 || v.Affected[0].Active && !prev.Applied || v.Affected[0].Config != prev.Config {
			return v, fmt.Errorf("installation changed or active")
		}
		d = prev
		d.Account = o.d.Account
		d.Start = o.d.Start
		d.Enable = o.d.Enable
		d.Verified = o.d.Verified
		for field, val := range map[*string]string{&d.Domain: o.d.Domain, &d.Cert: o.d.Cert, &d.Key: o.d.Key, &d.CA: o.d.CA, &d.ServerCA: o.d.ServerCA, &d.Auth: o.d.Auth, &d.DNS: o.d.DNS, &d.Pool: o.d.Pool, &d.Routes: o.d.Routes, &d.IPv6: o.d.IPv6, &d.Exclude: o.d.Exclude} {
			if val != "" {
				*field = val
			}
		}
		if o.d.Port != 0 {
			d.Port = o.d.Port
		}
		if o.d.MTU != 0 {
			d.MTU = o.d.MTU
		}
		if prev.Applied {
			prev.Start, prev.Enable, prev.Verified, prev.Account = d.Start, d.Enable, d.Verified, d.Account
			if d != prev {
				return v, fmt.Errorf("configuration already applied, resume activation without configuration changes")
			}
			if o.dry || !o.yes {
				return d, nil
			}
			return finishInstall(ctx, d)
		}
		if o.dry || !o.yes && !interactive {
			return d, nil
		}
	} else {
		if e = installer.Preflight(ctx, v.Target); e != nil {
			return v, e
		}
		if interactive {
			fmt.Fprintln(out, msg(zh, "1 Host checks passed", "1 主机检查通过"), v.Target)
			if e = ask("2 Source (ocserv-pkg/apt)", "2 来源 (ocserv-pkg/apt)", &o.source); e != nil {
				return nil, e
			}
			if e = ask("3 Version (blank for latest)", "3 版本（留空选择最新）", &o.version); e != nil {
				return nil, e
			}
		}
		r, e := request(ctx, o, v)
		if e != nil {
			return nil, e
		}
		p, e := installer.Simulate(ctx, r)
		if e != nil {
			return p, e
		}
		if interactive {
			fmt.Fprintln(out, p.Changes)
			var answer string
			if e = ask("4 Type yes to install", "4 输入 yes 安装", &answer); e != nil {
				return p, e
			}
			o.yes = answer == "yes"
		}
		if !o.yes || o.dry {
			return p, nil
		}
		if e = installer.Install(ctx, p); e != nil {
			return p, e
		}
		d.Config = installer.Config
		d.Version = r.Artifact.Version
		d.Step = 5
	}
	if d.Port == 0 {
		d.Port = 443
	}
	if d.MTU == 0 {
		d.MTU = 1400
	}
	if d.Auth == "" {
		d.Auth = "plain"
	}
	if d.Routes == "" {
		d.Routes = "default"
	}
	if d.Pool == "" {
		d.Pool = "10.77.0.0/24"
	}
	if e = installer.SaveDraft(installer.DraftPath, d); e != nil {
		return nil, e
	}
	if interactive {
		for _, x := range []struct {
			en, cn string
			p      *string
		}{{"5 Domain", "5 域名", &d.Domain},
			{"Certificate", "证书", &d.Cert},
			{"Private key path", "私钥路径", &d.Key},
			{"6 Authentication", "6 认证", &d.Auth}, {"Server CA (optional)", "服务器 CA（可选）", &d.ServerCA}, {"Client CA (certificate auth)", "客户端 CA（证书认证）", &d.CA},
			{"Account", "账户", &d.Account},
			{"7 VPN pool", "7 地址池", &d.Pool},
			{"DNS", "DNS", &d.DNS},
			{"Routes", "路由", &d.Routes}} {
			if e = ask(x.en, x.cn, x.p); e != nil {
				return nil, e
			}
			if e = installer.SaveDraft(installer.DraftPath, d); e != nil {
				return nil, e
			}
		}
		if o.advanced {
			port := strconv.Itoa(d.Port)
			if e = ask("Port", "端口", &port); e != nil {
				return nil, e
			}
			d.Port, e = strconv.Atoi(port)
			if e != nil {
				return nil, e
			}
			if e = ask("IPv6", "IPv6", &d.IPv6); e != nil {
				return nil, e
			}
		}
		var a string
		if e = ask("8 Type yes to configure or start to activate", "8 输入 yes 写入配置或 start 启动", &a); e != nil {
			return nil, e
		}
		if a != "yes" && a != "start" {
			return v, nil
		}
		d.Start = a == "start"
	}
	if d.Cert == "" || d.Key == "" || d.DNS == "" || d.Domain == "" {
		if d.Start || d.Enable {
			return nil, fmt.Errorf("missing certificate, key, domain or DNS, use install --resume")
		}
		return installer.Readiness{State: "CONFIG_PENDING"}, nil
	}
	saved, e := installer.Resume(ctx, installer.DraftPath)
	if e != nil {
		return nil, e
	}
	d.Digest = saved.Digest
	return finishInstall(ctx, d)
}
func finishInstall(ctx context.Context, d installer.Draft) (any, error) {
	result, e := installer.Configure(ctx, d)
	if e == nil {
		e = os.Remove(installer.DraftPath)
	}
	return result, e
}
