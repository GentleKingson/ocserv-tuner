package tuning

import (
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/diagnose"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func TestServerDrivenRecommendations(t *testing.T) {
	s := sample()
	s.Instances[0].Config = "/etc/ocserv/ocserv.conf"
	s.Instances[0].Settings = map[string]string{
		"dpd":                   "120",
		"mobile-dpd":            "2400",
		"switch-to-tcp-timeout": "60",
		"try-mtu-discovery":     "false",
		"output-buffer":         "4",
		"mtu":                   "1400",
		"LimitNOFILE":           "1024",
	}
	s.Parameters = map[string]system.Measurement[string]{
		"net.ipv4.tcp_congestion_control": system.Valid("proc", "cubic"),
		"net.ipv4.tcp_mtu_probing":        system.Valid("proc", "0"),
		"net.ipv4.tcp_wmem":               system.Valid("proc", "4096 16384 4194304"),
		"net.ipv4.tcp_rmem":               system.Valid("proc", "4096 131072 6291456"),
		"net.core.rmem_max":               system.Valid("proc", "212992"),
		"net.core.wmem_max":               system.Valid("proc", "212992"),
		"net.netfilter.nf_conntrack_max":  system.Valid("proc", "65536"),
		"net.core.netdev_max_backlog":     system.Valid("proc", "1000"),
	}
	s.Gauges["bbr_supported"] = system.Valid("proc", uint64(1))
	s.Gauges["nf_conntrack_count"] = system.Valid("proc", uint64(55000))
	s.Gauges["nf_conntrack_max"] = system.Valid("proc", uint64(65536))
	s.Gauges["queue_recoverable"] = system.Valid("tc", uint64(1))
	s.Gauges["egress_ifindex"] = system.Valid("tc", uint64(2))
	s.Gauges["queue_peak_bytes"] = system.Valid("policy", uint64(1<<20))
	s.Gauges["net.netfilter.nf_conntrack_max.bytes_per_unit"] = system.Valid("policy", uint64(320))
	s.Gauges["net.core.netdev_max_backlog.bytes_per_unit"] = system.Valid("policy", uint64(256))
	s.Gauges["LimitNOFILE.bytes_per_unit"] = system.Valid("policy", uint64(1024))
	s.Deltas = map[string]system.Measurement[uint64]{
		"softnet.dropped": system.Valid("proc", uint64(5)),
	}
	s.Interfaces = []system.Interface{{Name: "eth0", Index: 2, Qdisc: "pfifo_fast"}}

	u := Intent{
		Mode:      Throughput,
		Dedicated: true,
		Download:  500_000_000,
		Upload:    100_000_000,
		RTT:       160 * time.Millisecond,
		Clients:   4,
	}

	// Default plan previews recommendations without creating executable operations.
	preview, err := Build(s, nil, u)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Operations) != 0 {
		t.Fatalf("preview without ApplyRecommended produced %d operations", len(preview.Operations))
	}
	byKey := map[string]Decision{}
	for _, d := range preview.Decisions {
		byKey[d.Key] = d
	}
	for key, want := range map[string]string{
		"dpd":                             "90",
		"mobile-dpd":                      "1800",
		"switch-to-tcp-timeout":           "25",
		"try-mtu-discovery":               "true",
		"net.ipv4.tcp_congestion_control": "bbr",
		"net.ipv4.tcp_mtu_probing":        "1",
		"net.ipv4.tcp_wmem":               "4096 16384 5000000",
		"qdisc":                           "fq",
		"net.netfilter.nf_conntrack_max":  "262144",
		"net.core.netdev_max_backlog":     "4096",
		"LimitNOFILE":                     "4096",
	} {
		d, ok := byKey[key]
		if !ok || d.State != "recommend" || d.Candidate != want {
			t.Errorf("%s: got state=%q candidate=%q reason=%q, want recommend %q", key, d.State, d.Candidate, d.Reason, want)
		}
	}
	// Existing tcp_rmem ceiling (6291456) exceeds computed 1000000 and must be kept.
	if d := byKey["net.ipv4.tcp_rmem"]; d.State != "keep" {
		t.Errorf("tcp_rmem should be kept when already larger: %+v", d)
	}

	// ApplyRecommended promotes budget-safe recommendations to Operations.
	u.ApplyRecommended = true
	u.MemoryBudget = 256 << 20
	applied, err := Build(s, nil, u)
	if err != nil {
		t.Fatal(err)
	}
	ops := map[string]string{}
	for _, op := range applied.Operations {
		ops[op.Key] = op.Target
	}
	for _, required := range []string{"dpd", "try-mtu-discovery", "net.ipv4.tcp_congestion_control", "net.ipv4.tcp_mtu_probing", "net.ipv4.tcp_wmem", "qdisc"} {
		if ops[required] == "" {
			t.Errorf("expected operation for %s, got ops=%v", required, ops)
		}
	}
}

func TestUDPBufferDropsFallback(t *testing.T) {
	s := sample()
	s.Parameters["net.core.rmem_max"] = system.Valid("proc", "212992")
	s.Deltas = map[string]system.Measurement[uint64]{"Udp.RcvbufErrors": system.Valid("proc", uint64(12))}
	fs := []diagnose.Finding{{ID: "UDP-001", Confidence: "confirmed"}}
	ds, err := Propose(s, fs, Intent{Mode: Auto, Module: "transport"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Key == "net.core.rmem_max" {
			if d.State != "recommend" || d.Candidate != "4194304" {
				t.Fatalf("unexpected rmem_max decision: %+v", d)
			}
			return
		}
	}
	t.Fatal("missing rmem_max decision")
}

func TestRecommendedMultiInstanceBlocked(t *testing.T) {
	s := sample()
	s.Instances = []system.Instance{
		{Service: "ocserv-a.service", Config: "/etc/ocserv/a.conf", Active: true, Settings: map[string]string{"dpd": "120", "try-mtu-discovery": "false"}},
		{Service: "ocserv-b.service", Config: "/etc/ocserv/b.conf", Active: true, Settings: map[string]string{"dpd": "120", "try-mtu-discovery": "false"}},
	}
	p, err := Build(s, nil, Intent{Mode: Stability, ApplyRecommended: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range p.Operations {
		if op.Kind == "ocserv" || op.Kind == "systemd" {
			t.Fatalf("multi-instance ocserv/systemd operation should be blocked: %+v", op)
		}
	}
	// Selecting a single service allows ApplyRecommended to emit ocserv operations.
	s.Instances = s.Instances[:1]
	p, err = Build(s, nil, Intent{Mode: Stability, ApplyRecommended: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Operations) == 0 {
		t.Fatal("expected single-instance ocserv recommendations to promote")
	}
}

func TestRecommendedQueueAndOverflowGuards(t *testing.T) {
	s := sample()
	s.Interfaces = []system.Interface{{Name: "vpns0", Index: 2, Qdisc: "fq_codel"}}
	s.Gauges["queue_recoverable"] = system.Valid("tc", uint64(1))
	s.Gauges["egress_ifindex"] = system.Valid("tc", uint64(2))
	s.Gauges["queue_peak_bytes"] = system.Valid("policy", uint64(1<<20))
	s.Gauges["controlled_egress"] = system.Valid("policy", uint64(3_000_005))
	s.Gauges["stable_egress_bps"] = system.Valid("policy", uint64(3_000_005))

	// TUN device must never receive non-explicit qdisc recommendations.
	p, err := Build(s, nil, Intent{
		Mode: Latency, Module: "queue", Device: "vpns0", Dedicated: true,
		TunnelIdentity: "boot/net/9", QueuePeak: 1 << 20, Egress: 3_000_005, ApplyRecommended: true,
	})
	if err != nil || len(p.Operations) != 0 {
		t.Fatalf("expected TUN queue to be skipped by --recommended, got ops=%+v err=%v", p.Operations, err)
	}

	// Physical egress device aligns CAKE rate down to a multiple of 8 bit/s.
	s.Interfaces[0] = system.Interface{Name: "eth0", Index: 2, Qdisc: "pfifo_fast"}
	p, err = Build(s, nil, Intent{
		Mode: Latency, Module: "queue", Device: "eth0", Dedicated: true,
		QueuePeak: 1 << 20, Egress: 3_000_005, ApplyRecommended: true,
	})
	if err != nil || len(p.Operations) != 1 || p.Operations[0].Target != "cake 3000000" {
		t.Fatalf("expected 8-bit-aligned CAKE recommendation, got ops=%+v err=%v", p.Operations, err)
	}

	// Extreme uint64 counters and client counts must not wrap around.
	s.Instances[0].Settings["LimitNOFILE"] = "1024"
	s.Parameters["net.netfilter.nf_conntrack_max"] = system.Valid("proc", "65536")
	s.Gauges["nf_conntrack_count"] = system.Valid("proc", ^uint64(0)/2)
	s.Gauges["nf_conntrack_max"] = system.Valid("proc", ^uint64(0))
	ds, err := Propose(s, nil, Intent{Mode: Balanced, Module: "resource", Clients: ^uint64(0)})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		switch d.Key {
		case "LimitNOFILE":
			if d.Candidate != "1048576" {
				t.Fatalf("LimitNOFILE overflowed or was not capped: %+v", d)
			}
		case "net.netfilter.nf_conntrack_max":
			if d.Candidate != "" {
				t.Fatalf("50%% conntrack ratio should not trigger expansion: %+v", d)
			}
		}
	}
}

func TestAutoModeDiagnoseRouting(t *testing.T) {
	med := system.Snapshot{
		Deltas: map[string]system.Measurement[uint64]{
			"Tcp.RetransSegs": system.Valid("proc", uint64(50)),
			"Tcp.OutSegs":     system.Valid("proc", uint64(500)),
			"softnet.dropped": system.Valid("proc", uint64(5)),
		},
	}
	if m := SelectMode(Auto, diagnose.Evaluate(med)); m != Balanced {
		t.Fatalf("medium TCP/NIC findings should stay balanced, got %s", m)
	}
	highTCP := system.Snapshot{
		Deltas: map[string]system.Measurement[uint64]{
			"Tcp.RetransSegs": system.Valid("proc", uint64(100)),
			"Tcp.OutSegs":     system.Valid("proc", uint64(1000)),
		},
	}
	if m := SelectMode(Auto, diagnose.Evaluate(highTCP)); m != Throughput {
		t.Fatalf("high TCP-001 should select throughput, got %s", m)
	}
	highBoth := system.Snapshot{
		Deltas: map[string]system.Measurement[uint64]{
			"Tcp.RetransSegs": system.Valid("proc", uint64(150)),
			"Tcp.OutSegs":     system.Valid("proc", uint64(1000)),
			"softnet.dropped": system.Valid("proc", uint64(10)),
			"cpu.total":       system.Valid("proc", uint64(100)),
			"cpu.steal":       system.Valid("proc", uint64(0)),
		},
	}
	if m := SelectMode(Auto, diagnose.Evaluate(highBoth)); m != Latency {
		t.Fatalf("high NIC-001 should take precedence over TCP-001 and select latency, got %s", m)
	}
}

func TestDefaultUnitBytesAndDedicatedGate(t *testing.T) {
	s := sample()
	s.Host.Headroom.Value = 1 << 30
	delete(s.Gauges, "impact_known")
	s.Instances[0].Config = "/etc/ocserv/ocserv.conf"
	s.Instances[0].Settings = map[string]string{"dpd": "90", "LimitNOFILE": "1024"}
	s.Parameters = map[string]system.Measurement[string]{
		"net.ipv4.tcp_congestion_control": system.Valid("proc", "cubic"),
		"net.netfilter.nf_conntrack_max":  system.Valid("proc", "65536"),
		"net.core.netdev_max_backlog":     system.Valid("proc", "1000"),
		"net.core.somaxconn":              system.Valid("proc", "128"),
	}
	s.Gauges["bbr_supported"] = system.Valid("proc", uint64(1))
	s.Gauges["nf_conntrack_count"] = system.Valid("proc", uint64(55000))
	s.Gauges["nf_conntrack_max"] = system.Valid("proc", uint64(65536))
	s.Gauges["net.core.somaxconn.pressure"] = system.Valid("proc", uint64(1))
	s.Gauges["net.core.somaxconn.required"] = system.Valid("proc", uint64(512))
	s.Deltas = map[string]system.Measurement[uint64]{"softnet.dropped": system.Valid("proc", uint64(12))}

	// Without Dedicated or impact_known, sysctls block with an actionable message while LimitNOFILE still passes using default unit bytes.
	blocked, err := Build(s, nil, Intent{Mode: Balanced, Clients: 1000, MemoryBudget: 128 << 20, ApplyRecommended: true})
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]Decision{}
	for _, d := range blocked.Decisions {
		byKey[d.Key] = d
	}
	if d := byKey["net.ipv4.tcp_congestion_control"]; d.State != "blocked" || d.Reason != "requires --dedicated-host or dedicated_host policy" {
		t.Fatalf("unexpected non-dedicated sysctl decision: %+v", d)
	}
	if d := byKey["LimitNOFILE"]; d.State != "change" || d.Cost.Peak != (5024-1024)*1024 {
		t.Fatalf("expected LimitNOFILE to use 1024B default unit cost, got %+v", d)
	}

	// With Dedicated: true, default unit bytes unlock conntrack/backlog/LimitNOFILE while non-default somaxconn stays blocked.
	allowed, err := Build(s, nil, Intent{Mode: Balanced, Dedicated: true, Clients: 1000, MemoryBudget: 128 << 20, ApplyRecommended: true})
	if err != nil {
		t.Fatal(err)
	}
	byKey = map[string]Decision{}
	for _, d := range allowed.Decisions {
		byKey[d.Key] = d
	}
	if d := byKey["net.ipv4.tcp_congestion_control"]; d.State != "change" || d.Target != "bbr" {
		t.Fatalf("expected BBR to promote with Dedicated, got %+v", d)
	}
	if d := byKey["net.netfilter.nf_conntrack_max"]; d.State != "change" || d.Cost.Peak != (262144-65536)*320 {
		t.Fatalf("expected nf_conntrack_max to use 320B default unit cost, got %+v", d)
	}
	if d := byKey["net.core.netdev_max_backlog"]; d.State != "change" || d.Cost.Peak != (4096-1000)*2048 {
		t.Fatalf("expected netdev_max_backlog to use 2048B default unit cost, got %+v", d)
	}
	if d := byKey["net.core.somaxconn"]; d.State != "blocked" || d.Reason != "unknown resource impact" {
		t.Fatalf("expected somaxconn without bytes_per_unit to stay blocked, got %+v", d)
	}

	// Explicit UnitBytes overrides the built-in default unit cost.
	override, err := Build(s, nil, Intent{
		Mode: Balanced, Dedicated: true, Clients: 1000, MemoryBudget: 128 << 20, ApplyRecommended: true,
		UnitBytes: map[string]uint64{"net.core.netdev_max_backlog": 512},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range override.Decisions {
		if d.Key == "net.core.netdev_max_backlog" {
			if d.State != "change" || d.Cost.Peak != (4096-1000)*512 {
				t.Fatalf("expected explicit UnitBytes override to apply, got %+v", d)
			}
			return
		}
	}
	t.Fatal("missing netdev_max_backlog decision")
}
