package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/diagnose"
	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

type planFlags struct {
	vpnUser                                           string
	baseline, reports                                 string
	mode, policy, bandwidth, download, upload, memory string
	clients                                           uint64
	rtt                                               time.Duration
	set                                               map[string]string
	exclude                                           []string
	dry                                               bool
}

func (p *planFlags) bind(fs *flag.FlagSet) {
	fs.StringVar(&p.vpnUser, "vpn-user", "", "existing per-user ocserv configuration")
	fs.StringVar(&p.baseline, "baseline", "", "paired server report ID")
	fs.StringVar(&p.mode, "mode", "", "strategy")
	fs.StringVar(&p.policy, "policy", "", "JSON intent")
	fs.StringVar(&p.bandwidth, "bandwidth", "", "both directions")
	fs.StringVar(&p.download, "download", "", "client download")
	fs.StringVar(&p.upload, "upload", "", "client upload")
	fs.StringVar(&p.memory, "memory-budget", "", "bytes")
	fs.Uint64Var(&p.clients, "clients", 0, "budgeted clients")
	fs.DurationVar(&p.rtt, "rtt", 0, "RTT")
	fs.BoolVar(&p.dry, "dry-run", false, "preview")
	fs.Func("exclude", "keys", func(s string) error { p.exclude = append(p.exclude, strings.Split(s, ",")...); return nil })
	p.set = map[string]string{}
	fs.Func("set", "key=value", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok || v == "" || p.set[k] != "" {
			return fmt.Errorf("invalid or duplicate override")
		}
		p.set[k] = v
		return nil
	})
}

func (p planFlags) intent(module string) (tuning.Intent, error) {
	var u tuning.Intent
	if p.policy != "" {
		f, e := os.Open(p.policy)
		if e != nil {
			return u, e
		}
		defer f.Close()
		r := &io.LimitedReader{R: f, N: 65537}
		d := json.NewDecoder(r)
		d.DisallowUnknownFields()
		var policy *tuning.Intent
		if e = d.Decode(&policy); e != nil || policy == nil || d.Decode(new(any)) != io.EOF || r.N == 0 {
			return u, fmt.Errorf("invalid policy")
		}
		u = *policy
	}
	if p.vpnUser != "" {
		if u.VPNUser != "" && u.VPNUser != p.vpnUser {
			return u, fmt.Errorf("conflicting VPN user")
		}
		u.VPNUser = p.vpnUser
	}
	if module != "" {
		u.Module = module
	}
	if p.mode != "" {
		u.Mode = tuning.Mode(p.mode)
	}
	if p.clients != 0 {
		u.Clients = p.clients
	}
	if p.rtt != 0 {
		u.RTT = p.rtt
	}
	if p.bandwidth != "" {
		n, e := tuning.Bandwidth(p.bandwidth)
		if e != nil {
			return u, e
		}
		u.Download = n
		u.Upload = n
	}
	if p.download != "" {
		n, e := tuning.Bandwidth(p.download)
		if e != nil {
			return u, e
		}
		u.Download = n
	}
	if p.upload != "" {
		n, e := tuning.Bandwidth(p.upload)
		if e != nil {
			return u, e
		}
		u.Upload = n
	}
	if p.memory != "" {
		n, e := tuning.Memory(p.memory)
		if e != nil {
			return u, e
		}
		u.MemoryBudget = n
	}
	if u.Set == nil {
		u.Set = map[string]string{}
	}
	for k, v := range p.set {
		if existing, ok := u.Set[k]; ok && existing != v {
			return u, fmt.Errorf("conflicting policy for %s", k)
		}
		u.Set[k] = v
	}
	u.Exclude = append(u.Exclude, p.exclude...)
	return u, u.Validate()
}

func Preview(ctx context.Context, args []string) (tuning.Plan, error) {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var p planFlags
	var o CollectOptions
	p.bind(fs)
	fs.DurationVar(&o.Watch, "watch", 0, "sampling window")
	fs.StringVar(&p.reports, "reports", filepath.Join(transaction.DefaultRoot, "reports"), "report root")
	fs.StringVar(&o.Service, "service", "", "")
	fs.StringVar(&o.Config, "config", "", "")
	fs.StringVar(&o.Module, "module", "", "")
	fs.StringVar(&o.Replay, "replay", "", "")
	fs.BoolVar(&o.Quick, "quick", false, "")
	if e := fs.Parse(args); e != nil {
		return tuning.Plan{}, e
	}
	if fs.NArg() > 0 {
		return tuning.Plan{}, fmt.Errorf("unexpected arguments")
	}
	return p.preview(ctx, o)
}

func (p planFlags) preview(ctx context.Context, o CollectOptions) (tuning.Plan, error) {
	u, e := p.intent(o.Module)
	if e != nil {
		return tuning.Plan{}, e
	}
	return p.build(ctx, o, u, nil)
}
func (p planFlags) build(ctx context.Context, o CollectOptions, u tuning.Intent, paired *benchmark.Summary) (tuning.Plan, error) {
	if o.Watch < 0 || o.Watch > 0 && (o.Quick || o.Replay != "") {
		return tuning.Plan{}, errArgs
	}
	o.Module = ""
	env, e := Diagnose(ctx, o)
	if e != nil {
		return tuning.Plan{}, e
	}
	s := env.Data.(report.Result).Snapshot
	if u.AdaptiveFloor != 0 {
		if o.Replay != "" || !system.Unit(o.Service) || len(s.Instances) != 1 || !s.Instances[0].Active || s.Instances[0].Service != o.Service {
			return tuning.Plan{}, fmt.Errorf("adaptive CAKE requires one active --service")
		}
		u.Service = o.Service
		u.Port = s.Instances[0].Settings["tcp-port"]
		if _, err := sampleOuter(ctx, u); err != nil {
			return tuning.Plan{}, err
		}
	}
	if u.VPNUser != "" {
		if o.Replay != "" || len(s.Instances) != 1 {
			return tuning.Plan{}, fmt.Errorf("select one live ocserv service for no-udp")
		}
		i := &s.Instances[0]
		path, value, err := transaction.UserConfig("/", i.Config, u.VPNUser)
		if err != nil {
			return tuning.Plan{}, err
		}
		u.UserFile = path
		if i.Settings == nil {
			i.Settings = map[string]string{}
		}
		i.Settings["no-udp"] = value
	}
	if o.Replay == "" {
		q, err := liveInputs(ctx, &s, u)
		if u.AdaptiveFloor != 0 && err == nil && !q.Tunnel {
			return tuning.Plan{}, fmt.Errorf("adaptive CAKE requires a dedicated TUN")
		}
		if err != nil && u.Set["qdisc"] != "" {
			if u.Set["qdisc"] != "fq-auto" {
				return tuning.Plan{}, err
			}
			u.Baseline.Reason = err.Error()
		}
		if q.Tunnel {
			u.TunnelIdentity = q.Identity
			if u.Set["qdisc"] == "fq-auto" {
				if paired == nil && p.baseline != "" {
					summary, err := readBaseline(p.reports, p.baseline)
					if err != nil {
						return tuning.Plan{}, err
					}
					paired = &summary
				}
				if paired != nil {
					u.Baseline = downloadEvidence(ctx, system.Exec, *paired, q, u.ActiveFlows)
				}
			}
		}
		s.Parameters = map[string]system.Measurement[string]{}
		for _, sp := range tuning.Specs() {
			if sp.Kind == "sysctl" {
				v, e := system.Read("/proc/sys/" + strings.ReplaceAll(sp.Key, ".", "/"))
				if e == nil {
					s.Parameters[sp.Key] = system.Valid("proc", strings.Join(strings.Fields(v), " "))
				}
			}
		}
	}
	return tuning.Build(s, diagnose.Evaluate(s), u)
}

func printPlan(w io.Writer, p tuning.Plan, zh bool) error {
	var b strings.Builder
	if p.Intent.VPNUser != "" {
		fmt.Fprintf(&b, "VPN user: %q\n", p.Intent.VPNUser)
	}
	fmt.Fprintf(&b, "%s %s  %s %d B  %s %d\n%s\n", msg(zh, "Mode", "模式"), p.Mode, msg(zh, "Budget", "预算"), p.Budget, msg(zh, "Changes", "变更"), len(p.Operations), p.Digest)
	for _, d := range p.Decisions {
		if d.Reason == "protected policy" {
			continue
		}
		fmt.Fprintf(&b, "%s %s  %s → %s  [%s] %s\n  %s %s %s %s %s %s  %d B\n", d.Key, d.State, d.Before, d.Candidate, d.Rule, d.Reason, d.Scope.Service, d.Scope.Device, d.Scope.Namespace, d.Risk, d.Activation, d.Recovery, d.Cost.Peak)
	}
	_, e := io.WriteString(w, b.String())
	return e
}

func budgetSignals(s *system.Snapshot, psi string, u tuning.Intent) {
	set := func(k string, n uint64) { s.Gauges[k] = system.Valid("resource checks", n) }
	total, idle, steal := s.Deltas["cpu.total"], s.Deltas["cpu.idle"], s.Deltas["cpu.steal"]
	if total.Status == "valid" && idle.Status == "valid" && steal.Status == "valid" && total.Value > 0 && idle.Value > total.Value/10 && steal.Value < total.Value/10 {
		safe := true
		for k, m := range s.Deltas {
			if strings.HasSuffix(k, ".busy_pct") && m.Status == "valid" && m.Value >= 90 {
				safe = false
			}
		}
		if safe {
			set("cpu_safe", 1)
		}
	}
	if strings.HasPrefix(psi, "some avg10=0.00 ") {
		set("memory_safe", 1)
	}
	if u.Dedicated {
		set("impact_known", 1)
	}
	for k, n := range u.UnitBytes {
		if sp, ok := tuning.Lookup(k); ok && sp.Type == "count" {
			set(k+".bytes_per_unit", n)
		}
	}
}

func liveInputs(ctx context.Context, s *system.Snapshot, u tuning.Intent) (network.QueueImage, error) {
	psi, _ := system.Read("/proc/pressure/memory")
	budgetSignals(s, psi, u)
	if raw, e := system.Read("/proc/sys/net/ipv4/tcp_available_congestion_control"); e == nil && strings.Contains(" "+raw+" ", " bbr ") {
		s.Gauges["bbr_supported"] = system.Valid("proc", uint64(1))
	}
	for j, i := range s.Instances {
		if !system.Unit(i.Service) || !i.Active {
			continue
		}
		if limit, e := system.Limit(ctx, system.Exec, i.Service); e == nil {
			if i.Settings == nil {
				s.Instances[j].Settings = map[string]string{}
			}
			s.Instances[j].Settings["LimitNOFILE"] = limit
		}
	}
	if u.Device != "" && u.Dedicated && u.QueuePeak > 0 {
		q, e := network.ReadQueue(ctx, system.Exec, u.Device)
		if e != nil {
			return network.QueueImage{}, fmt.Errorf("queue %s: %w", u.Device, e)
		}
		for j, dev := range s.Interfaces {
			if dev.Name != q.Device || dev.Index != q.Index {
				continue
			}
			s.Interfaces[j].Qdisc = q.Value()
			for k, n := range map[string]uint64{"egress_ifindex": uint64(q.Index), "controlled_egress": u.Egress, "stable_egress_bps": u.Egress, "queue_peak_bytes": u.QueuePeak, "queue_recoverable": 1} {
				s.Gauges[k] = system.Valid("tc and policy", n)
			}
			return q, nil
		}
		return network.QueueImage{}, fmt.Errorf("queue %s: interface changed during sampling", u.Device)
	}
	return network.QueueImage{}, nil
}
