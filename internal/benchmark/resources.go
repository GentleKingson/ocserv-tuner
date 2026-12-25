package benchmark

import "github.com/GentleKingson/ocserv-tuner/internal/system"

// Resources describes host CPU and network namespace TCP counters, not a single socket.
type Resources struct {
	CPU     *float64
	Retrans *uint64
}

func resourceDelta(a, b system.Path) Resources {
	delta := func(key string) *uint64 {
		start, end := a.Metrics[key], b.Metrics[key]
		if start.Status != "valid" || end.Status != "valid" || end.Value < start.Value {
			return nil
		}
		value := end.Value - start.Value
		return &value
	}
	r := Resources{Retrans: delta("retrans")}
	busy, total := delta("cpu"), delta("total")
	if busy != nil && total != nil && *total > 0 && *busy <= *total {
		pct := 100 * float64(*busy) / float64(*total)
		r.CPU = &pct
	}
	return r
}
