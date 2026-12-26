package tuning

import (
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func TestFQAuto(t *testing.T) {
	s := sample()
	s.Interfaces = []system.Interface{{Name: "vpns0", Index: 2, Qdisc: "fq_codel"}}
	for k, n := range map[string]uint64{"queue_recoverable": 1, "egress_ifindex": 2, "queue_peak_bytes": 1024} {
		s.Gauges[k] = system.Valid("test", n)
	}
	u := Intent{
		Module: "queue", Device: "vpns0", Dedicated: true, QueuePeak: 1024,
		Egress: 300000000, ActiveFlows: 4, Set: map[string]string{"qdisc": "fq-auto"},
		TunnelIdentity: "boot/net/9", Baseline: FQBaseline{
			Identity: "boot/net/9", Flows: 4, RTT: 80 * time.Millisecond,
			Pressure: true, Collected: time.Now(), MTU: 1434, BPS: 270000000,
			Rounds: 3, CongestedRounds: 2, Retrans: .02, Overflow: .006,
		},
	}
	p, e := Build(s, nil, u)
	if e != nil || len(p.Operations) != 1 || p.Operations[0].Target != "fq maxrate 74250000" || p.Operations[0].Scope.Identity != u.TunnelIdentity {
		t.Fatal(p, e)
	}
	if !p.Intent.MatchesFQTrial(p.Operations[0]) {
		t.Fatal("fresh plan rejected")
	}
	for mode, want := range map[Mode]string{Latency: "fq maxrate 9600000", Stability: "fq maxrate 9700000", Throughput: "fq", Balanced: "fq maxrate 9800000", Auto: "fq maxrate 9700000"} {
		x := u
		x.Mode, x.Egress, x.Baseline.BPS, x.Baseline.LoadedMS = mode, 40000000, 33550000, 45
		p, err := Build(s, nil, x)
		if err != nil || len(p.Operations) != 1 || p.Operations[0].Target != want || !p.Intent.MatchesFQTrial(p.Operations[0]) || want != "fq" && p.Operations[0].FlowLimit != 279 {
			t.Fatal(mode, p.Operations, err)
		}
	}
	degraded := u
	degraded.Mode, degraded.Baseline.BPS = Auto, 100000000
	degraded.Baseline.Pressure = false
	if p, err := Build(s, nil, degraded); err != nil || p.Mode != Throughput || len(p.Operations) != 1 || p.Operations[0].Target != "fq" || p.Operations[0].FlowLimit != 0 {
		t.Fatal(p.Operations, err)
	}
	for _, flows := range []uint64{1, 4} {
		x := degraded
		x.ActiveFlows, x.Egress = flows, 100000000
		x.Baseline = FQBaseline{Identity: u.TunnelIdentity, Collected: time.Now(), MTU: 1434, Flows: flows, RTT: 160 * time.Millisecond, BPS: 73000000, Rounds: 3, RetransRounds: 2, Retrans: .012}
		if flows == 4 {
			x.Baseline.BPS, x.Baseline.Fairness = 89000000, .72
		}
		p, err := Build(s, nil, x)
		if err != nil || len(p.Operations) != 1 || p.Operations[0].Target != "fq maxrate "+decimal(94000000/flows) || p.Operations[0].FlowLimit != 1024 || !p.Intent.MatchesFQTrial(p.Operations[0]) {
			t.Fatal(p.Operations, err)
		}
		x.Baseline.RetransRounds = 1
		if p, err := Build(s, nil, x); err != nil || len(p.Operations) != 1 || p.Operations[0].Target != "fq" {
			t.Fatal("isolated retransmissions", p.Operations, err)
		}
	}
	stale := u
	stale.Baseline.Collected = time.Now().Add(-6 * time.Minute)
	if stale.MatchesFQTrial(p.Operations[0]) {
		t.Fatal("expired trial accepted")
	}
	limited := u
	limited.Download = 100000000
	limited.Baseline.BPS = 90000000
	limited.Baseline.RTT = 50 * time.Millisecond
	plan, err := Build(s, nil, limited)
	if err != nil || len(plan.Operations) != 1 || plan.Operations[0].Target != "fq maxrate 24750000" {
		t.Fatal(plan, err)
	}
	limited.Set = map[string]string{"qdisc": "fq maxrate 200000000"}
	if _, err = Build(s, nil, limited); err == nil {
		t.Fatal("manual trial above declared capacity")
	}
	limited.Set["qdisc"] = "fq maxrate 100000000"
	limited.Baseline = FQBaseline{}
	if plan, err = Build(s, nil, limited); err != nil || len(plan.Operations) != 1 {
		t.Fatal(plan, err)
	}
	for name, mutate := range map[string]func(*Intent){
		"low": func(i *Intent) {
			i.Baseline.RTT = 49 * time.Millisecond
			i.Baseline.Pressure = false
			i.Baseline.BPS = 100000000
		},
		"spike":    func(i *Intent) { i.Baseline.CongestedRounds = 1 },
		"cpu":      func(i *Intent) { i.Baseline.CPU = 90 },
		"expired":  func(i *Intent) { i.Baseline.Collected = time.Now().Add(-6 * time.Minute) },
		"capacity": func(i *Intent) { i.Egress = 0 },
		"device":   func(i *Intent) { i.TunnelIdentity += "1" },
		"pressure": func(i *Intent) { i.Baseline.Pressure = false },
		"flows":    func(i *Intent) { i.ActiveFlows = 1 },
		"budget":   func(i *Intent) { i.MemoryBudget = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			x := u
			mutate(&x)
			p, e := Build(s, nil, x)
			if e != nil || len(p.Operations) != 0 {
				t.Fatal(p, e)
			}
		})
	}
	if rate, e := FQRate(^uint64(0), 1<<32); e != nil || rate != 4294967288 {
		t.Fatal(rate, e)
	}
}
