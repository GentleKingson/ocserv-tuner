package tuning

import (
	"slices"
	"strconv"
	"strings"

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
		}{{"CFG-002", Stability}, {"CT-001", Stability}, {"NIC-001", Latency}, {"TCP-001", Throughput}, {"UDP-001", Throughput}} {
			for _, f := range fs {
				if f.ID == r.id && (f.Confidence == "confirmed" || f.Confidence == "high") {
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

func delta(s system.Snapshot, k string) uint64 {
	if d := s.Deltas[k]; d.Status == "valid" {
		return d.Value
	}
	return 0
}

func decimal(n uint64) string { return strconv.FormatUint(n, 10) }

func hasFinding(fs []diagnose.Finding, id string) bool {
	for _, f := range fs {
		if f.ID == id {
			return true
		}
	}
	return false
}

func candidate(s system.Snapshot, fs []diagnose.Finding, inst system.Instance, u Intent, sp Spec, old string, tunnel bool) (string, string) {
	st := strategies[u.Mode]
	g := func(k string) uint64 { return metric(s, k) }
	short := strings.TrimPrefix(strings.TrimPrefix(sp.Key, "net.ipv4."), "net.core.")
	switch sp.Type {
	case "seconds":
		target := map[string]int{"dpd": st.dpd, "mobile-dpd": st.mobile, "switch-to-tcp-timeout": st.fallback}[sp.Key]
		if target > 0 {
			return decimal(uint64(target)), string(u.Mode) + " server profile"
		}
	case "bool":
		if sp.Key == "try-mtu-discovery" {
			return "true", "server PMTU discovery"
		}
	case "packets":
		if u.Download > 0 {
			mtu := int(number(inst.Settings["mtu"]))
			if mtu <= 0 {
				mtu = 1400
			}
			if n, e := Packets(u.Download, mtu, u.Mode); e == nil {
				return strconv.Itoa(n), "download × queue time / MTU"
			}
		}
	case "vector":
		b := u.Download
		if short == "tcp_rmem" {
			b = u.Upload
		}
		p := strings.Fields(old)
		if b > 0 && u.RTT > 0 && len(p) == 3 {
			flows := u.Clients
			if f := g("active_flows"); f > 0 {
				flows = f
			}
			if flows == 0 {
				flows = 4
			}
			if n, e := TCP(b, flows, u.RTT, u.Mode); e == nil {
				return strings.Join([]string{p[0], p[1], decimal(max(n, number(p[1])))}, " "), "per-flow BDP × coefficient"
			}
		}
	case "bytes":
		const maxSocketBuf = 16 << 20
		if peak := max(u.Download, u.Upload); peak > 0 {
			if n, e := UDP(peak, u.Mode); e == nil {
				return decimal(min(maxSocketBuf, max(n, 262144))), "DTLS burst window"
			}
		}
		if hasFinding(fs, "UDP-001") || delta(s, "Udp.RcvbufErrors") > 0 {
			cur := number(old)
			if cur > 0 && cur < maxSocketBuf {
				return decimal(min(maxSocketBuf, max(cur*2, 4<<20))), "observed UDP socket drops"
			}
		}
	case "cc":
		if g("bbr_supported") > 0 {
			return "bbr", "kernel supports BBR"
		}
	case "probe":
		if old == "0" {
			return "1", "enable TCP blackhole MTU probing"
		}
	case "queue":
		if !tunnel && g("queue_recoverable") > 0 {
			if st.queue == "cake" {
				if rate := g("stable_egress_bps") &^ 7; rate > 0 && g("controlled_egress") > 0 {
					return "cake " + decimal(rate), "verified stable egress"
				}
				return st.alternative, "unshaped fallback"
			}
			return st.queue, string(u.Mode) + " queue policy"
		}
	case "count":
		if g(sp.Key+".pressure") > 0 && g(sp.Key+".required") > 0 {
			return decimal(g(sp.Key + ".required")), "observed resource pressure"
		}
		switch sp.Key {
		case "net.netfilter.nf_conntrack_max":
			const maxConntrack = 1048576
			used, limit := g("nf_conntrack_count"), g("nf_conntrack_max")
			if limit == 0 {
				limit = number(old)
			}
			if limit > 0 && limit < maxConntrack && (hasFinding(fs, "CT-001") || float64(used)/float64(limit) >= 0.75) {
				return decimal(min(maxConntrack, max(limit*2, 262144))), "conntrack table utilization"
			}
		case "net.core.netdev_max_backlog":
			const maxBacklog = 16384
			cur := number(old)
			if cur < maxBacklog && (hasFinding(fs, "NIC-001") || delta(s, "softnet.dropped") > 0) {
				return decimal(min(maxBacklog, max(cur*2, 4096))), "observed softnet receive drops"
			}
		case "LimitNOFILE":
			const maxNoFile = 1048576
			if u.Clients > 0 {
				if u.Clients >= (maxNoFile-1024)/4 {
					return decimal(maxNoFile), "client file descriptor budget"
				}
				return decimal(max(4096, u.Clients*4+1024)), "client file descriptor budget"
			}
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
		if u.Module != "" && u.Module != sp.Module {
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
			d.Candidate, d.Reason = candidate(s, fs, i, u, sp, old, scope.Identity != "")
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
						if old != "fq_codel" || u.Module != "queue" || !u.Dedicated || u.QueuePeak == 0 || rate%8 != 0 || rate > u.fqCapacity() {
							d.State, d.Reason = "blocked", "requires default TUN, dedicated egress and byte-aligned CAKE rate within capacity"
						}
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
			case slices.Contains(u.Exclude, sp.Key) || slices.Contains(u.Exclude, sp.Module):
				d.Reason = "excluded"
			case sp.Key == "try-mtu-discovery" && d.Candidate != "false" && number(i.Settings["dpd"]) == 0:
				d.State = "blocked"
				d.Reason = "requires DPD"
			case sp.Kind == "ocserv" || sp.Kind == "systemd":
				if !i.Active || i.Service == "" || len(i.Candidates) > 1 || (explicit || u.ApplyRecommended) && len(instances) > 1 {
					d.State = "blocked"
					d.Reason = "inactive or ambiguous service"
				}
			}
			if d.State == "skip" && d.Reason != "excluded" {
				switch {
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
				case sp.Type == "cc" && d.Candidate == "bbr" && metric(s, "bbr_supported") == 0:
					d.State = "unsupported"
					d.Reason = "BBR unavailable"
				case explicit:
					d.State = "change"
					d.Target = d.Candidate
				default:
					d.State = "recommend"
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
