// Package diagnose evaluates a snapshot without reading or changing the host.
package diagnose

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type Finding struct {
	ID           string   `json:"id"`
	Layer        string   `json:"layer"`
	Scope        string   `json:"scope"`
	Severity     string   `json:"severity"`
	Confidence   string   `json:"confidence"`
	Evidence     []string `json:"evidence"`
	Exclusions   []string `json:"exclusions"`
	Impact       string   `json:"impact"`
	Candidates   []string `json:"candidates"`
	Verification string   `json:"verification"`
}

type observations map[string]system.Measurement[uint64]

func (m observations) positive(k string) bool { return m[k].Status == "valid" && m[k].Value > 0 }

func (m observations) ratio(a, b string) (float64, bool) {
	if !m.positive(b) || m[a].Status != "valid" {
		return 0, false
	}
	return float64(m[a].Value) / float64(m[b].Value), true
}

type findings []Finding

func (fs *findings) add(id, scope, severity, confidence string, evidence ...string) {
	rule := rules[id]
	*fs = append(*fs, Finding{id, rule.layer, scope, severity, confidence, evidence, []string{rule.exclude}, rule.impact, []string{rule.action}, rule.verify})
}

func Evaluate(s system.Snapshot) []Finding {
	fs := findings{}
	for _, p := range s.Paths {
		m := observations(p.Metrics)
		if m.positive("bypass") {
			fs.add("CLI-001", p.Name, "high", "high", "bypass")
		}
		if m.positive("large_failures") && m["large_failures"].Value >= 2 && m.positive("small_success") {
			fs.add("NET-001", p.Name, "high", "medium", "large_failures", "small_success")
		}
		if m.positive("dns_failures") && m.positive("ip_success") {
			fs.add("DNS-001", p.Name, "medium", "high", "dns_failures", "ip_success")
		}
		if m.positive("loaded_delta_ms") && m["loaded_delta_ms"].Value > 30 && m.positive("queue_backlog_samples") && m["queue_backlog_samples"].Value >= 2 && m.positive("rate_recovery") {
			fs.add("QDS-001", p.Name, "high", "high", fmt.Sprintf("delta=%dms", m["loaded_delta_ms"].Value), "queue_backlog_samples", "rate_recovery")
		}
	}
	workers := map[string]bool{}
	for _, i := range s.Instances {
		scope := i.Service
		if scope == "" {
			scope = i.Config
		}
		if len(i.Candidates) > 1 {
			fs.add("CFG-001", scope, "high", "confirmed", "multiple_config_paths")
			continue
		}
		if !i.Active {
			continue
		}
		if i.Settings["udp-port"] == "0" || i.Settings["no-udp"] == "true" {
			fs.add("OCS-001", scope, "high", "confirmed", "udp_disabled")
		}
		for _, c := range i.Connections {
			workers[strconv.Itoa(c.PID)] = true
			if c.Protocol == "failed" || c.Protocol == "fallback" || c.Protocol == "tls" {
				fs.add("OCS-001", fmt.Sprintf("%s/%d", scope, c.PID), "medium", "medium", c.Protocol)
			}
		}
		if i.Settings["dpd"] == "0" && i.Settings["try-mtu-discovery"] == "true" {
			fs.add("CFG-002", scope, "medium", "confirmed", "dpd=0")
		}
	}
	d, g := observations(s.Deltas), observations(s.Gauges)
	steal, hasSteal := d.ratio("cpu.steal", "cpu.total")
	if hasSteal && steal >= 0.1 {
		fs.add("VPS-001", "host", "medium", "medium", fmt.Sprintf("steal=%.1f%%", steal*100))
	}
	if ratio, ok := d.ratio("Tcp.RetransSegs", "Tcp.OutSegs"); ok && ratio >= 0.05 && d["Tcp.OutSegs"].Value >= 100 {
		fs.add("TCP-001", "host", "medium", "medium", fmt.Sprintf("retrans=%.1f%%", ratio*100))
	}
	if d.positive("softnet.dropped") {
		fs.add("NIC-001", "host", "medium", "medium", fmt.Sprintf("softnet.dropped=%d", d["softnet.dropped"].Value))
	}
	if ratio, ok := g.ratio("nf_conntrack_count", "nf_conntrack_max"); ok && ratio >= 0.9 {
		fs.add("CT-001", "host", "medium", "high", fmt.Sprintf("conntrack=%.1f%%", ratio*100))
	}
	idle, hasIdle := d.ratio("cpu.idle", "cpu.total")
	for key, v := range d {
		if !d.positive(key) {
			continue
		}
		if strings.HasPrefix(key, "worker.") && strings.HasSuffix(key, ".busy_pct") && v.Value >= 90 && workers[strings.TrimSuffix(strings.TrimPrefix(key, "worker."), ".busy_pct")] {
			fs.add("CPU-001", key, "high", "high", fmt.Sprintf("busy=%d%%", v.Value))
		}
		if !strings.HasPrefix(key, "socket.") || !strings.HasSuffix(key, ".drops") || !d.positive("Udp.RcvbufErrors") {
			continue
		}
		prefix := strings.TrimSuffix(key, ".drops")
		used, ok := g.ratio(prefix+".used", prefix+".limit")
		initial, prior := g.ratio("initial."+prefix+".used", "initial."+prefix+".limit")
		pid, _, _ := strings.Cut(strings.TrimPrefix(prefix, "socket."), ":")
		if !workers[pid] {
			continue
		}
		worker := d["worker."+pid+".busy_pct"]
		conf := "medium"
		if ok && prior && used >= 0.9 && initial >= 0.9 && hasIdle && idle > 0.1 && hasSteal && steal < 0.1 && worker.Status == "valid" && worker.Value < 90 {
			conf = "confirmed"
		}
		drops := d["Udp.RcvbufErrors"].Value
		evidence := []string{fmt.Sprintf("socket_drops=%d", v.Value), fmt.Sprintf("Udp.RcvbufErrors=%d", drops)}
		if in := d["Udp.InDatagrams"]; in.Status == "valid" {
			rate := float64(drops) / (float64(in.Value) + float64(drops))
			evidence = append(evidence, fmt.Sprintf("namespace_udp_overflow=%.2f%%", 100*rate))
		}
		fs.add("UDP-001", prefix, "high", conf, evidence...)
	}
	sort.Slice(fs, func(i, j int) bool {
		if fs[i].Scope == fs[j].Scope {
			return fs[i].ID < fs[j].ID
		}
		return fs[i].Scope < fs[j].Scope
	})
	return fs
}
