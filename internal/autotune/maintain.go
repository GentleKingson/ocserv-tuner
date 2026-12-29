package autotune

import (
	"math"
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
	p := c.recent[len(c.recent)-2]
	saturated := c.path > 0 && float64(b.Dequeued-p.Dequeued)*8 >= .88*float64(c.path)*b.queueSpan(p).Seconds()
	// The rate floor belongs to performance verification, not demand detection.
	// Tolerate a single instantaneous zero-backlog snapshot when CAKE is actively
	// dequeuing near its shaped ceiling so step-up probes are not starved.
	return queued >= 3 && (b.Backlog > 0 || p.Backlog > 0 && saturated) && b.Acked > a.Acked
}

// A rate change starts a fresh comparison, never a fresh lease.
func (c *Control) verify(now time.Time, rate uint64, phase string) {
	c.phase, c.path, c.window = phase, rate, nil
	c.response = "unknown"
	c.rechecking = false
	c.quietSince = time.Time{}
	if phase == "probe" {
		c.review = now.Add(10 * time.Second)
		c.verifyBy = now.Add(20 * time.Second)
	} else {
		c.review = now.Add(15 * time.Second)
		c.verifyBy = now.Add(25 * time.Second)
	}
	relax := max(30*time.Second, c.probeBackoff)
	c.relax = now.Add(relax)
	c.fastRelax = now.Add(max(15*time.Second, c.probeBackoff))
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

func (c *Control) manage(s Sample, valid time.Duration, gap string, recovering, heavyRecovery bool) string {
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
	// Check non-paused samples before calling waiting() to avoid zero-ACK NaN.
	relieved := dt >= 5 && s.Queue == "cake/7f01:" && c.path >= pre.floor() &&
		s.Packets-a.Packets >= minReviewPackets && aligned(a, s) &&
		float64(s.Acked-a.Acked) >= .9*pre.ack*dt &&
		float64(s.Dequeued-a.Dequeued)*8 >= .9*float64(c.path)*s.queueSpan(a).Seconds() &&
		!slices.ContainsFunc(c.recent[1:], func(p Sample) bool {
			return p.paused || p.CakeBPS != c.path || p.TinBytes == nil
		}) &&
		waiting(c.recent, 5*time.Second) <= min(.25, .8*c.initialWait)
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
		// Once Unsent empties, outer ACK over [c.guard, s] cannot exceed buffered
		// bytes at c.guard plus what CAKE feeds through c.path.
		expectedAck := expectedAckRate(pre, c.path, c.guard, s, dt.Seconds())
		lowACK := gap == "" && ack < .85*expectedAck
		// Smooth step-down re-baselining once steady state is verified when outer
		// capacity drops moderately (40%-88%) while TUN stays healthy and queue builds.
		if (c.lastGood != 0 || c.rebaselines > 0) && (c.phase == "hold" || c.phase == "verify") && lowACK && !local && gap == "" && c.rebaselines < 2 &&
			ack >= .40*pre.ack && s.Unsent > 4096 && s.Unsent > c.guard.Unsent &&
			float64(s.Unsent)/ack >= .20 {
			return c.rebaselineDown(s, ack)
		}
		lossy := loss >= .05 || loss >= .02 && (response == "unresponsive" || response == "unknown")
		bad := lowACK || local || lossy
		if relieved && !local && !lowACK && response != "unknown" && (s.Peak.Seconds() <= waitLimit || loss < .03 && response != "unresponsive") {
			lossy = false // still postpone upward probes on a loss warning
		}
		if c.lossReview && (loss >= .02 || response == "unknown" || local || lowACK) {
			return c.withdraw("sustained shaping loss")
		}
		if lossy && c.lossy {
			// High-RTT CUBIC flows behind a multi-second Unsent buffer need
			// 2-3 inner RTTs to finish backing off after shaping starts. Grant
			// bounded grace while Unsent is actively draining and either loss
			// falls, CAKE delay is below target, or CAKE delay is collapsing.
			// Never bypass consecutive non-collapsing TUN congestion.
			unsentDraining := s.Unsent < c.guard.Unsent &&
				(s.Unsent == 0 ||
					float64(s.Unsent)/max(ack, 1) <= .85*c.initialWait ||
					c.guard.Unsent > 0 && float64(c.guard.Unsent-s.Unsent) >= .15*float64(c.guard.Unsent))
			delayCollapsing := s.Delay > 0 && c.guard.Delay > 0 && s.Delay <= c.guard.Delay/2
			activeDrainGrace := c.phase == "drain" && c.lossGrace < 3 && s.At.Sub(c.started) < 30*time.Second &&
				!lowACK && aligned(c.guard, s) && packets >= minReviewPackets &&
				(!local || !c.localBad || delayCollapsing) &&
				unsentDraining &&
				(loss < c.lastLoss || s.Delay.Seconds() <= delayLimit || delayCollapsing)
			if activeDrainGrace {
				c.lossGrace++
				c.lastLoss = loss
				c.localBad, c.lowACK = local, lowACK
				c.guard = s
				c.relax = s.At.Add(time.Minute)
				return "draining"
			}
			// Only a drained, still delivering socket with falling loss and a
			// measured supply reduction earns one more fixed-rate guard window.
			crossingDrain := c.phase == "drain" || c.phase == "settle" && c.guard.At.Before(c.window[0].At)
			drained := !c.zeroSince.IsZero() && s.At.Sub(c.zeroSince) >= 3*time.Second
			stable := s.CakeBPS == c.path && c.guard.CakeBPS == c.path && c.path >= pre.rate(.85) &&
				out*8 >= .9*float64(c.path)*s.queueSpan(c.guard).Seconds()
			quiet := !local && !lowACK && !c.lowACK && growth <= packet &&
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
			c.fastRelax = s.At.Add(time.Minute)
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
		// Raising the rate from deep drain (<90%) up to the 90% drain floor
		// relieves CAKE; allow restoration when current localOK holds or Unsent
		// is already drained with bounded local delay/backlog.
		drainedSafe := s.Unsent == 0 && !c.lowACK && aligned(a, s) &&
			s.Delay.Seconds() <= hardLimit &&
			float64(s.Backlog)*s.queueSpan(a).Seconds() <= 2*hardLimit*float64(s.Dequeued-a.Dequeued)
		if !localOK && !drainedSafe || gap != "" || heavyRecovery {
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
		c.guard = s
		c.localBad, c.lossy, c.lossReview = false, false, false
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
			c.verifyBy = s.At.Add(30 * time.Second)
		}
		c.lowSince = time.Time{}
		c.quietSince = time.Time{}
		c.relax = s.At.Add(time.Minute)
		c.fastRelax = s.At.Add(time.Minute)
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
		if float64(s.Unsent)*s.At.Sub(c.prev.At).Seconds() >= .20*float64(s.Acked-c.prev.Acked) {
			c.lowSince = time.Time{}
		} else if c.lowSince.IsZero() {
			c.lowSince = c.prev.At
		}
		empty := !c.zeroSince.IsZero() && s.At.Sub(c.zeroSince) >= 2*time.Second
		low := !c.lowSince.IsZero() && s.At.Sub(c.lowSince) >= 3*time.Second
		expectedAck := expectedAckRate(pre, c.path, a, s, dt)
		delivering := float64(s.Acked-a.Acked) >= .85*expectedAck*dt && float64(s.TX-a.TX)*8 >= .9*float64(c.path)*s.tunSpan(a).Seconds()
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
			if span < 3*time.Second && !empty || q > 1 || q > .8*c.initialWait || c.extended && q > steadyWaitSeconds {
				return c.withdraw("drain incomplete")
			}
			steady := max(pre.rate(.97), pre.floor())
			if steady >= pre.rate(1) {
				steady = pre.floor()
			}
			rate := max(c.path, steady)
			if rate >= minLimit(s.Native, s.Fair) {
				return c.withdraw("policy took over")
			}
			if heavyRecovery && rate > c.path {
				return c.withdraw("TCP recovery during drain")
			}
			c.verify(s.At, rate, "verify")
			return "verify steady rate"
		}
		if !heavyRecovery && !c.extended && !s.At.Before(c.review) && span >= 5*time.Second && remaining >= 5*time.Second {
			c.review = s.At.Add(5 * time.Second)
			w := summarize(c.recent)
			var slope, now float64
			hasSlope := span >= 9*time.Second
			if hasSlope {
				slope, now = c.drainSlope(s)
			}
			late := hasSlope && slope > 0 && now-steadyWaitSeconds*w.ack > slope*remaining.Seconds()
			flat := q > 0.35 && (!hasSlope && s.Unsent >= c.window[0].Unsent || hasSlope && slope <= 0)
			if (q > 1 && late || flat) && c.response != "unresponsive" && !unsafe && localOK && w.ack >= .88*pre.ack && w.tx*8 >= .88*float64(c.path) && w.peak <= waitLimit && w.delay <= delayLimit {
				next := max(pre.rate(.85), c.path-pre.rate(.05))
				if next < c.path && (next >= pre.rate(.9) || c.deepUntil.IsZero() || s.At.Before(c.deepUntil)) {
					if next < pre.rate(.9) && c.deepUntil.IsZero() {
						c.deepUntil = s.At.Add(15 * time.Second)
					}
					c.path, c.window, c.response = next, nil, "unknown"
					return "deepen drain"
				}
			}
		}
		return "draining"
	}
	if c.phase == "probe" && span >= 3*time.Second {
		pw := waiting(c.window, 5*time.Second)
		growing3 := len(c.window) >= 4
		for i := len(c.window) - 1; growing3 && i > len(c.window)-4; i-- {
			if c.window[i].Unsent <= c.window[i-1].Unsent {
				growing3 = false
			}
		}
		rttSpike := c.baseline > 0 && s.Unsent > 4096 && s.RTT-c.baseline > max(20*time.Millisecond, c.baseline/4)
		if growing3 && (s.Unsent > 32768 || pw > .10 || rttSpike) || pw > .5 {
			return c.rollbackProbe(s)
		}
	}
	// Fast step-down detection in hold: if outer ACK drops to 40%-85% of pre.ack
	// for 3 consecutive seconds with monotonically growing Unsent (>= 300ms) while
	// TUN stays healthy, re-baseline immediately instead of waiting for 5s guard.
	if c.phase == "hold" && c.lastGood != 0 && c.rebaselines < 2 && gap == "" && localOK && len(c.recent) >= 4 {
		r0 := c.recent[len(c.recent)-4]
		rdt := s.At.Sub(r0.At).Seconds()
		growing3 := true
		for i := len(c.recent) - 1; i > len(c.recent)-4; i-- {
			if c.recent[i].Unsent <= c.recent[i-1].Unsent || c.recent[i].paused {
				growing3 = false
				break
			}
		}
		if growing3 && rdt >= 2.5 && s.Acked > r0.Acked {
			ack3 := float64(s.Acked-r0.Acked) / rdt
			if ack3 >= .40*pre.ack && ack3 < .85*pre.ack && s.Unsent > 4096 && float64(s.Unsent)/ack3 >= .30 {
				return c.rebaselineDown(s, ack3)
			}
		}
	}
	outerQuiet := s.Unsent <= 4096 && (c.baseline == 0 || s.RTT <= c.baseline+max(12*time.Millisecond, c.baseline/8))
	cakeSat := s.Queue == "cake/7f01:" && dt >= 5 &&
		float64(s.Dequeued-a.Dequeued)*8 >= .92*float64(c.path)*s.queueSpan(a).Seconds()
	bbrHeadroom := s.TCP != nil &&
		(s.TCP.BBRBwBPS > 0 && float64(s.TCP.BBRBwBPS)*pre.ratio > 1.08*float64(c.path) ||
			s.TCP.DeliveryRateBPS > 0 && float64(s.TCP.DeliveryRateBPS)*pre.ratio > 1.08*float64(c.path))
	if c.phase == "hold" && !unsafe && !recovering {
		if outerQuiet && (cakeSat || bbrHeadroom) {
			if c.quietSince.IsZero() {
				c.quietSince = s.At
			}
		} else {
			c.quietSince = time.Time{}
		}
		needQuiet := 10 * time.Second
		if c.stepUpStreak >= 1 {
			needQuiet = 3 * time.Second
		}
		if !c.quietSince.IsZero() && s.At.Sub(c.quietSince) >= needQuiet &&
			!s.At.Before(c.fastRelax) && valid >= 10*time.Second {
			return c.startStepUpProbe(s)
		}
	}
	needValid := 15 * time.Second
	if c.phase == "probe" {
		needValid = 8 * time.Second
		if c.stepUpStreak >= 1 {
			needValid = 6 * time.Second
		}
	} else if c.phase == "verify" && c.lastGood != 0 && c.path == c.lastGood && s.Unsent <= 65536 {
		needValid = 8 * time.Second
	}
	if valid < needValid || s.At.Before(c.review) || unsafe {
		return "monitoring"
	}
	w := summarize(c.window)
	wasProbe := c.phase == "probe"
	if wasProbe && w.tx*8 < .90*float64(c.path) && s.Unsent <= 4096 && s.Backlog == 0 {
		return c.withdraw("release")
	}
	// An upward probe only succeeds if outer socket queue did not build.
	if wasProbe && (s.Unsent > max(4096, c.window[0].Unsent+8192) || waiting(c.window, 5*time.Second) > .05) {
		return c.rollbackProbe(s)
	}
	if reason := c.reject(w, delayLimit, waitLimit, hardLimit); reason != "" {
		if wasProbe && (reason == "socket queue persists" || reason == "RTT regression" || reason == "TUN delay" || reason == "TUN backlog" || reason == "TUN growing") {
			return c.rollbackProbe(s)
		}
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
	if wasProbe {
		c.stepUpStreak++
		c.probeBackoff = 0
		if w.ack > c.before.ack {
			c.before.ack = w.ack
		}
		if w.tx > c.before.tx {
			c.before.tx = w.tx
		}
		if w.ratio > 0 {
			c.before.ratio = w.ratio
		}
		c.lastGood = c.path
		c.deadline = s.At.Add(5 * time.Minute)
		// Chain next step-up probe immediately while outer link stays completely
		// quiet and CAKE remains saturated (rapid step-up tracking).
		if outerQuiet && (cakeSat || bbrHeadroom) && !recovering {
			return c.startStepUpProbe(s)
		}
		c.fastRelax = s.At.Add(5 * time.Second)
		c.quietSince = s.At
	} else if c.phase == "verify" {
		c.rebaselines = 0
		c.fastRelax = s.At.Add(max(15*time.Second, c.probeBackoff))
	}
	c.phase, c.lastGood, c.verifyBy = "hold", c.path, time.Time{}
	c.deepUntil = time.Time{}
	c.deadline = s.At.Add(5 * time.Minute) // healthy rolling lease renewal
	c.review = s.At.Add(10 * time.Second)
	// Release only when shaping is no longer binding (no local queue and zero outer backlog).
	if c.stepUpStreak >= 2 && s.Unsent <= 4096 && s.Backlog == 0 && w.delay < .001 {
		return c.withdraw("release")
	}
	if !recovering && !s.At.Before(c.relax) {
		next := uint64(math.Ceil(float64(c.path)*1.04/8)) * 8
		if next <= c.path {
			next = c.path + 8
		}
		if next >= minLimit(s.Native, s.Fair) {
			return c.withdraw("policy took over")
		}
		c.verify(s.At, next, "probe")
		return "probe higher rate"
	}
	return "verified"
}

func (c *Control) rollbackProbe(s Sample) string {
	c.probeBackoff = min(35*time.Second, max(25*time.Second, c.probeBackoff+10*time.Second))
	c.stepUpStreak = 0
	c.verify(s.At, c.lastGood, "verify")
	if s.Unsent <= 65536 {
		c.review = s.At.Add(8 * time.Second)
	}
	return "probe rollback"
}

func (c *Control) startStepUpProbe(s Sample) string {
	steps := [...]float64{0.06, 0.16, 0.25, 0.30}
	frac := steps[min(c.stepUpStreak, len(steps)-1)]
	next := uint64(math.Ceil(float64(c.path)*(1+frac)/8)) * 8
	if next <= c.path {
		next = c.path + 8
	}
	if next >= minLimit(s.Native, s.Fair) {
		return c.withdraw("policy took over")
	}
	c.verify(s.At, next, "probe")
	if c.stepUpStreak >= 1 {
		c.review = s.At.Add(6 * time.Second)
		c.verifyBy = s.At.Add(15 * time.Second)
	}
	return "probe higher rate"
}

func (c *Control) rebaselineDown(s Sample, ack float64) string {
	ratio := c.before.ratio
	if ratio <= 0 {
		ratio = 1
	}
	qNew := float64(s.Unsent) / ack
	c.before.ack = ack
	c.before.tx = ack * ratio
	c.before.queued = max(qNew, .5)
	c.initialWait = max(qNew, .25)
	frac := min(0.15, max(0.08, qNew/8.0))
	next := max(c.before.rate(.85), c.before.rate(1-frac))
	if next >= minLimit(s.Native, s.Fair) {
		return c.withdraw("policy took over")
	}
	c.phase, c.path, c.window = "drain", next, nil
	c.lastGood = 0
	c.started, c.guard = s.At, s
	c.review = s.At.Add(5 * time.Second)
	c.verifyBy = time.Time{}
	c.lowACK, c.localBad, c.lossy, c.lossReview = false, false, false, false
	c.lossGrace, c.extended, c.rechecking = 0, false, false
	c.zeroSince, c.lowSince, c.quietSince = time.Time{}, time.Time{}, time.Time{}
	c.response = "unknown"
	c.supplyBefore = c.before.tx
	if len(c.recent) >= 2 {
		if dt := s.tunSpan(c.recent[0]).Seconds(); dt > 0 && s.TX > c.recent[0].TX {
			c.supplyBefore = max(c.supplyBefore, float64(s.TX-c.recent[0].TX)/dt)
		}
	}
	c.rebaselines++
	c.stepUpStreak = 0
	if next < c.before.rate(.90) {
		c.deepUntil = s.At.Add(15 * time.Second)
	} else {
		c.deepUntil = time.Time{}
	}
	return "rebaseline down"
}

// Compare adjacent five-second medians at their actual midpoints.
func (c *Control) drainSlope(s Sample) (float64, float64) {
	prior := c.window[:len(c.window)-len(c.recent)+1]
	old, start := medianQueue(prior, 5*time.Second)
	now, _ := medianQueue(c.recent, 5*time.Second)
	return (old - now) / (s.At.Sub(start.At).Seconds() / 2), now
}

func (c *Control) reject(w comparison, delayLimit, waitLimit, hardLimit float64) string {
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
	case !w.delays || w.delay > delayLimit || w.peak > waitLimit || w.maxPeak > hardLimit:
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
	allBuckets := true
	for i := range buckets {
		if durations[i] <= 0 {
			allBuckets = false
			continue
		}
		buckets[i] /= durations[i]
		backlog[i] /= durations[i]
	}
	slices.Sort(waits)
	if waits[(95*len(waits)-1)/100] > waitLimit {
		return "TUN backlog"
	}
	// Slower dequeues can inflate estimated wait at constant queue depth.
	// Require meaningful absolute and relative delay/backlog growth to avoid
	// false withdrawals on stationary healthy CAKE queues.
	packet := float64(last.Dequeued-first.Dequeued) / float64(last.Packets-first.Packets)
	if allBuckets &&
		buckets[0] > buckets[1] && buckets[1] > buckets[2] &&
		buckets[0] > max(.010, .5*delayLimit) &&
		buckets[0]-buckets[2] > max(.005, .20*delayLimit) &&
		backlog[0] > backlog[1] && backlog[1] > backlog[2] &&
		backlog[0]-backlog[2] > max(2*packet, .25*backlog[2]) {
		return "TUN growing"
	}
	return ""
}

// expectedAckRate bounds the expected outer ACK rate over [start, s] by what
// was already buffered in the outer socket at start plus what CAKE can feed
// through path when the outer socket has drained empty at s.
func expectedAckRate(pre comparison, path uint64, start, s Sample, dt float64) float64 {
	if path > 0 && pre.ratio > 0 && s.Unsent <= 4096 && dt > 0 {
		return min(pre.ack, float64(start.Unsent)/dt+float64(path)/(8*pre.ratio))
	}
	return pre.ack
}
