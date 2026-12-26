package benchmark

import "github.com/GentleKingson/ocserv-tuner/internal/system"

// Resources describes host CPU and network namespace counters, not a single socket.
type Resources struct {
	CPU          *float64
	Retrans      *uint64
	TCPOut       *uint64 `json:",omitempty"`
	UDPIn        *uint64 `json:",omitempty"`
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
	r.TCPOut, r.UDPIn = delta("tcp_out"), delta("udp_in")
	busy, total := delta("cpu"), delta("total")
	if busy != nil && total != nil && *total > 0 && *busy <= *total {
		pct := 100 * float64(*busy) / float64(*total)
		r.CPU = &pct
	}
	return r
}

// DownloadRates returns namespace-wide server retransmission and client UDP
// overflow fractions. Each is independently unknown (-1) without a denominator.
func (s Sample) DownloadRates() (retrans, overflow float64) {
	retrans, overflow = -1, -1
	if s.Status != "complete" || s.Round.Direction != "download" {
		return
	}
	if n, out := s.Server.Retrans, s.Server.TCPOut; n != nil && out != nil && *out > 0 {
		retrans = min(1, float64(*n)/float64(*out))
	}
	if n, in := s.Client.UDPOverflows, s.Client.UDPIn; n != nil && in != nil && (*in > 0 || *n > 0) {
		overflow = float64(*n) / (float64(*in) + float64(*n))
	}
	return
}

// DownloadPressure indicates correlated namespace events, not socket attribution.
func (s Sample) DownloadPressure() bool {
	positive := func(n *uint64) bool { return n != nil && *n > 0 }
	return s.Status == "complete" && s.Round.Direction == "download" &&
		positive(s.Client.UDPOverflows) && (positive(s.Server.Retrans) || positive(s.Server.Timeouts))
}
