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
	s := system.Snapshot{
		Instances: []system.Instance{{Active: true, Settings: map[string]string{"udp-port": "0", "dpd": "0", "try-mtu-discovery": "true"}}},
		NetworkSample: system.NetworkSample{
			Gauges: metrics{"nf_conntrack_count": value(950), "nf_conntrack_max": value(1000)},
		},
		Deltas: metrics{
			"cpu.total":       value(200),
			"cpu.steal":       value(50),
			"Tcp.RetransSegs": value(10),
			"Tcp.OutSegs":     value(100),
			"softnet.dropped": value(3),
		},
	}
	for _, id := range []string{"OCS-001", "CFG-002", "VPS-001", "TCP-001", "NIC-001", "CT-001"} {
		if !has(s, id, "") {
			t.Error(id)
		}
	}
}

func TestAmbiguousConfig(t *testing.T) {
	s := system.Snapshot{Instances: []system.Instance{{Active: true, Candidates: []string{"a", "b"}, Settings: map[string]string{"udp-port": "0"}}}}
	if has(s, "OCS-001", "") || !has(s, "CFG-001", "") {
		t.Fatal(Evaluate(s))
	}
}

func TestHostFindingConfidenceTiers(t *testing.T) {
	// TCP-001 stays medium below 10% or below 1000 out segments, and promotes to high at >=10% with >=1000 out segments.
	lowVolume := system.Snapshot{Deltas: metrics{"Tcp.RetransSegs": value(150), "Tcp.OutSegs": value(999)}}
	if !has(lowVolume, "TCP-001", "medium") {
		t.Fatalf("expected medium TCP-001 below 1000 segments, got %+v", Evaluate(lowVolume))
	}
	lowRatio := system.Snapshot{Deltas: metrics{"Tcp.RetransSegs": value(99), "Tcp.OutSegs": value(1000)}}
	if !has(lowRatio, "TCP-001", "medium") {
		t.Fatalf("expected medium TCP-001 at 9.9%% retrans, got %+v", Evaluate(lowRatio))
	}
	highTCP := system.Snapshot{Deltas: metrics{"Tcp.RetransSegs": value(100), "Tcp.OutSegs": value(1000)}}
	if !has(highTCP, "TCP-001", "high") {
		t.Fatalf("expected high TCP-001 at 10%% retrans and 1000 segments, got %+v", Evaluate(highTCP))
	}

	// NIC-001 promotes to high at >=10 softnet drops unless host CPU steal is >=10%.
	fewDrops := system.Snapshot{Deltas: metrics{"softnet.dropped": value(9), "cpu.total": value(100), "cpu.steal": value(0)}}
	if !has(fewDrops, "NIC-001", "medium") {
		t.Fatalf("expected medium NIC-001 below 10 drops, got %+v", Evaluate(fewDrops))
	}
	highSteal := system.Snapshot{Deltas: metrics{"softnet.dropped": value(25), "cpu.total": value(100), "cpu.steal": value(10)}}
	if !has(highSteal, "NIC-001", "medium") {
		t.Fatalf("expected medium NIC-001 under >=10%% CPU steal, got %+v", Evaluate(highSteal))
	}
	cleanDrops := system.Snapshot{Deltas: metrics{"softnet.dropped": value(10), "cpu.total": value(100), "cpu.steal": value(9)}}
	if !has(cleanDrops, "NIC-001", "high") {
		t.Fatalf("expected high NIC-001 with >=10 drops and <10%% steal, got %+v", Evaluate(cleanDrops))
	}
	noCPU := system.Snapshot{Deltas: metrics{"softnet.dropped": value(10)}}
	if !has(noCPU, "NIC-001", "high") {
		t.Fatalf("expected high NIC-001 when steal is absent and drops >=10, got %+v", Evaluate(noCPU))
	}
}
