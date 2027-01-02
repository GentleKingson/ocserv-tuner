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
