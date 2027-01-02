package tuning

import (
	"slices"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func TestApprovalReplansBudget(t *testing.T) {
	s := sample()
	s.Parameters["net.ipv4.tcp_wmem"] = system.Valid("test", "4096 16384 4194304")
	u := Intent{Mode: Throughput, Dedicated: true, Module: "transport", Download: 500000000, Upload: 100000000, RTT: 160 * time.Millisecond, Clients: 4, ApplyRecommended: true}
	build := func(headroom uint64) Plan {
		s.Host.Headroom.Value = headroom
		p, err := Build(s, nil, u)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := build(256<<20), build(192<<20)
	digest := a.ApprovalDigest("occtl")
	if a.Digest == b.Digest || a.Cost.Peak == 0 || !b.Approved("occtl", digest) || b.Approved("systemctl", digest) {
		t.Fatal(a.Operations, b.Operations, a.Cost)
	}
	low := build(4*a.Cost.Peak - 1)
	if len(low.Operations) != 0 || low.Approved("occtl", digest) || low.Approved("occtl", low.ApprovalDigest("occtl")) {
		t.Fatal(low.Operations)
	}
}

func TestSharedBudget(t *testing.T) {
	s := sample()
	s.Instances = append(s.Instances, system.Instance{Service: "other"})
	u := Intent{Mode: Throughput, MemoryBudget: 48 << 20, Clients: 2, Set: map[string]string{"net.ipv4.tcp_wmem": "4096 16384 31457280"}}
	a, e := Build(s, nil, u)
	if e != nil {
		t.Fatal(e)
	}
	slices.Reverse(s.Instances)
	b, e := Build(s, nil, u)
	if e != nil || len(a.Operations) != 1 || a.Cost.Peak != 48<<20 || a.Budget != 48<<20 || a.Digest != b.Digest {
		t.Fatal(a.Cost, a.Budget, a.Operations, e)
	}
	if _, e := order([]Operation{{Key: "a", DependsOn: []string{"b"}}, {Key: "b", DependsOn: []string{"a"}}}); e == nil {
		t.Fatal("cycle")
	}
	u.MemoryBudget--
	if _, e := Build(s, nil, u); e == nil {
		t.Fatal("explicit budget overrun")
	}
}

func TestRegistryBoundaries(t *testing.T) {
	for _, sp := range Specs() {
		t.Run(sp.Key, func(t *testing.T) {
			s := sample()
			s.Instances[0].Config = "/etc/ocserv.conf"
			for k, n := range map[string]uint64{"queue_recoverable": 1, "egress_ifindex": 2, "negotiated_mtu": 1400, "path_verified": 1, "bbr_supported": 1, "queue_peak_bytes": 1024, sp.Key + ".bytes_per_unit": 128} {
				s.Gauges[k] = system.Valid("test", n)
			}
			s.Interfaces = []system.Interface{{Name: "eth0", Index: 2, Qdisc: "fq"}}
			before, target := "100", "101"
			switch sp.Type {
			case "mtu":
				before, target = "1500", "1400"
			case "bool":
				before, target = "false", "true"
			case "vector":
				before, target = "1024 2048 4096", "1024 2048 8192"
			case "cc":
				before, target = "cubic", "bbr"
			case "probe", "bit":
				before, target = "0", "1"
			case "queue":
				before, target = "fq", "fq_codel"
			}
			s.Instances[0].Settings["dpd"] = "90"
			s.Instances[0].Settings[sp.Key] = before
			s.Parameters[sp.Key] = system.Valid("test", before)
			u := Intent{Module: sp.Module, Clients: 2, Set: map[string]string{sp.Key: target}}
			if sp.Key == "no-udp" {
				u.VPNUser, u.UserFile = "lab", "/etc/users/lab"
			}
			p, e := Build(s, nil, u)
			if e != nil || len(p.Operations) != 1 {
				t.Fatal(e, p.Operations)
			}
			u.Set[sp.Key] = before
			p, e = Build(s, nil, u)
			if e != nil || len(p.Operations) != 0 {
				t.Fatal(e, p.Operations)
			}
			u.Exclude = []string{sp.Key}
			if _, e = Build(s, nil, u); e == nil {
				t.Fatal("explicit conflict")
			}
		})
	}
}

func TestNoGlobalTransportOverride(t *testing.T) {
	u := Intent{Module: "ocserv", Set: map[string]string{"no-udp": "true"}}
	for _, user := range []string{"", ".", "..", "../lab", "lab/other", "/lab"} {
		u.VPNUser = user
		if err := u.Validate(); err == nil {
			t.Fatalf("accepted user %q", user)
		}
	}
	u.VPNUser = "lab"
	u.Set["dpd"] = "30"
	if err := u.Validate(); err == nil {
		t.Fatal("mixed global and user changes")
	}
}

func TestQueueRateBound(t *testing.T) {
	s := sample()
	for k, n := range map[string]uint64{"queue_recoverable": 1, "egress_ifindex": 2, "queue_peak_bytes": 1024, "controlled_egress": 1, "stable_egress_bps": 100000000} {
		s.Gauges[k] = system.Valid("test", n)
	}
	s.Interfaces = []system.Interface{{Name: "eth0", Index: 2, Qdisc: "fq"}}
	if _, e := Build(s, nil, Intent{Set: map[string]string{"qdisc": "cake 999999999"}}); e == nil {
		t.Fatal("rate exceeds verified egress")
	}
	s.Interfaces[0] = system.Interface{Name: "vpns0", Index: 2, Qdisc: "fq_codel"}
	u := Intent{Module: "queue", Device: "vpns0", Dedicated: true, TunnelIdentity: "boot/net/9", QueuePeak: 1024, Egress: 3000000, Set: map[string]string{"qdisc": "cake 2400000"}}
	if p, err := Build(s, nil, u); err != nil || len(p.Operations) != 1 || p.Operations[0].Target != "cake 2400000" {
		t.Fatal(p.Operations, err)
	}
	for _, rate := range []string{"cake 2400001", "cake 3000008"} {
		u.Set["qdisc"] = rate
		if _, err := Build(s, nil, u); err == nil {
			t.Fatal(rate)
		}
	}
	u.Set["qdisc"] = "cake 2400000"
	s.Interfaces[0].Qdisc = "fq"
	if _, err := Build(s, nil, u); err == nil {
		t.Fatal("replaced existing fq")
	}
}
