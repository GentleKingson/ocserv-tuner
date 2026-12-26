package tuning

import (
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/diagnose"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func sample() system.Snapshot {
	s := system.Snapshot{Schema: 1, BootID: "boot", Host: system.HostInfo{Headroom: system.Valid("test", uint64(256<<20)), CPUQuota: system.Valid("test", 2.0)}, Instances: []system.Instance{{Service: "ocserv.service", Active: true, Settings: map[string]string{"dpd": "0", "try-mtu-discovery": "false", "keepalive": "200"}}}}
	s.Namespace = "net"
	s.Gauges = map[string]system.Measurement[uint64]{}
	s.Parameters = map[string]system.Measurement[string]{"net.ipv4.tcp_wmem": system.Valid("test", "4096 16384 6291456")}
	for _, k := range []string{"local_tcp", "tcp_wmem_limited", "cpu_safe", "memory_safe", "impact_known"} {
		s.Gauges[k] = system.Valid("test", uint64(1))
	}
	s.Gauges["active_flows"] = system.Valid("test", uint64(4))
	return s
}

func TestModeEvidence(t *testing.T) {
	s := sample()
	f := []diagnose.Finding{{ID: "QDS-001", Confidence: "confirmed"}, {ID: "NAT-001", Confidence: "confirmed"}}
	if SelectMode(Auto, f) != Stability {
		t.Fatal("mode")
	}
	ds, e := Propose(s, f, Intent{Mode: Throughput, Download: 500000000, RTT: 160 * time.Millisecond})
	if e != nil {
		t.Fatal(e)
	}
	found := map[string]Decision{}
	for _, d := range ds {
		found[d.Key] = d
	}
	if d := found["net.ipv4.tcp_wmem"]; d.State != "keep" || d.Candidate != "4096 16384 5000000" {
		t.Fatal(d)
	}
	if found["try-mtu-discovery"].State != "blocked" || found["auth"].State != "blocked" {
		t.Fatal(found["auth"], found["try-mtu-discovery"])
	}
	for _, k := range []string{"auth", "keepalive", "net.ipv4.tcp_sack"} {
		if _, e := Propose(s, nil, Intent{Set: map[string]string{k: "1"}}); e == nil {
			t.Fatal(k)
		}
	}
}

func TestQueueConcreteMaxrate(t *testing.T) {
	spec, _ := Lookup("qdisc")
	for rate, valid := range map[string]bool{"8": true, "240000000": true, "34359738352": true, "0": false, "9": false, "34359738360": false, "34359738368": false, "240000000bit": false, " 8": false} {
		if spec.Valid("fq maxrate "+rate) != valid {
			t.Errorf("unexpected validity for %q", rate)
		}
	}
}
