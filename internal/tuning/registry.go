package tuning

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type FQBaseline struct {
	Identity, Peer, Source, Reason string
	Collected                      time.Time
	Flows, MTU                     uint64
	RTT                            time.Duration
	Pressure                       bool
	BPS, LoadedMS, Fairness        float64
	Retrans, Overflow, CPU         float64
	Rounds, CongestedRounds        int
	RetransRounds                  int
}

type Intent struct {
	AdaptiveFloor  uint64            `json:"adaptive_floor_bps,omitempty"`
	Service        string            `json:"-"`
	Port           string            `json:"-"`
	VPNUser        string            `json:"vpn_user,omitempty"`
	UserFile       string            `json:"-"`
	ActiveFlows    uint64            `json:"active_flows,omitempty"`
	TunnelIdentity string            `json:"-"`
	Baseline       FQBaseline        `json:"-"`
	Dedicated      bool              `json:"dedicated_host"`
	Device         string            `json:"device"`
	Egress         uint64            `json:"controlled_egress_bps"`
	QueuePeak      uint64            `json:"queue_peak_bytes"`
	UnitBytes      map[string]uint64 `json:"bytes_per_unit"`
	Mode           Mode              `json:"mode"`
	Module         string            `json:"module"`
	Exclude        []string          `json:"exclude"`
	Set            map[string]string `json:"set"`
	Download       uint64            `json:"download"`
	Upload         uint64            `json:"upload"`
	RTT            time.Duration     `json:"rtt"`
	Clients        uint64            `json:"clients"`
	MemoryBudget   uint64            `json:"memory_budget"`
}
type ScopeKey struct {
	Host       string `json:"host"`
	Namespace  string `json:"namespace,omitempty"`
	Device     string `json:"device,omitempty"`
	Index      int    `json:"ifindex,omitempty"`
	Identity   string `json:"identity,omitempty"`
	Service    string `json:"service,omitempty"`
	Config     string `json:"config,omitempty"`
	MainConfig string `json:"main_config,omitempty"`
}
type Spec struct {
	Key, Module, Kind, Type, Rule, Activation, Risk string
	Explicit                                        bool
}
type Decision struct {
	Key        string   `json:"key"`
	Scope      ScopeKey `json:"scope"`
	Before     string   `json:"before"`
	Candidate  string   `json:"candidate"`
	Target     string   `json:"target"`
	State      string   `json:"state"`
	Reason     string   `json:"reason"`
	Rule       string   `json:"rule"`
	Risk       string   `json:"risk"`
	Activation string   `json:"activation"`
	Recovery   string   `json:"recovery"`
	Cost       Cost     `json:"cost"`
	Explicit   bool     `json:"explicit"`
	DependsOn  []string `json:"depends_on,omitempty"`
}
type Cost struct {
	Immediate uint64 `json:"immediate"`
	Expected  uint64 `json:"expected"`
	Peak      uint64 `json:"peak"`
}

var registry = []Spec{
	{"no-udp", "ocserv", "ocserv", "bool", "", "new-connection", "high", true},
	{"mtu", "ocserv", "ocserv", "mtu", "NET-001", "new-connection", "high", false},
	{"try-mtu-discovery", "ocserv", "ocserv", "bool", "NET-001", "new-connection", "medium", false},
	{"dpd", "ocserv", "ocserv", "seconds", "NAT-001", "reload", "medium", false},
	{"mobile-dpd", "ocserv", "ocserv", "seconds", "NAT-001", "reload", "medium", false},
	{"switch-to-tcp-timeout", "ocserv", "ocserv", "seconds", "NAT-001", "new-connection", "medium", false},
	{"output-buffer", "ocserv", "ocserv", "packets", "OUT-001", "new-connection", "medium", false},
	{"keepalive", "ocserv", "ocserv", "seconds", "", "reload", "medium", true},
	{"net.ipv4.tcp_rmem", "transport", "sysctl", "vector", "TCP-001", "runtime", "high", false},
	{"net.ipv4.tcp_wmem", "transport", "sysctl", "vector", "TCP-001", "runtime", "high", false},
	{"net.core.rmem_max", "transport", "sysctl", "bytes", "UDP-001", "runtime", "high", false},
	{"net.core.wmem_max", "transport", "sysctl", "bytes", "UDP-001", "runtime", "high", false},
	{"net.ipv4.tcp_congestion_control", "transport", "sysctl", "cc", "TCP-001", "new-connection", "high", false},
	{"net.ipv4.tcp_mtu_probing", "transport", "sysctl", "probe", "NET-001", "runtime", "high", false},
	{"net.ipv4.udp_rmem_min", "transport", "sysctl", "bytes", "", "runtime", "high", true},
	{"net.ipv4.tcp_slow_start_after_idle", "transport", "sysctl", "bit", "", "runtime", "high", true},
	{"qdisc", "queue", "qdisc", "queue", "QDS-001", "runtime", "high", false},
	{"LimitNOFILE", "resource", "systemd", "count", "FD-001", "restart", "high", false},
	{"net.netfilter.nf_conntrack_max", "resource", "sysctl", "count", "CT-001", "runtime", "high", false},
	{"net.core.netdev_max_backlog", "resource", "sysctl", "count", "NIC-001", "runtime", "high", false},
	{"net.core.netdev_budget", "resource", "sysctl", "count", "IRQ-001", "runtime", "high", false},
	{"net.core.netdev_budget_usecs", "resource", "sysctl", "count", "IRQ-001", "runtime", "high", false},
	{"net.core.somaxconn", "resource", "sysctl", "count", "SYN-001", "runtime", "high", false},
	{"net.ipv4.tcp_max_syn_backlog", "resource", "sysctl", "count", "SYN-001", "runtime", "high", false},
	{"fs.file-max", "resource", "sysctl", "count", "", "runtime", "high", true},
}

func Lookup(k string) (Spec, bool) {
	for _, s := range registry {
		if s.Key == k {
			return s, true
		}
	}
	return Spec{}, false
}
func Specs() []Spec { return slices.Clone(registry) }
func number(s string) uint64 {
	v, e := strconv.ParseUint(s, 10, 63)
	if e != nil {
		return 0
	}
	return v
}
func (s Spec) Valid(v string) bool {
	n := number(v)
	switch s.Type {
	case "mtu":
		return n >= 576 && n <= 65535
	case "bool":
		return v == "true" || v == "false"
	case "probe":
		return v == "0" || v == "1" || v == "2"
	case "bit":
		return v == "0" || v == "1"
	case "cc":
		return v == "bbr" || v == "cubic"
	case "queue":
		if rate, ok := strings.CutPrefix(v, "fq maxrate "); ok {
			n := number(rate)
			return n > 0 && n%8 == 0 && n < 34359738360
		}
		return v == "fq" || v == "fq_codel" || strings.HasPrefix(v, "cake ") && number(v[5:]) > 0
	case "packets":
		return n > 0 && n <= 128
	case "vector":
		p := strings.Fields(v)
		return len(p) == 3 && strings.Join(p, " ") == v && number(p[0]) > 0 && number(p[0]) <= number(p[1]) && number(p[1]) <= number(p[2]) && number(p[2]) <= 1<<31-1
	}
	return n > 0 && n <= 1<<31-1
}
func (u Intent) CAKECeiling() uint64 {
	rate, ok := strings.CutPrefix(u.Set["qdisc"], "cake ")
	if !ok {
		return 0
	}
	return number(rate)
}

func (u Intent) Validate() error {
	if u.AdaptiveFloor != 0 && (u.Module != "queue" || !u.Dedicated || u.Device == "" || u.AdaptiveFloor%8 != 0 || u.AdaptiveFloor >= u.CAKECeiling() || u.CAKECeiling()%8 != 0 || u.CAKECeiling() > u.Egress) {
		return fmt.Errorf("adaptive CAKE requires a dedicated queue and byte-aligned floor < ceiling <= egress")
	}
	if u.VPNUser != "" || u.Set["no-udp"] != "" {
		if u.Set["no-udp"] == "" || len(u.Set) != 1 || !filepath.IsLocal(u.VPNUser) || filepath.Base(u.VPNUser) != u.VPNUser || u.VPNUser == "." || strings.ContainsAny(u.VPNUser, "\x00\r\n") {
			return fmt.Errorf("no-udp requires a single VPN user and a separate plan")
		}
	}
	if _, ok := strategies[u.Mode]; !ok && u.Mode != "" && u.Mode != Auto || u.RTT < 0 || !slices.Contains([]string{"", "path", "ocserv", "transport", "queue", "resource"}, u.Module) {
		return errRange
	}
	for _, k := range u.Exclude {
		if _, ok := Lookup(k); !ok && !slices.Contains([]string{"ocserv", "transport", "queue", "resource", "path"}, k) {
			return fmt.Errorf("unknown exclusion %q", k)
		}
	}
	for k, v := range u.Set {
		s, ok := Lookup(k)
		auto := k == "qdisc" && v == "fq-auto" && u.Module == "queue"
		if !ok || !auto && !s.Valid(v) || s.Explicit && u.Module != s.Module || u.Module != "" && u.Module != s.Module || slices.Contains(u.Exclude, k) || slices.Contains(u.Exclude, s.Module) {
			return fmt.Errorf("invalid or conflicting override %q", k)
		}
	}
	return nil
}
