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
			Pressure: true, Collected: time.Now(),
		},
	}
	p, e := Build(s, nil, u)
	if e != nil || len(p.Operations) != 1 || p.Operations[0].Target != "fq maxrate 67500000" || p.Operations[0].Scope.Identity != u.TunnelIdentity {
		t.Fatal(p, e)
	}
	if !u.MatchesFQTrial(p.Operations[0]) {
		t.Fatal("fresh plan rejected")
	}
	stale := u
	stale.Baseline.Collected = time.Now().Add(-6 * time.Minute)
	if stale.MatchesFQTrial(p.Operations[0]) {
		t.Fatal("expired trial accepted")
	}
	limited := u
	limited.Download = 100000000
	limited.Baseline.RTT = 50 * time.Millisecond
	plan, err := Build(s, nil, limited)
	if err != nil || len(plan.Operations) != 1 || plan.Operations[0].Target != "fq maxrate 22500000" {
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
		"low":      func(i *Intent) { i.Baseline.RTT = 49 * time.Millisecond },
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
	if rate, e := FQRate(^uint64(0), 1<<32); e != nil || rate != 3865470560 {
		t.Fatal(rate, e)
	}
}
