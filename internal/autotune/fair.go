package autotune

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// All division is in whole bytes/s. Leave indivisible remainders unused.
func fill(budget uint64, needs []uint64) []uint64 {
	order := make([]int, len(needs))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int { return cmp.Compare(needs[i], needs[j]) })
	shares := make([]uint64, len(needs))
	for k, i := range order {
		shares[i] = min(needs[i], budget/uint64(len(order)-k))
		budget -= shares[i]
	}
	return shares
}

type outlet struct {
	identity        string
	capacity, bytes uint64 // fixed raw CAKE bytes/s and cumulative dequeued bytes
}

type group struct {
	start  time.Time
	base   outlet
	budget uint64
}

// Account only for flows observed at both ends of the same interval. Other
// traffic, including skipped tunnels, stays charged against the root.
func (g *group) allocate(at time.Time, root outlet, members []*track, paused bool) {
	if root.identity != g.base.identity || root.capacity != g.base.capacity || root.bytes < g.base.bytes {
		*g = group{start: at, base: root}
	}
	for _, m := range members {
		if m.since != g.start {
			m.fair = 0
		}
	}
	elapsed := at.Sub(g.start)
	if elapsed < 5*time.Second {
		return
	}
	defer func() { g.start, g.base = at, root }()
	g.budget = 0
	var outer, inner uint64
	accounts := map[string]int{}
	var tunnels [][]*track
	var needs []uint64
	prevFair := make(map[*track]uint64, len(members))
	for _, m := range members {
		prevFair[m] = m.fair
		m.fair = 0
		if paused || elapsed > 7*time.Second || m.since != g.start || m.inner == 0 || m.outer < m.inner || m.outer/2 > m.inner || m.outer > math.MaxUint64-outer {
			continue
		}
		outer += m.outer
		inner += m.inner
		i, ok := accounts[m.session.Account]
		if !ok {
			i = len(tunnels)
			accounts[m.session.Account] = i
			tunnels = append(tunnels, nil)
			needs = append(needs, 0)
		}
		tunnels[i] = append(tunnels[i], m)
		// A binding cap masks demand. Keep competing at full demand when it lifts.
		limit := minLimit(m.session.NativeBPS, m.control.path) / 8
		m.need = limit
		if !m.bound {
			m.need = min(limit, uint64(math.Ceil(1.1*float64(m.inner)/elapsed.Seconds())))
		}
		needs[i] += min(m.need, math.MaxUint64-needs[i])
	}
	physical := root.bytes - g.base.bytes
	if outer == 0 || outer > physical {
		return
	}
	background := float64(physical-outer) / elapsed.Seconds()
	available := float64(root.capacity) - background
	if available <= 0 {
		return
	}
	budget := uint64(available * (float64(inner) / float64(outer)))
	if budget < uint64(len(members)) || budget > math.MaxUint64/8 {
		return
	}
	shares := fill(budget, needs)
	contested := false
	for i, share := range shares {
		if share < uint64(len(tunnels[i])) {
			return
		}
		contested = contested || share < needs[i]
	}
	g.budget = budget * 8
	if !contested {
		return
	}
	for i, share := range shares {
		limits := make([]uint64, len(tunnels[i]))
		for j, m := range tunnels[i] {
			limits[j] = m.need
		}
		for j, n := range fill(share, limits) {
			next := n * 8
			// Hold existing nonzero fair allocation across <4% background jitter
			// so path Control learning is not reset every 5s interval.
			if prev := prevFair[tunnels[i][j]]; prev != 0 && next != 0 && math.Abs(float64(next)/float64(prev)-1) < 0.04 {
				next = prev
			}
			tunnels[i][j].fair = next
		}
	}
}
