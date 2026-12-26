package diagnose

import (
	"slices"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type metrics = map[string]system.Measurement[uint64]

func value(n uint64) system.Measurement[uint64] { return system.Valid("lab", n) }

func has(s system.Snapshot, id, confidence string) bool {
	for _, f := range Evaluate(s) {
		if f.ID == id && (confidence == "" || f.Confidence == confidence) {
			return true
		}
	}
	return false
}

func TestAttributedDrops(t *testing.T) {
	s := system.Snapshot{Deltas: metrics{"Udp.RcvbufErrors": value(10), "socket.1:20.drops": value(0), "cpu.total": value(100), "cpu.idle": value(75), "cpu.steal": value(0), "worker.1.busy_pct": value(15)}, Gauges: metrics{}}
	for _, p := range []string{"", "initial."} {
		s.Gauges[p+"socket.1:20.used"] = value(99)
		s.Gauges[p+"socket.1:20.limit"] = value(100)
	}
	if has(s, "UDP-001", "confirmed") {
		t.Fatal("unrelated drops")
	}
	s.Deltas["socket.1:20.drops"] = value(5)
	s.Instances = []system.Instance{{Service: "A", Active: true, Connections: []system.Connection{{PID: 2}}}}
	if has(s, "UDP-001", "") {
		t.Error("drops from another instance")
	}
	s.Instances[0].Connections[0].PID = 1
	s.Deltas["Udp.InDatagrams"] = value(990)
	if !has(s, "UDP-001", "confirmed") || !slices.Contains(Evaluate(s)[0].Evidence, "namespace_udp_overflow=1.00%") {
		t.Fatal(Evaluate(s))
	}
	s.Deltas["worker.1.busy_pct"] = value(99)
	if has(s, "UDP-001", "confirmed") || !has(s, "CPU-001", "") {
		t.Fatal(Evaluate(s))
	}
	for n, g := range map[int]string{5: "A+", 15: "A", 30: "B", 60: "C", 100: "D", 101: "F"} {
		if Grade(time.Duration(n)*time.Millisecond) != g {
			t.Fatal(n)
		}
	}
}

func TestLayerEvidence(t *testing.T) {
	if len(Evaluate(system.Snapshot{})) != 0 {
		t.Fatal("missing evidence")
	}
	s := system.Snapshot{Instances: []system.Instance{{Active: true, Settings: map[string]string{"udp-port": "0"}}}, Deltas: metrics{"cpu.total": value(200), "cpu.steal": value(50), "Tcp.RetransSegs": value(10), "Tcp.OutSegs": value(100)}, Paths: []system.Path{{Name: "B", Metrics: metrics{"bypass": value(1), "large_failures": value(3), "small_success": value(4), "dns_failures": value(2), "ip_success": value(3), "loaded_delta_ms": value(90), "queue_backlog_samples": value(3), "rate_recovery": value(1)}}}}
	for _, id := range []string{"CLI-001", "NET-001", "VPS-001", "QDS-001", "TCP-001", "OCS-001", "DNS-001"} {
		if !has(s, id, "") {
			t.Error(id)
		}
	}
	for k := range s.Paths[0].Metrics {
		s.Paths[0].Metrics[k] = value(0)
	}
	if has(s, "QDS-001", "") || has(s, "NET-001", "") || has(s, "DNS-001", "") {
		t.Fatal("false positive")
	}
}

func TestAmbiguousConfig(t *testing.T) {
	s := system.Snapshot{Instances: []system.Instance{{Active: true, Candidates: []string{"a", "b"}, Settings: map[string]string{"udp-port": "0"}}}}
	if has(s, "OCS-001", "") || !has(s, "CFG-001", "") {
		t.Fatal(Evaluate(s))
	}
}
