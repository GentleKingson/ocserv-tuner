package autotune

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

func TestQueueAdmission(t *testing.T) {
	var e engine
	e.at = time.Unix(1, 0)
	h := system.HostInfo{Headroom: system.Valid("test", uint64(0))}
	for count, minBytes := range map[uint64]uint64{1: 139810134, 2: 279620267, 5: 699050667, 6: 838860800} {
		h.Headroom.Value = minBytes - 1
		if err := e.checkAdmission(e.at, h, count*20<<20); err == nil || !strings.Contains(err.Error(), "insufficient queue budget") {
			t.Fatal(count, err)
		}
		h.Headroom.Value++
		if err := e.checkAdmission(e.at, h, count*20<<20); err != nil {
			t.Fatal(count, err)
		}
	}
	h.Headroom.Value = math.MaxUint64
	if err := e.checkAdmission(e.at, h, 2767011611056432742); err != nil {
		t.Fatal(err)
	}
	if e.checkAdmission(e.at.Add(2*time.Second+1), h, 20<<20) == nil {
		t.Fatal("accepted stale CPU and pressure")
	}
	links := map[string]linkStats{"a": {index: 1, mtu: 1500}, "b": {index: 2, mtu: 9000}}
	managed := map[string]transaction.AutoTarget{"a": {Index: 1, Unlimited: true}}
	q := queue{Root: true, Kind: "cake", Handle: "7f01:", MemoryLimit: new(uint64(24 << 20)), MemoryPeak: new(uint64(66 << 20))}
	queues := map[string]queue{"a": q, "other": q}
	target := transaction.AutoTarget{Index: 2, Unlimited: true}
	for _, limit := range []uint64{24 << 20, 8 << 20, 4 << 20, 0, math.MaxUint64} {
		*q.MemoryLimit = limit
		bytes, err := queueBudget(managed, "b", target, links, queues)
		if limit == 0 || limit == math.MaxUint64 {
			if err == nil {
				t.Fatal("invalid limit", limit)
			}
		} else if err != nil || bytes != max(limit, 8<<20)+(2<<20)+(10<<20) {
			t.Fatal(limit, bytes, err)
		}
	}
	delete(queues, "a")
	if _, err := queueBudget(managed, "b", target, links, queues); err == nil {
		t.Fatal("missing limit")
	}
	delete(managed, "a")
	if n, err := queueBudget(managed, "b", target, links, queues); err != nil || n != 10<<20 {
		t.Fatal(n, err)
	}
	links["b"] = linkStats{index: 3, mtu: 1500}
	if _, err := queueBudget(managed, "b", target, links, queues); err == nil {
		t.Fatal("reused device name")
	}
}

func TestResourceWindows(t *testing.T) {
	var e engine
	g := map[string]system.Measurement[uint64]{}
	h := system.HostInfo{Headroom: system.Valid("test", uint64(1)), CPUQuota: system.Valid("test", 1.0), Gauges: g}
	g["hard_headroom_bytes"] = h.Headroom
	g["events/parent/oom"] = system.Valid("test", uint64(43))
	g["events/service/max"] = system.Valid("test", uint64(0))
	step := func(second int, host, local uint64, reason string, stop bool) {
		t.Helper()
		g["memory_pressure_us"] = system.Valid("test", host)
		g["service_pressure_us"] = system.Valid("test", local)
		e.update(time.Unix(int64(second), 0), uint64(second), uint64(10*second), h, "")
		if e.resources.Stop != stop || !strings.HasPrefix(e.resources.Reason, reason) || reason == "" && e.resources.Reason != "" {
			t.Fatalf("t=%d: %+v", second, e.resources)
		}
	}
	step(1, 0, 0, "memory PSI", true)
	step(2, 50000, 50000, "memory PSI", true)
	step(3, 99999, 99999, "", false)
	if e.checkAdmission(e.at, h, 20<<20) == nil || e.resources.Reason != "" {
		t.Fatal("admission affected running queue")
	}
	step(5, 199999, 99999, "memory pressure", false)
	step(7, 199999, 299999, "memory pressure", false)
	step(8, 199999, 499999, "memory pressure", false)
	step(9, 199999, 499999, "sustained", true)
	step(10, 199999, 499999, "sustained", true)
	step(11, 199999, 499999, "", false)
	h.Headroom.Value = 0
	step(12, 199999, 499999, "memory.high", false)
	g["hard_headroom_bytes"] = h.Headroom
	step(13, 199999, 499999, "hard memory", true)
	h.Headroom.Value = 1
	g["hard_headroom_bytes"] = h.Headroom
	g["events/parent/oom"] = system.Valid("test", uint64(44))
	step(14, 199999, 499999, "cgroup OOM", true)
	step(15, 199999, 499999, "", false)
	step(16, 200005, 499999, "", false)
	step(17, 200004, 499999, "memory PSI", true)
	step(19, 200004, 499999, "", false)
	g["events/service/max"] = system.Valid("test", uint64(1))
	step(20, 200004, 499999, "cgroup high/max", false)
	step(21, 200004, 499999, "", false)
	step(24, 200004, 499999, "memory PSI", true)
}

func TestResourceSamplingJitter(t *testing.T) {
	var e engine
	start := time.Unix(1, 0)
	quiet := system.Valid("test", uint64(1))
	g := map[string]system.Measurement[uint64]{"hard_headroom_bytes": quiet, "memory_pressure_us": quiet}
	h := system.HostInfo{Headroom: quiet, CPUQuota: system.Valid("test", 1.0), Gauges: g}
	e.update(start, 1, 10, h, "")
	e.update(start.Add(time.Second), 2, 20, h, "")
	g["memory_pressure_us"] = system.Valid("test", uint64(120001))
	e.update(start.Add(2500*time.Millisecond), 3, 30, h, "")
	if e.resources.Reason != "" || *e.resources.PressurePct != 4.8 {
		t.Fatal(e.resources)
	}
	g["memory_pressure_us"] = system.Measurement[uint64]{Status: "failed"}
	const vm = "pgscan_direct 34\npswpout 0\noom_kill 2"
	e.update(start.Add(3*time.Second), 4, 40, h, vm)
	if !e.resources.Stop || e.resources.PressurePct != nil {
		t.Fatal(e.resources)
	}
	g["memory_pressure_us"] = system.Measurement[uint64]{Status: "unsupported"}
	e.update(start.Add(4*time.Second), 5, 50, h, vm)
	if !e.resources.Stop {
		t.Fatal("missing vmstat baseline")
	}
	e.update(start.Add(5*time.Second), 6, 60, h, vm)
	if e.resources.Reason != "" || e.resources.PressurePct != nil {
		t.Fatal(e.resources)
	}
	e.update(start.Add(6*time.Second), 15, 70, h, vm)
	if e.resources.Reason != "CPU busy" || e.checkAdmission(e.at, h, 0) == nil {
		t.Fatal(e.resources)
	}
}

func TestPressureKeepsLearningAndSafety(t *testing.T) {
	var c Control
	s := controlStart()
	s.PauseTrial, s.Unsent = true, 2_000_000
	c.Step(s)
	for range 12 {
		tickControl(&s, 375000)
		if d := c.Step(s); d.Path != 0 {
			t.Fatal(d)
		}
	}
	s.PauseTrial = false
	tickControl(&s, 375000)
	trial := c.Step(s)
	if trial.Path != 2550000 {
		t.Fatal(trial)
	}
	s.PauseTrial = true
	tickControl(&s, 375000)
	if d := c.Step(s); d.Path == 0 || d.Deadline != trial.Deadline {
		t.Fatal(d)
	}
	tickControl(&s, 375000)
	s.DeviceDrops++
	if d := c.Step(s); d.Path != 0 || d.Reason != "TUN device drop" {
		t.Fatal(d)
	}
}
