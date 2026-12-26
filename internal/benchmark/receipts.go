package benchmark

import (
	"math"
	"net/netip"
	"sync"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type receipt struct {
	round, flows int
	direction    string
}
type traffic struct {
	clock              func() time.Time
	reserved, window   uint64
	uploads, downloads int
	bytes              uint64
	start              func() system.Path
	server             Resources
	complete           bool
	unconfirmed        bool
}

// Concurrent streams share one counter window, including both directions
// for a bidirectional transfer. Read procfs outside the session lock.
func (s *Session) beginGroup(f frame) *traffic {
	direction := f.Direction
	if f.Bidirectional {
		direction = "both"
	}
	key := receipt{f.Round, f.Flows, direction}
	s.mu.Lock()
	if s.receipts == nil {
		s.receipts = map[receipt]*traffic{}
	}
	group := s.receipts[key]
	if group == nil {
		group = &traffic{clock: sync.OnceValue(time.Now), start: sync.OnceValue(s.snapshot)}
		s.receipts[key] = group
	}
	s.mu.Unlock()
	group.start()
	return group
}

func (s *Session) record(group *traffic, f frame, actual uint64, confirmed bool) {
	s.mu.Lock()
	if f.Direction == "upload" {
		group.uploads++
	} else {
		group.downloads++
	}
	group.reserved += f.Bytes
	group.bytes += actual
	if f.Sustained {
		group.window += f.WindowBytes
	}
	group.unconfirmed = group.unconfirmed || !confirmed
	last := group.uploads+group.downloads == f.Flows
	if f.Bidirectional {
		last = group.uploads == f.Flows && group.downloads == f.Flows
	}
	s.mu.Unlock()
	if last {
		server := resourceDelta(group.start(), s.snapshot())
		s.mu.Lock()
		if !group.unconfirmed {
			group.server = server
		}
		group.complete = true
		s.mu.Unlock()
	}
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
	for i := range summary.Samples {
		v := &summary.Samples[i]
		v.Server = Resources{}
		r := v.Round
		if v.Status != "complete" || v.Bytes == 0 || v.Bytes > remaining || r.Path != s.Profile.Path || r.Target != target || v.Duration <= 0 || v.Duration > s.Profile.Duration || r.Duration != s.Profile.Duration || r.Rate != s.Profile.Rate || r.Number < 1 || r.Number > s.Profile.Rounds || !v.Sustained && math.Abs(v.BPS-Goodput(v.Bytes, v.Duration)) > 0.01 {
			return false
		}
		if v.Sustained != s.Profile.Sustained || v.Sustained && r.Direction != s.Profile.Direction {
			return false
		}
		remaining -= v.Bytes
		if r.Direction == "udp" {
			udpBytes += v.Bytes
			continue
		}
		if !v.validTCP() {
			return false
		}
		key := receipt{r.Number, r.Flows, r.Direction}
		group := s.receipts[key]
		if group == nil || !group.complete || group.bytes != v.Bytes || group.reserved != r.Bytes || group.window != v.WindowBytes {
			return false
		}
		if r.Direction == "both" {
			if group.uploads != r.Flows || group.downloads != r.Flows {
				return false
			}
		} else if group.uploads+group.downloads != r.Flows {
			return false
		}
		v.Server = group.server
		delete(s.receipts, key)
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
