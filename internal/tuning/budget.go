package tuning

import (
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func budget(s system.Snapshot, u Intent) uint64 {
	if s.Host.Headroom.Status != "valid" || metric(s, "memory_safe") == 0 {
		return 0
	}
	n := s.Host.Headroom.Value
	pct := strategies[u.Mode].percent
	b := n/100*pct + n%100*pct/100
	if u.MemoryBudget > 0 {
		return min(b, u.MemoryBudget)
	}
	return b
}

var defaultUnitBytes = map[string]uint64{
	"net.netfilter.nf_conntrack_max": 320,
	"net.core.netdev_max_backlog":    2048,
	"LimitNOFILE":                    1024,
}

func cost(s system.Snapshot, u Intent, d Decision) (Cost, error) {
	sp, _ := Lookup(d.Key)
	var c Cost
	if sp.Kind == "ocserv" && sp.Type != "packets" {
		return c, nil
	}
	if s.Host.CPUQuota.Status != "valid" || s.Host.CPUQuota.Value <= 0 || metric(s, "cpu_safe") == 0 {
		return c, errRange
	}
	if sp.Kind == "sysctl" && !u.Dedicated && metric(s, "impact_known") == 0 {
		return c, errRange
	}
	before, target := number(d.Before), number(d.Candidate)
	count, size := uint64(1), uint64(1)
	switch sp.Type {
	case "vector":
		before = number(strings.Fields(d.Before)[2])
		target = number(strings.Fields(d.Candidate)[2])
		count = u.Clients
	case "packets":
		size = metric(s, "negotiated_mtu")
		if size == 0 {
			size = 1500
		}
		count = u.Clients
	case "bytes":
		count = u.Clients
		size = 2
	case "count":
		size = metric(s, d.Key+".bytes_per_unit")
		if size == 0 {
			size = u.UnitBytes[d.Key]
		}
		if size == 0 {
			size = defaultUnitBytes[d.Key]
		}
	case "queue":
		size = metric(s, "queue_peak_bytes")
		before = 0
		target = 1
	default:
		return c, nil
	}
	if target <= before {
		return c, nil
	}
	n, e := ceil([]uint64{target - before, count, size}, []uint64{1})
	if e != nil {
		return c, e
	}
	c.Peak = n
	c.Expected = min(n, metric(s, d.Key+".expected_bytes"))
	c.Immediate = min(n, metric(s, d.Key+".immediate_bytes"))
	c.Expected = max(c.Immediate, c.Expected)
	return c, nil
}
