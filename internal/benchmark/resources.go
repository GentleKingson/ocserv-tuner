package benchmark

import "github.com/GentleKingson/ocserv-tuner/internal/system"

// Resources describes host CPU and network namespace counters, not a single socket.
type Resources struct {
	CPU          *float64
	Retrans      *uint64
	UDPOverflows *uint64 `json:",omitempty"`
	Timeouts     *uint64 `json:",omitempty"`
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
	r := Resources{Retrans: delta("retrans"), UDPOverflows: delta("udp_overflows"), Timeouts: delta("timeouts")}
	busy, total := delta("cpu"), delta("total")
	if busy != nil && total != nil && *total > 0 && *busy <= *total {
		pct := 100 * float64(*busy) / float64(*total)
		r.CPU = &pct
	}
	return r
}

// DownloadPressure indicates correlated namespace events, not socket attribution.
func (s Sample) DownloadPressure() bool {
	positive := func(n *uint64) bool { return n != nil && *n > 0 }
	return s.Status == "complete" && s.Round.Direction == "download" &&
		positive(s.Client.UDPOverflows) && (positive(s.Server.Retrans) || positive(s.Server.Timeouts))
}
