package autotune

import (
	"slices"
	"time"
)

// Forecast against the steady waiting target, not the 1s abort boundary.
const steadyWaitSeconds = .5

// With fewer packets, a single drop changes the observed rate by over 1%.
const minReviewPackets = 100

// TUN accounts bytes on worker read, after qdisc dequeue. A growing gap
// can hide a second queue even when CAKE itself has low latency.
func aligned(a, b Sample) bool {
	read := float64(b.TX-a.TX) / b.tunSpan(a).Seconds()
	out := float64(b.Dequeued-a.Dequeued) / b.queueSpan(a).Seconds()
	return out >= .98*read && out <= 1.02*read
}

// ss reports a flag on a saved delivery-rate sample, not an idle timer.
func (c *Control) loaded() bool {
	a, b := c.recent[0], c.recent[len(c.recent)-1]
	dt := b.At.Sub(a.At)
	if b.Queue != "cake/7f01:" || dt < 5*time.Second || !aligned(a, b) {
		return false
	}
	queued := 0
	for _, s := range c.recent[1:] {
		if s.Backlog > 0 {
			queued++
		}
	}
	// The rate floor belongs to performance verification, not demand detection.
	return queued >= 3 && b.Backlog > 0 && b.Acked > a.Acked
}

// A rate change starts a fresh comparison, never a fresh lease.
func (c *Control) verify(now time.Time, rate uint64, phase string) {
	c.phase, c.path, c.window = phase, rate, nil
	c.response = "unknown"
	c.rechecking = false
	c.review = now.Add(30 * time.Second)
	c.verifyBy = now.Add(45 * time.Second)
	c.relax = now.Add(time.Minute)
}

func (c *Control) settle(s Sample) {
	// Start a clean delivery window, not a new safety epoch or lease.
	c.window = []Sample{s}
	c.response = "unknown"
	if c.phase == "settle" {
		return // the one extra loss check cannot restart the observation clock
	}
	c.phase = "settle"
	limit := 10 * time.Second
	if c.lossy {
		limit = 15 * time.Second
	}
	if s.Packets-c.recent[0].Packets < minReviewPackets {
		limit = 20 * time.Second
	}
	c.settleUntil = s.At.Add(min(limit, 50*time.Second-s.At.Sub(c.started)))
}

// Single-tin CAKE counts bytes at enqueue, including subsequent drops.
// Compare that count with root departures, backlog changes and drop events.
func (c *Control) supply(a, b Sample) string {
	if a.TinBytes == nil || b.TinBytes == nil || !aligned(a, b) {
		return "unknown"
	}
	in := float64(*b.TinBytes - *a.TinBytes)
	out := float64(b.Dequeued - a.Dequeued)
	growth := float64(b.Backlog) - float64(a.Backlog)
	packets, drops := float64(b.Packets-a.Packets), float64(b.Drops-a.Drops)
	if in < out+growth || (drops == 0) != (in == out+growth) {
		return "unknown"
	}
	loss := drops / (packets + drops)
	reduced := in/b.queueSpan(a).Seconds() < .99*c.supplyBefore
	switch {
	case loss >= .02 && !reduced:
		return "unresponsive"
	case reduced && loss < .02 && growth <= out/packets:
		return "responsive"
	case drops > 0 || b.ECNMarks != nil && a.ECNMarks != nil && *b.ECNMarks > *a.ECNMarks:
		return "mixed"
	}
	return "unknown"
}

func (c *Control) manage(s Sample, valid time.Duration, gap string, recovering bool) string {
	pre := c.before
	// Allow two MTU serialization times for the smoothed delay on slow
	// links. Never infer a shaper rate from an ACK or an unlimited root.
	delayLimit := .025
	if s.CakeBPS > 0 {
		delayLimit = max(delayLimit, 2*8*float64(s.MTU)/float64(s.CakeBPS))
	}
	waitLimit := 2 * delayLimit
	if c.phase == "drain" || c.phase == "settle" {
		if s.Unsent != 0 {
			c.zeroSince = time.Time{}
		} else if c.zeroSince.IsZero() {
			c.zeroSince = s.At
		}
	}
	// A reset or a missing intermediate read invalidates this entire supply
	// interval, even if the counter has caught up again at its end.
	if s.TinBytes == nil || c.prev.TinBytes == nil || *s.TinBytes < *c.prev.TinBytes || s.paused {
		c.guard.TinBytes = nil
		c.window[0].TinBytes = nil
		c.response = "unknown"
	}
	// The safety interval can straddle a transition. Report only evidence
	// gathered since that transition and never use it to erase a warning.
	first := c.window[0]
	if c.prev.At.Sub(first.At) < 5*time.Second && s.At.Sub(first.At) >= 5*time.Second {
		c.response = c.supply(first, s)
	}
	a := c.recent[0]
	dt := s.At.Sub(a.At).Seconds()
	// AQM drops can coexist with good delivery. Allow a bounded local
	// queue only while a complete, fixed-rate window shows real relief.
	relieved := dt >= 5 && s.Queue == "cake/7f01:" && c.path >= pre.floor() &&
		s.Packets-a.Packets >= minReviewPackets && aligned(a, s) &&
		float64(s.Acked-a.Acked) >= .9*pre.ack*dt &&
		float64(s.Dequeued-a.Dequeued)*8 >= .9*float64(c.path)*s.queueSpan(a).Seconds() &&
		waiting(c.recent, 5*time.Second) <= min(.25, .8*c.initialWait) &&
		!slices.ContainsFunc(c.recent[1:], func(p Sample) bool {
			return p.paused || p.CakeBPS != c.path || p.TinBytes == nil
		})
	hardLimit := 2 * waitLimit
	if relieved && delayLimit < .05 {
		delayLimit, waitLimit = .05, .1
	}
	if dt := s.At.Sub(c.guard.At); dt >= 5*time.Second {
		ack := float64(s.Acked-c.guard.Acked) / dt.Seconds()
		wait := float64(s.Backlog) * s.queueSpan(c.guard).Seconds() / float64(s.Dequeued-c.guard.Dequeued)
		packets := float64(s.Packets - c.guard.Packets)
		drops := float64(s.Drops - c.guard.Drops)
		out := float64(s.Dequeued - c.guard.Dequeued)
		packet := out / packets
		growth := float64(s.Backlog) - float64(c.guard.Backlog)
		loss := drops / (packets + drops)
		marked := s.ECNMarks != nil && c.guard.ECNMarks != nil && *s.ECNMarks > *c.guard.ECNMarks
		response := c.supply(c.guard, s)
		if !c.guard.At.Before(first.At) {
			c.response = response
		}
		// A shallow, bounded queue can trade some local delay for a shorter
		// socket queue. Keep the original hard stop for deep local queues.
		warn := s.Delay.Seconds() > delayLimit
		if warn && s.Unsent < c.guard.Unsent && growth <= packet && s.CakeBPS > 0 && s.Delay.Seconds() <= 32*float64(s.MTU)/float64(s.CakeBPS) {
			warn = false
		}
		pressure := (drops > 0 || marked || growth > packet) && (wait > waitLimit || warn)
		local := wait > hardLimit || s.Delay.Seconds() > hardLimit || pressure || !aligned(c.guard, s)
		// Keep the ACK window open through a gap, unless local safety needs action.
		lowACK := gap == "" && ack < .85*pre.ack
		lossy := loss >= .05 || loss >= .02 && (response == "unresponsive" || response == "unknown")
		bad := lowACK || local || lossy
		if relieved && !local && !lowACK && response != "unknown" && s.Peak.Seconds() <= waitLimit {
			lossy = false // still postpone upward probes on a loss warning
		}
		if c.lossReview && (loss >= .02 || response == "unknown" || local || lowACK) {
			return c.withdraw("sustained shaping loss")
		}
		if lossy && c.lossy {
			// Only a drained, still delivering socket with falling loss and a
			// measured supply reduction earns one more fixed-rate guard window.
			crossingDrain := c.phase == "drain" || c.phase == "settle" && c.guard.At.Before(c.window[0].At)
			drained := !c.zeroSince.IsZero() && s.At.Sub(c.zeroSince) >= 3*time.Second
			stable := s.CakeBPS == c.path && c.guard.CakeBPS == c.path && c.path >= pre.floor() &&
				out*8 >= .9*float64(c.path)*s.queueSpan(c.guard).Seconds()
			quiet := !local && !lowACK && !c.localBad && !c.lowACK && growth <= packet &&
				s.Delay.Seconds() <= delayLimit && s.Peak.Seconds() <= waitLimit
			if !crossingDrain || !drained || !stable || !quiet || packets < minReviewPackets ||
				loss >= c.lastLoss || response != "mixed" || s.At.Sub(c.started) >= 45*time.Second {
				return c.withdraw("sustained shaping loss")
			}
			c.lossReview = true
			c.settle(s)
		} else {
			c.lossReview = false
		}
		if lowACK && c.lowACK || local && c.localBad {
			switch {
			case lowACK && c.lowACK:
				return c.withdraw("ACK collapse")
			case !aligned(c.guard, s):
				return c.withdraw("dequeue/TUN divergence")
			default:
				return c.withdraw("TUN congestion")
			}
		}
		if local || lossy || gap == "" {
			c.lossy, c.lastLoss = lossy, loss
			c.localBad, c.lowACK, c.guard = local, lowACK, s
		}
		if bad {
			c.relax = s.At.Add(time.Minute)
		}
		if c.lossReview {
			return "review falling loss"
		}
	}
	unsafe := c.localBad || c.lowACK || c.lossy
	remaining := 40*time.Second - s.At.Sub(c.started)
	if c.extended {
		remaining += 10 * time.Second
	}
	if c.phase == "settle" && !s.At.Before(c.settleUntil) {
		return c.withdraw("settle timeout")
	}
	localOK := aligned(a, s) && s.Delay.Seconds() <= delayLimit && s.Peak.Seconds() <= waitLimit &&
		float64(s.Backlog)*s.queueSpan(a).Seconds() <= waitLimit*float64(s.Dequeued-a.Dequeued)
	if (c.phase == "drain" || c.phase == "settle") && c.path < pre.rate(.9) && !s.At.Before(c.deepUntil) {
		if pre.rate(.9) >= minLimit(s.Native, s.Fair) {
			return c.withdraw("policy took over")
		}
		if c.localBad || !localOK || gap != "" || recovering {
			return c.withdraw("deep drain unsafe")
		}
		if s.paused || c.lowACK {
			if s.Unsent != 0 || c.prev.Unsent != 0 || !c.pause.IsZero() && s.At.Sub(c.pause) >= 5*time.Second {
				return c.withdraw("deep drain delivery gap")
			}
			if s.paused && c.pause.IsZero() {
				c.pause = s.At
			}
			if c.phase == "drain" {
				c.settle(s)
			}
		}
		c.path, c.window, c.response = pre.rate(.9), nil, "unknown"
		c.lowSince = time.Time{}
		c.zeroSince = time.Time{}
		return "restore drain floor"
	}
	if s.paused {
		if c.pause.IsZero() {
			c.pause = s.At
		} else if s.At.Sub(c.pause) >= 5*time.Second {
			return c.idle(s, "application limited")
		}
		if c.verifyBy.IsZero() && c.phase == "hold" {
			c.verifyBy = s.At.Add(45 * time.Second)
		}
		c.lowSince = time.Time{}
		c.relax = s.At.Add(time.Minute)
		if gap != "" {
			if c.phase == "drain" && remaining <= 0 {
				return c.withdraw("drain timeout")
			}
			return gap
		}
		if c.phase != "drain" || remaining > 0 {
			return "application pause"
		}
		// A brief supply gap at the deadline may coincide with a drained
		// socket. Preserve the pause clock across the move to verification.
		if s.Unsent != 0 || c.prev.Unsent != 0 || waiting(c.recent, 5*time.Second) > .25 {
			return c.withdraw("drain timeout")
		}
	} else {
		c.pause = time.Time{}
	}
	span := s.At.Sub(c.window[0].At)
	if c.phase == "drain" || c.phase == "settle" {
		q := waiting(c.window, 5*time.Second)
		if float64(s.Unsent)*s.At.Sub(c.prev.At).Seconds() >= .25*float64(s.Acked-c.prev.Acked) {
			c.lowSince = time.Time{}
		} else if c.lowSince.IsZero() {
			c.lowSince = c.prev.At
		}
		empty := !c.zeroSince.IsZero() && s.At.Sub(c.zeroSince) >= 3*time.Second
		low := !c.lowSince.IsZero() && s.At.Sub(c.lowSince) >= 5*time.Second
		delivering := float64(s.Acked-a.Acked) >= .85*pre.ack*dt && float64(s.TX-a.TX)*8 >= .9*float64(c.path)*s.tunSpan(a).Seconds()
		if remaining <= 0 && !c.extended && c.phase == "drain" && q > steadyWaitSeconds && s.Unsent > 0 && localOK && !unsafe && span >= 10*time.Second {
			w := summarize(c.recent)
			slope, now := c.drainSlope(s)
			if slope > 0 && w.ack > 0 && now-steadyWaitSeconds*w.ack <= slope*(remaining+10*time.Second).Seconds() {
				c.extended = true
				return "extend drain"
			}
		}
		if c.phase == "settle" || remaining <= 0 || localOK && (empty || low || relieved && !unsafe) {
			if !localOK {
				return c.withdraw("drain unsafe")
			}
			// Restoring the drain floor starts a new rate window. Do not
			// mistake its first sample for a five-second queue median.
			if c.phase == "settle" && (span < 5*time.Second || s.Packets-c.window[0].Packets < minReviewPackets) {
				return "settling"
			}
			if c.phase == "settle" && q > steadyWaitSeconds {
				return c.withdraw("queue refilled")
			}
			if c.phase == "settle" && dt >= 5 && delivering && q <= .25 && !c.localBad && !c.lossy {
				// A complete rolling window can supersede an earlier low-ACK block.
				c.lowACK = false
				unsafe = false
			}
			sparse := c.phase == "drain" && s.Packets-a.Packets < minReviewPackets
			if !delivering || unsafe || c.phase == "settle" && q > .25 || sparse {
				if c.phase != "settle" {
					if !empty && !low || !s.At.Before(c.started.Add(50*time.Second)) {
						return c.withdraw("drain incomplete")
					}
					c.settle(s)
				}
				return "settling"
			}
			if span < 5*time.Second && !empty || q > 1 || q > .8*c.initialWait || c.extended && q > steadyWaitSeconds {
				return c.withdraw("drain incomplete")
			}
			rate := max(c.path, pre.floor())
			if rate >= minLimit(s.Native, s.Fair) {
				return c.withdraw("policy took over")
			}
			if recovering && rate > c.path {
				return c.withdraw("TCP recovery during drain")
			}
			c.verify(s.At, rate, "verify")
			return "verify steady rate"
		}
		if !recovering && !c.extended && !s.At.Before(c.review) && span >= 9*time.Second && remaining >= 5*time.Second {
			c.review = s.At.Add(10 * time.Second)
			slope, now := c.drainSlope(s)
			w := summarize(c.recent)
			late := slope > 0 && now-steadyWaitSeconds*w.ack > slope*remaining.Seconds()
			if q > 1 && late && c.response == "responsive" && !unsafe && localOK && w.ack >= .9*pre.ack && w.tx*8 >= .9*float64(c.path) && w.peak <= waitLimit && w.delay <= delayLimit {
				next := max(pre.rate(.8), c.path-pre.rate(.05))
				if next < c.path && (next >= pre.rate(.9) || c.deepUntil.IsZero() || s.At.Before(c.deepUntil)) {
					if next < pre.rate(.9) && c.deepUntil.IsZero() {
						c.deepUntil = s.At.Add(20 * time.Second)
					}
					c.path, c.window, c.response = next, nil, "unknown"
					return "deepen drain"
				}
			}
		}
		return "draining"
	}
	if c.phase == "probe" && span >= 5*time.Second && waiting(c.window, 5*time.Second) > .5 {
		growing := true
		for i := len(c.window) - 1; i > 0 && s.At.Sub(c.window[i].At) < 5*time.Second; i-- {
			if c.window[i].Unsent <= c.window[i-1].Unsent {
				growing = false
				break
			}
		}
		if growing {
			c.verify(s.At, c.lastGood, "verify")
			return "probe rollback"
		}
	}
	if valid < 30*time.Second || s.At.Before(c.review) || unsafe {
		return "monitoring"
	}
	w := summarize(c.window)
	if reason := c.reject(w, delayLimit, waitLimit); reason != "" {
		return c.withdraw(reason)
	}
	if w.lastOutlier {
		if c.rechecking {
			return c.withdraw("unstable delivery")
		}
		c.rechecking = true
		c.review = s.At.Add(5 * time.Second)
		c.relax = s.At.Add(time.Minute)
		return "delivery recheck"
	}
	c.rechecking = false
	c.phase, c.lastGood, c.verifyBy = "hold", c.path, time.Time{}
	c.review = s.At.Add(10 * time.Second)
	if c.path >= pre.rate(1) {
		return c.withdraw("release")
	}
	if !recovering && !s.At.Before(c.relax) {
		next := min(pre.rate(1), c.path+pre.rate(.02))
		if next >= minLimit(s.Native, s.Fair) {
			return c.withdraw("policy took over")
		}
		c.verify(s.At, next, "probe")
		return "probe higher rate"
	}
	return "verified"
}

// Compare adjacent five-second medians at their actual midpoints.
func (c *Control) drainSlope(s Sample) (float64, float64) {
	prior := c.window[:len(c.window)-len(c.recent)+1]
	old, start := medianQueue(prior, 5*time.Second)
	now, _ := medianQueue(c.recent, 5*time.Second)
	return (old - now) / (s.At.Sub(start.At).Seconds() / 2), now
}

func (c *Control) reject(w comparison, delayLimit, waitLimit float64) string {
	pre := c.before
	switch {
	case w.invalid:
		return "unstable delivery"
	case !aligned(c.window[0], c.window[len(c.window)-1]):
		return "dequeue/TUN divergence"
	case w.ack < .9*pre.ack || w.ack*w.ratio < .9*pre.ack*pre.ratio:
		return "throughput loss"
	case w.tx*8 < .9*float64(c.path) || w.tx*8 > 1.03*float64(c.path):
		return "rate not binding"
	case w.queued > .8*pre.queued || waiting(c.window, 10*time.Second) > steadyWaitSeconds:
		return "socket queue persists"
	case w.rtt-pre.rtt > max(.01, .1*pre.rtt):
		return "RTT regression"
	case !w.delays || w.delay > delayLimit || w.peak > waitLimit:
		return "TUN delay"
	case pre.delays && pre.cakeBPS == w.cakeBPS && (w.delay > pre.delay || w.peak > pre.peak):
		return "TUN delay regression"
	}
	// fq_codel has no comparable delay. Bound absolute queue time and
	// reject sustained growth even when a CAKE queue never goes idle.
	var waits []float64
	var buckets, backlog, durations [3]float64
	first, last := c.window[0], c.window[len(c.window)-1]
	for i, s := range c.window[1:] {
		p := c.window[i]
		dt := s.queueSpan(p).Seconds()
		wait := float64(s.Backlog) * dt / float64(s.Dequeued-p.Dequeued)
		waits = append(waits, wait)
		if age := int(last.At.Sub(s.At) / (5 * time.Second)); age < 3 {
			buckets[age] += wait * dt
			backlog[age] += float64(s.Backlog) * dt
			durations[age] += dt
		}
	}
	for i := range buckets {
		buckets[i] /= durations[i]
		backlog[i] /= durations[i]
	}
	slices.Sort(waits)
	if waits[(95*len(waits)-1)/100] > waitLimit {
		return "TUN backlog"
	}
	// Slower dequeues can inflate estimated wait at constant queue depth.
	// Require growth beyond one packet of sampling jitter as well.
	packet := float64(last.Dequeued-first.Dequeued) / float64(last.Packets-first.Packets)
	if buckets[0] > buckets[1] && buckets[1] > buckets[2] &&
		backlog[0] > backlog[1] && backlog[1] > backlog[2] && backlog[0]-backlog[2] > packet {
		return "TUN growing"
	}
	return ""
}
