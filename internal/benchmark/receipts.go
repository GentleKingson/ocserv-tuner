package benchmark

import (
	"math"
	"net/netip"
)

type receipt struct {
	both         bool
	round, flows int
	direction    string
}
type traffic struct {
	streams int
	bytes   uint64
}

func (s *Session) record(f frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.receipts == nil {
		s.receipts = map[receipt]traffic{}
	}
	k := receipt{f.Bidirectional, f.Round, f.Flows, f.Direction}
	r := s.receipts[k]
	r.streams++
	r.bytes += f.Bytes
	s.receipts[k] = r
}
func (s *Session) validateSummary(summary Summary) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.receipts) == 0 {
		return false
	}
	target := netip.MustParseAddrPort(s.address).Addr().String()
	remaining := s.Profile.Bytes
	var udpBytes uint64
	for _, v := range summary.Samples {
		r := v.Round
		if v.Status != "complete" || v.Bytes == 0 || v.Bytes > remaining || r.Path != s.Profile.Path || r.Target != target || v.Duration <= 0 || v.Duration > s.Profile.Duration || r.Duration != s.Profile.Duration || r.Rate != s.Profile.Rate || r.Number < 1 || r.Number > s.Profile.Rounds || math.Abs(v.BPS-Goodput(v.Bytes, v.Duration)) > 0.01 {
			return false
		}
		remaining -= v.Bytes
		if r.Direction == "udp" {
			udpBytes += v.Bytes
			continue
		}
		if v.Bytes != r.Bytes || v.Warmup <= 0 {
			return false
		}
		dirs := []string{r.Direction}
		if r.Direction == "both" {
			dirs = []string{"upload", "download"}
		}
		var total uint64
		for _, d := range dirs {
			k := receipt{r.Direction == "both", r.Number, r.Flows, d}
			data, ok := s.receipts[k]
			if !ok || data.streams != r.Flows {
				return false
			}
			total += data.bytes
			delete(s.receipts, k)
		}
		if total != v.Bytes {
			return false
		}
	}
	return len(s.receipts) == 0 && udpBytes <= s.udpSent.Load()
}
func (s *Session) reserve(direction string, n int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		s.active = map[string]int{}
		s.fanout = map[string]int{}
	}
	if n < 1 || n > s.Profile.Flows || s.active[direction] >= n || (s.active[direction] > 0 && s.fanout[direction] != n) {
		return false
	}
	s.fanout[direction] = n
	s.active[direction]++
	return true
}
func (s *Session) release(direction string) { s.mu.Lock(); s.active[direction]--; s.mu.Unlock() }
func (p Profile) streamRate() uint64 {
	if p.Direction == "both" && p.Rate > 0 {
		return max(1, p.Rate/2)
	}
	return p.Rate
}
