package tuning

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/diagnose"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func SelectMode(m Mode, fs []diagnose.Finding) Mode {
	if m != "" && m != Auto {
		return m
	}
	if m == Auto {
		for _, r := range []struct {
			id string
			m  Mode
		}{{"NAT-001", Stability}, {"DROP-001", Stability}, {"QDS-001", Latency}, {"TCP-001", Throughput}, {"OUT-001", Throughput}, {"UDP-001", Throughput}} {
			for _, f := range fs {
				if f.ID == r.id && (f.Confidence == "confirmed" || f.ID == "QDS-001" && f.Confidence == "high") {
					return r.m
				}
			}
		}
	}
	return Balanced
}

func metric(s system.Snapshot, k string) uint64 {
	if g := s.Gauges[k]; g.Status == "valid" {
		return g.Value
	}
	return 0
}

func decimal(n uint64) string { return strconv.FormatUint(n, 10) }

func candidate(s system.Snapshot, u Intent, sp Spec, old string) (string, string) {
	st := strategies[u.Mode]
	g := func(k string) uint64 { return metric(s, k) }
	short := strings.TrimPrefix(strings.TrimPrefix(sp.Key, "net.ipv4."), "net.core.")
	switch sp.Type {
	case "seconds":
		if n := g("nat_idle_seconds"); n >= 2 && g("nat_reproduced") > 0 && g("sleep_excluded") > 0 && g("roaming_excluded") > 0 && g("keepalive_excluded") > 0 {
			target := map[string]int{"dpd": st.dpd, "mobile-dpd": st.mobile, "switch-to-tcp-timeout": st.fallback}[sp.Key]
			return decimal(min(uint64(target), n/2+n/5)), "NAT idle window"
		}
	case "mtu", "bool":
		if g("large_failures") >= 2 && g("small_success") > 0 && g("negotiated_mtu") > 0 && g("path_verified") > 0 {
			if sp.Type == "bool" {
				return "true", "PMTU probe"
			}
			return decimal(g("negotiated_mtu")), "verified inner MTU"
		}
	case "packets":
		if n, e := Packets(u.Download, int(g("negotiated_mtu")), u.Mode); e == nil && g("output_limited") > 0 {
			return strconv.Itoa(n), "download × queue time / MTU"
		}
	case "vector":
		b := u.Download
		if short == "tcp_rmem" {
			b = u.Upload
		}
		p := strings.Fields(old)
		if g("local_tcp") > 0 && g(short+"_limited") > 0 && len(p) == 3 {
			if n, e := TCP(b, g("active_flows"), u.RTT, u.Mode); e == nil {
				return strings.Join([]string{p[0], p[1], decimal(max(n, number(p[1])))}, " "), "per-flow BDP × coefficient"
			}
			var estimates []string
			for _, flows := range []uint64{1, 4, 8} {
				if n, e := TCP(b, flows, u.RTT, u.Mode); e == nil {
					estimates = append(estimates, fmt.Sprintf("%d flows: %d B", flows, n))
				}
			}
			if len(estimates) > 0 {
				return "", strings.Join(estimates, ", ")
			}
		}
	case "bytes":
		req := g(short + "_request")
		if req > number(old) && g(short+"_capped") > 0 {
			if n, e := UDP(g(short+"_peak_bps"), u.Mode); e == nil {
				return decimal(min(req, n)), "observed burst and socket request"
			}
		}
	case "cc":
		if g("local_tcp") > 0 && g("bbr_supported") > 0 && g("bbr_benefit") > 0 {
			return "bbr", "local TCP comparison"
		}
	case "probe":
		if g("local_tcp") > 0 && g("tcp_pmtu_failure") > 0 {
			return "1", "TCP PMTU failure"
		}
	case "queue":
		if g("queue_recoverable") > 0 && g("egress_backlog") > 0 {
			if st.queue == "cake" {
				if capacity := g("stable_egress_bps"); capacity > 0 && g("controlled_egress") > 0 {
					return "cake " + decimal(capacity), "verified stable egress"
				}
				return st.alternative, "unshaped fallback"
			}
			return st.queue, "egress queue delay"
		}
	case "count":
		if g(sp.Key+".pressure") > 0 && g(sp.Key+".required") > 0 {
			return decimal(g(sp.Key + ".required")), "observed resource pressure"
		}
	}
	return "", "insufficient evidence"
}

func Propose(s system.Snapshot, fs []diagnose.Finding, u Intent) ([]Decision, error) {
	if e := u.Validate(); e != nil {
		return nil, e
	}
	u.Mode = SelectMode(u.Mode, fs)
	var ds []Decision
	for _, sp := range registry {
		if (sp.Key == "no-udp") != (u.VPNUser != "") {
			continue
		}
		path := sp.Rule == "NAT-001" || sp.Rule == "NET-001" && sp.Kind == "ocserv"
		if u.Module != "" && u.Module != sp.Module && !(u.Module == "path" && path) {
			continue
		}
		instances := []system.Instance{{}}
		if sp.Kind == "ocserv" || sp.Kind == "systemd" {
			instances = s.Instances
			if len(instances) == 0 {
				instances = []system.Instance{{}}
			}
		}
		for _, i := range instances {
			scope := ScopeKey{Host: s.BootID, Namespace: s.Namespace, Service: i.Service, Config: i.Config}
			if sp.Key == "no-udp" {
				scope.MainConfig, scope.Config = i.Config, u.UserFile
			}
			if sp.Key == "fs.file-max" {
				scope.Namespace = ""
			}
			old := ""
			if m := s.Parameters[sp.Key]; m.Status == "valid" {
				old = m.Value
			}
			if sp.Kind == "ocserv" || sp.Kind == "systemd" {
				old = i.Settings[sp.Key]
			}
			if sp.Kind == "qdisc" {
				for _, dev := range s.Interfaces {
					if dev.Index > 0 && uint64(dev.Index) == metric(s, "egress_ifindex") {
						scope.Device = dev.Name
						scope.Index = dev.Index
						old = dev.Qdisc
						if dev.Name == u.Device {
							scope.Identity = u.TunnelIdentity
						}
					}
				}
			}
			d := Decision{Key: sp.Key, Scope: scope, Before: old, Target: old, Rule: sp.Rule, Activation: sp.Activation, Risk: sp.Risk, Recovery: "compare and restore", State: "skip"}
			d.Candidate, d.Reason = candidate(s, u, sp, old)
			v, explicit := u.Set[sp.Key]
			d.Explicit = explicit
			if explicit {
				d.Candidate = v
				d.Reason = "explicit trial"
				if sp.Kind == "qdisc" {
					if scope.Identity != "" && strings.HasPrefix(old, "cake ") {
						d.State, d.Reason = "blocked", "preserve existing CAKE policy"
					} else if scope.Identity != "" && strings.HasPrefix(v, "cake ") {
						rate := number(strings.TrimPrefix(v, "cake "))
						d.Reason = "aggregate TUN shaping, all flows share one rate"
						if u.AdaptiveFloor != 0 {
							d.Reason = fmt.Sprintf("adaptive CAKE %d..%d bit/s, %s outer TCP", u.AdaptiveFloor, rate, u.Service)
						}
						if old != "fq_codel" || u.Module != "queue" || !u.Dedicated || u.QueuePeak == 0 || rate%8 != 0 || rate > u.fqCapacity() {
							d.State, d.Reason = "blocked", "requires default TUN, dedicated egress and byte-aligned CAKE rate within capacity"
						}
					} else if v == "fq-auto" {
						d.Candidate, d.Reason = fqAuto(u, scope, old)
					} else if scope.Identity != "" || strings.HasPrefix(v, "fq maxrate ") {
						d.Reason = "manual tunnel control"
						if scope.Identity == "" || u.Module != "queue" || !u.Dedicated || u.QueuePeak == 0 || v != "fq" && (!strings.HasPrefix(v, "fq maxrate ") || number(strings.TrimPrefix(v, "fq maxrate ")) > u.fqCapacity()) {
							d.State = "blocked"
							d.Reason = "requires dedicated tunnel and bounded fq rate"
						}
					}
				}
			}
			switch {
			case slices.Contains(u.Exclude, sp.Key) || slices.Contains(u.Exclude, sp.Module) || path && slices.Contains(u.Exclude, "path"):
				d.Reason = "excluded"
			case sp.Key == "try-mtu-discovery" && d.Candidate != "false" && number(i.Settings["dpd"]) == 0:
				d.State = "blocked"
				d.Reason = "requires DPD"
			case sp.Kind == "ocserv" || sp.Kind == "systemd":
				if !i.Active || i.Service == "" || len(i.Candidates) > 1 || explicit && len(instances) > 1 {
					d.State = "blocked"
					d.Reason = "inactive or ambiguous service"
				}
			}
			if d.State == "skip" && d.Reason != "excluded" {
				switch {
				case v == "fq-auto" && d.Candidate == "":
				case old == "":
					d.State = "unsupported"
					d.Reason = "current value unknown"
				case sp.Explicit && !explicit:
					d.State = "keep"
					d.Reason = "explicit module and value required"
				case d.Candidate == "":
					d.State = "skip"
				case !sp.Valid(d.Candidate):
					d.State = "blocked"
					d.Reason = "outside supported range"
				case sp.Type == "vector" && (!sp.Valid(old) || strings.Join(strings.Fields(old)[:2], " ") != strings.Join(strings.Fields(d.Candidate)[:2], " ")):
					d.State = "blocked"
					d.Reason = "vector prefix changed"
				case old == d.Candidate || !explicit && sufficient(sp, old, d.Candidate):
					d.State = "keep"
				case sp.Kind == "qdisc" && (scope.Device == "" || metric(s, "queue_recoverable") == 0 || strings.HasPrefix(d.Candidate, "cake ") && (metric(s, "controlled_egress") == 0 || metric(s, "stable_egress_bps") == 0 || number(strings.TrimPrefix(d.Candidate, "cake ")) > metric(s, "stable_egress_bps"))):
					d.State = "blocked"
					d.Reason = "unverified queue or egress"
				case sp.Key == "mtu" && (metric(s, "path_verified") == 0 || number(d.Candidate) != metric(s, "negotiated_mtu")):
					d.State = "blocked"
					d.Reason = "unverified path MTU"
				case sp.Type == "cc" && d.Candidate == "bbr" && metric(s, "bbr_supported") == 0:
					d.State = "unsupported"
					d.Reason = "BBR unavailable"
				case explicit:
					d.State = "change"
					d.Target = d.Candidate
				default:
					d.State = "recommend"
					d.Reason += "; uncalibrated"
					for _, f := range fs {
						if f.ID == sp.Rule && (f.Confidence == "confirmed" || f.Confidence == "high" && sp.Risk == "low") && (i.Service == "" || i.Service == f.Scope) {
							d.Reason += "; " + f.Confidence
							break
						}
					}
				}
			}
			ds = append(ds, d)
		}
	}
	for _, key := range []string{"auth", "compression", "tls-priorities", "rx-data-per-sec", "tx-data-per-sec", "dtls-legacy"} {
		ds = append(ds, Decision{Key: key, State: "blocked", Reason: "protected policy"})
	}
	return ds, nil
}

func sufficient(sp Spec, old, target string) bool {
	switch sp.Type {
	case "vector":
		return number(strings.Fields(old)[2]) >= number(strings.Fields(target)[2])
	case "count", "bytes", "packets":
		return number(old) >= number(target)
	}
	return false
}

func (u Intent) fqCapacity() uint64 {
	if u.Download > 0 && (u.Egress == 0 || u.Download < u.Egress) {
		return u.Download
	}
	return u.Egress
}

func (b FQBaseline) Expires() time.Time { return b.Collected.Add(5 * time.Minute) }

func (b FQBaseline) Congested() bool {
	return b.LoadedMS >= max(15, .25*float64(b.RTT)/float64(time.Millisecond)) || b.Pressure && (b.Retrans >= .01 || b.Overflow >= .005)
}

func (b FQBaseline) PersistentPressure() bool {
	return b.Congested() && b.CongestedRounds >= 2 && b.CongestedRounds > b.Rounds/2
}

func fqAuto(u Intent, scope ScopeKey, old string) (string, string) {
	b := u.Baseline
	if b.Reason != "" {
		return "", b.Reason
	}
	if !u.Dedicated || u.QueuePeak == 0 || scope.Device != u.Device || scope.Identity == "" || !strings.HasPrefix(scope.Identity, scope.Host+"/"+scope.Namespace+"/") {
		return "", "requires a verified dedicated TUN and queue budget"
	}
	if b.Identity == "" || b.Identity != scope.Identity {
		return "", "missing or mismatched tunnel baseline"
	}
	if now := time.Now(); now.Before(b.Collected) || !now.Before(b.Expires()) {
		return "", "expired or future baseline"
	}
	if b.Flows != u.ActiveFlows || b.Flows == 0 {
		return "", "missing or mismatched active flows"
	}
	if u.RTT != 0 && u.RTT != b.RTT {
		return "", "conflicting RTT"
	}
	capacity := u.fqCapacity()
	bdp, e := BDP(capacity, b.Flows, b.RTT)
	if e != nil || b.BPS <= 0 {
		return "", "missing capacity, RTT or measured download goodput"
	}
	info := fmt.Sprintf("idle RTT %s, %d bit/s, %d flows, BDP %d B/flow, load +%.1f ms, congestion %d/%d", b.RTT, capacity, b.Flows, bdp, b.LoadedMS, b.CongestedRounds, b.Rounds)
	if b.CPU >= 90 {
		return "", info + ", CPU saturated"
	}
	if strings.HasPrefix(old, "fq maxrate ") {
		return "", info + ", preserve existing rate policy"
	}
	queued := b.PersistentPressure()
	underused := b.RTT >= 50*time.Millisecond && bdp >= 64<<10 && b.BPS < .85*float64(capacity)
	unfair := b.Flows > 1 && b.Fairness > 0 && b.Fairness < .85
	if !queued && !underused && !unfair {
		return "", info + ", no sustained queue pressure or high-BDP deficit"
	}
	// Bursts can overflow the outer queue without a client UDP overflow.
	// Leave room for DTLS framing, using declared capacity, not goodput.
	bursts := b.RTT >= 100*time.Millisecond && bdp >= 64<<10 && b.RetransRounds >= 2 && b.RetransRounds > b.Rounds/2 && b.BPS >= .5*float64(capacity)
	percent := uint64(99)
	switch {
	case bursts:
		info += fmt.Sprintf(", sustained retransmissions %d/%d", b.RetransRounds, b.Rounds)
		percent = 94
	case !queued || u.Mode == Throughput || b.BPS < .75*float64(capacity):
		return "fq", info + ", unshaped pacing"
	case u.Mode == Latency:
		percent = 96
	case u.Mode == Stability:
		percent = 97
		if !b.Pressure {
			return "fq", info + ", no correlated drops"
		}
	case u.Mode == Balanced:
		if b.LoadedMS >= 30 || b.Overflow >= .01 {
			percent = 98
		}
	}
	n, e := FQRate(capacity/100*percent+capacity%100*percent/100, b.Flows)
	if e != nil {
		return "", info + ", missing capacity or unsupported rate"
	}
	if float64(n)*float64(b.Flows) < .95*b.BPS {
		return "fq", info + ", rate below goodput floor"
	}
	return "fq maxrate " + decimal(n), info + ", " + decimal(percent) + "% per-flow trial"
}

// Forwarded TCP can arrive in bursts above the pacing rate. Allow up to
// four per-flow BDPs without increasing fq's aggregate packet limit.
func (u Intent) flowLimit(op Operation) uint64 {
	b := u.Baseline
	if op.Before != "fq_codel" || !strings.HasPrefix(op.Target, "fq maxrate ") || b.MTU == 0 {
		return 0
	}
	packets, err := ceil([]uint64{u.fqCapacity(), uint64(b.RTT), 4}, []uint64{b.Flows, 8e9, b.MTU})
	if err != nil {
		return 0
	}
	return min(1024, max(100, packets))
}

func (u Intent) MatchesFQTrial(op Operation) bool {
	target, _ := fqAuto(u, op.Scope, op.Before)
	return target != "" && target == op.Target && op.FlowLimit == u.flowLimit(op)
}
