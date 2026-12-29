package autotune

import (
	"math"
	"slices"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
)

// Missing optional tc statistics must remain distinguishable from zero.
type QueueStats struct {
	MTU, CakeBPS                   uint64  `json:",omitzero"`
	TinBytes                       *uint64 `json:",omitzero"`
	ECNMarks, ACKDrops, Overlimits *uint64 `json:",omitzero"`
	MemoryPeak, MemoryLimit        *uint64 `json:",omitzero"`
}

// Sample describes one connection. Unsent and Backlog are byte gauges;
// Acked/Sent (outer TCP) and TX (inner TUN) are cumulative bytes.
type Sample struct {
	QueueStats
	TCP                                       *ocserv.TCPInfo
	At, TUNAt, QueueAt                        time.Time // TCP, device, qdisc
	RTT                                       time.Duration
	Acked, Unsent, Retrans, Segments, Sent    uint64
	TX, Drops, Packets, Backlog, Native, Fair uint64
	Dequeued, DeviceDrops                     uint64
	exit                                      string
	PathKey                                   string
	paused                                    bool // exclude this interval from demand time, never from safety counters
	Queue                                     string
	Delay, Peak                               time.Duration
	Eligible, Limited, QueueValid, DelayValid bool
	AppLimited, RwndLimited                   bool
	PauseTrial                                bool
}

// One tenth of the nominal sampling period. Historical single-clock traces
// use At for all counters; a partial set of live timestamps is never valid.
const maxSkew = 100 * time.Millisecond

const trialWait = 150 * time.Millisecond

func (s Sample) synchronized(now time.Time) bool {
	if s.TUNAt.IsZero() && s.QueueAt.IsZero() {
		return true
	}
	for _, stamp := range []time.Time{s.At, s.TUNAt, s.QueueAt} {
		if age := now.Sub(stamp); age < 0 || age > time.Second/2 || stamp.Sub(s.At).Abs() > maxSkew {
			return false
		}
	}
	return s.QueueAt.Sub(s.TUNAt).Abs() <= maxSkew
}

func (s Sample) tunSpan(p Sample) time.Duration {
	if s.TUNAt.IsZero() {
		return s.At.Sub(p.At)
	}
	return s.TUNAt.Sub(p.TUNAt)
}

func (s Sample) queueSpan(p Sample) time.Duration {
	if s.QueueAt.IsZero() {
		return s.At.Sub(p.At)
	}
	return s.QueueAt.Sub(p.QueueAt)
}

func (s Sample) comparable(p Sample) bool {
	dt := s.At.Sub(p.At)
	for _, span := range []time.Duration{dt, s.tunSpan(p), s.queueSpan(p)} {
		if span < time.Second/2 || span > 2*time.Second || (span-dt).Abs() > maxSkew {
			return false
		}
	}
	return true
}

type Decision struct {
	Path     uint64 // bit/s; zero withdraws only the path proposal
	Baseline time.Duration
	Reason   string
	Deadline time.Time
}

// Control belongs to a single connection and protocol. The zero value observes.
type Control struct {
	prev                                        Sample
	baseline                                    time.Duration
	stepSince                                   time.Time
	pressure                                    int
	deepQueue                                   time.Duration
	window                                      []Sample
	before                                      comparison
	path                                        uint64
	deadline, relax                             time.Time
	changed                                     bool
	phase                                       string
	started, review, verifyBy, pause, deepUntil time.Time
	lowSince                                    time.Time
	zeroSince                                   time.Time
	candidate10                                 uint64
	lastGood                                    uint64
	initialWait                                 float64
	recent                                      []Sample
	localBad, lowACK, demandPaused              bool
	guard                                       Sample
	gapUntil                                    time.Time
	settleUntil                                 time.Time
	extended, rechecking                        bool
	resumeUntil                                 time.Time
	resumeRate, resumeGood                      uint64
	response                                    string
	supplyBefore                                float64
	lossy                                       bool
	lastLoss                                    float64
	lossReview                                  bool
	retry                                       trialFailure
	rebaselines                                 int
	stepUpStreak                                int
	probeBackoff                                time.Duration
	fastRelax                                   time.Time
	quietSince                                  time.Time
	lossGrace                                   int
}

type trialFailure struct {
	until            time.Time
	backoff          time.Duration
	reason, response string
	rate, good       uint64
	demand           float64
}

// Step assumes the caller verifies each proposed rate before the next sample.
func (c *Control) Step(s Sample) Decision {
	c.candidate10 = 0
	c.demandPaused = false
	if s.exit == "" && s.PathKey != "" {
		s.exit = s.PathKey
	}
	if s.TCP != nil && c.prev.TCP != nil {
		if s.TCP.BusyUS >= c.prev.TCP.BusyUS && s.TCP.RwndUS >= c.prev.TCP.RwndUS {
			busy := s.TCP.BusyUS - c.prev.TCP.BusyUS
			rwnd := s.TCP.RwndUS - c.prev.TCP.RwndUS
			s.RwndLimited = rwnd > 0 && rwnd <= busy && rwnd*5 >= busy
		} else {
			s.RwndLimited = false
		}
	}
	changed := s.exit != c.prev.exit || s.MTU != c.prev.MTU || !s.Eligible || s.Native != c.prev.Native || s.Fair != c.prev.Fair
	reason := c.advance(s)
	if c.retry.backoff != 0 && c.retry.until.IsZero() {
		c.retry.until = s.At.Add(c.retry.backoff)
	}
	if changed || reason == "idle tunnel" || reason == "expired" || reason == "verified" || reason == "release" {
		c.retry = trialFailure{}
	}
	c.prev = s
	return Decision{Path: c.path, Baseline: c.baseline, Reason: reason, Deadline: c.deadline}
}

func (c *Control) withdraw(reason string) string {
	// Interrupted comparisons and retries share the original deadline.
	if c.path != 0 && reason != "release" && reason != "application limited" && reason != "idle tunnel" && reason != "preview" {
		backoff := 30 * time.Second
		if c.retry.reason == reason {
			backoff = min(2*c.retry.backoff, 2*time.Minute)
		}
		c.retry = trialFailure{backoff: backoff, reason: reason, response: c.response, rate: c.path, good: c.lastGood, demand: c.before.tx}
	}
	*c = Control{baseline: c.baseline, deadline: c.deadline, deepUntil: c.deepUntil, demandPaused: c.demandPaused, retry: c.retry}
	return reason
}

// Only a demand interruption may carry a reference across queue restoration.
func (c *Control) idle(s Sample, reason string) string {
	until, rate, good := c.resumeUntil, c.resumeRate, c.resumeGood
	if c.path != 0 && !c.localBad && !c.lossy && !c.lowACK && s.exit != "" && s.Fair == c.prev.Fair {
		rate, good = c.before.rate(1), c.lastGood
		until = s.At.Add(15 * time.Second)
		if good != 0 {
			until = s.At.Add(30 * time.Second)
		}
	}
	c.withdraw(reason)
	c.resumeUntil, c.resumeRate, c.resumeGood = until, rate, good
	return reason
}

func (c *Control) advance(s Sample) string {
	p := c.prev
	pathChanged := p.exit != s.exit || p.MTU != s.MTU
	if pathChanged || !s.Eligible || s.Native != p.Native {
		c.baseline = 0
	}
	if !c.deadline.IsZero() && !s.At.Before(c.deadline) {
		c.deadline = time.Time{}
		c.deepUntil = time.Time{}
		return c.withdraw("expired")
	}
	if !s.Eligible || !p.Eligible || s.Native != p.Native || !s.At.After(p.At) ||
		s.Acked < p.Acked || s.Sent < p.Sent || s.TX < p.TX || s.Retrans < p.Retrans ||
		s.Segments < p.Segments || s.DeviceDrops < p.DeviceDrops || (s.Queue == p.Queue && (s.Packets < p.Packets || s.Drops < p.Drops || s.Dequeued < p.Dequeued)) {
		c.baseline = 0
		return c.withdraw("reset")
	}
	dt := s.At.Sub(p.At)
	switch {
	case !s.comparable(p) || s.RTT <= 0:
		return c.withdraw("invalid interval or RTT")
	case s.RwndLimited && (s.TCP == nil || p.TCP == nil):
		return c.withdraw("receive window limited")
	case s.Limited:
		return c.withdraw("native rate limited")
	case s.DeviceDrops > p.DeviceDrops && (c.path != 0 || s.Unsent <= 4096):
		return c.withdraw("TUN device drop")
	case !s.QueueValid || s.Queue == "" || (s.DelayValid && (s.Delay < 0 || s.Peak < 0)):
		return c.withdraw("invalid queue metrics")
	case c.path != 0 && !s.DelayValid:
		return c.withdraw("missing shaped delay")
	}
	bound := func(rate uint64) uint64 {
		return minLimit(minLimit(s.Native, rate), c.path)
	}
	if pathChanged || (c.resumeRate != 0 && (p.Fair != s.Fair || !s.At.Before(c.resumeUntil))) {
		return c.withdraw("path reference invalidated")
	}
	if bound(p.Fair) != bound(s.Fair) || c.path == 0 && p.Fair != s.Fair {
		return c.withdraw("effective limit changed")
	}
	if c.path != 0 && !c.verifyBy.IsZero() && s.At.After(c.verifyBy) {
		return c.withdraw("verification timeout")
	}
	changed := c.changed
	c.changed = false
	if s.Queue != p.Queue || !p.QueueValid {
		// A replacement starts a new counter epoch. Never subtract across it.
		if changed || c.resumeRate != 0 && p.Queue == "cake/7f01:" && (s.Queue == "fq_codel/0:" || s.Queue == "fq/0:") {
			c.guard = s
			return "queue transition"
		}
		return c.withdraw("queue changed")
	}
	if s.TX == p.TX && s.Backlog == 0 && s.Unsent == 0 {
		return c.idle(s, "idle tunnel")
	}
	gap := ""
	bufferBound := false
	recovering := s.TCP != nil && s.TCP.CAState == 3
	if a, b := p.TCP, s.TCP; a != nil && b != nil {
		busy, rwnd, sndbuf := b.BusyUS-a.BusyUS, b.RwndUS-a.RwndUS, b.SndbufUS-a.SndbufUS
		if b.BusyUS < a.BusyUS || b.RwndUS < a.RwndUS || b.SndbufUS < a.SndbufUS || rwnd > busy || sndbuf > busy-rwnd {
			return c.withdraw("invalid TCP timers")
		}
		rwndSig := rwnd > 0 && rwnd*5 >= busy
		// A closed window, consecutive significant pressure (>=20% busy time),
		// or a majority of busy time blocked by the receiver cannot support a
		// path capacity estimate. Ignore microsecond-level jitter.
		if b.SendWindow != nil && *b.SendWindow == 0 || rwnd > 0 && rwnd >= busy-rwnd || rwndSig && p.RwndLimited {
			return c.withdraw("receive window limited")
		}
		bufferBound = sndbuf > 0 && sndbuf >= busy-sndbuf
		switch {
		case a.TotalRTO != nil && b.TotalRTO != nil && *a.TotalRTO != *b.TotalRTO:
			gap = "TCP recovery"
		case rwndSig:
			gap = "receive window pause"
		}
	}
	tunBackpressure := false
	if s.TX == p.TX {
		drainingTail := s.Unsent == 0 || (s.Unsent < p.Unsent && s.Acked > p.Acked)
		if (c.path == 0 || c.phase == "drain" && s.At.Sub(c.started) <= 5*time.Second) && s.Unsent > 4096 && drainingTail && s.Sent > p.Sent {
			// Unshaped or newly-shaped ocserv workers can pause reading tun_fd
			// while pre-existing outer TCP SO_SNDBUF drains. Keep the window across
			// bounded gaps instead of aborting on the first tick.
			tunBackpressure = true
			if gap == "" {
				gap = "TUN backpressure"
			}
		} else if drainingTail {
			return c.idle(s, "idle tunnel")
		} else {
			return c.withdraw("no TUN input")
		}
	}
	if !tunBackpressure && (s.Packets == p.Packets || s.Dequeued == p.Dequeued) {
		return c.withdraw("missing packet evidence")
	}
	// Linux TCP_CA_Recovery can still deliver new data. Loss and recovery
	// without forward progress keep the original bounded pause.
	if s.TCP != nil && (s.TCP.CAState >= 4 || recovering && (s.Sent == p.Sent || s.Acked == p.Acked || s.Segments == p.Segments)) {
		gap = "TCP recovery"
	}
	heavyRecovery := recovering
	if recovering && gap == "" && s.Sent > p.Sent && s.Acked > p.Acked && s.Segments > p.Segments {
		if float64(s.Retrans-p.Retrans) < 0.03*float64(s.Segments-p.Segments) {
			heavyRecovery = false
		}
	}
	if gap == "" {
		switch {
		case s.Sent == p.Sent && s.Acked == p.Acked:
			gap = "TCP stall"
		case s.Sent == p.Sent && s.Unsent > p.Unsent:
			gap = "send pause"
		case s.Sent == p.Sent || s.Segments == p.Segments:
			return c.withdraw("inconsistent TCP input")
		case s.Acked == p.Acked:
			gap = "ACK pause"
		}
	}
	// Alternating send and ACK gaps must not renew the same pause forever.
	if gap != "" {
		if c.gapUntil.IsZero() {
			c.gapUntil = p.At.Add(2 * min(2500*time.Millisecond, max(time.Second, s.RTT)))
		}
		if !s.At.Before(c.gapUntil) {
			if tunBackpressure {
				return c.idle(s, "idle tunnel")
			}
			return c.withdraw("no TCP progress")
		}
	} else {
		c.gapUntil = time.Time{}
	}
	s.paused = gap != ""
	fullWindow := len(c.window) > 0 && s.At.Sub(c.window[0].At) >= 30*time.Second
	if c.path == 0 {
		// Pauses must not let stale delivery evidence outlive the learning window.
		for len(c.window) > 0 && s.At.Sub(c.window[0].At) > 30*time.Second {
			c.window = c.window[1:]
		}
		if s.AppLimited && !s.paused {
			// The delivery-rate flag describes a saved sample. Require a
			// persistent, non-draining socket queue and actual new input.
			ack := float64(s.Acked-p.Acked) / dt.Seconds()
			high, draining := trialBacklog(s.Unsent, p.Unsent, ack)
			if float64(s.Sent-p.Sent)+float64(s.Unsent)-float64(p.Unsent) <= 0 {
				return c.idle(s, "application limited")
			}
			if !high || draining || p.Unsent <= 4096 && !bufferBound {
				// A short drain may have emptied the immediately preceding
				// sample. Use the same recent median as trial admission.
				if len(c.window) < 2 || c.window[len(c.window)-1].paused || waiting(c.window, 5*time.Second) < trialWait.Seconds() {
					return c.idle(s, "application limited")
				}
				s.paused, gap = true, "application pause"
			}
		}
		tx := float64(s.TX-p.TX) / s.tunSpan(p).Seconds()
		if tx*8 >= float64(bound(s.Fair)) {
			return c.withdraw("already limited")
		}
		if !s.paused {
			// Include the gap in the ACK rate, but not in learning time.
			start := p
			for i := len(c.window) - 1; i > 0 && c.window[i].paused; i-- {
				start = c.window[i-1]
			}
			c.observe(s, float64(s.Acked-start.Acked)/s.At.Sub(start.At).Seconds())
		}
	} else {
		if len(c.recent) == 0 {
			c.recent = append(c.recent, p)
		}
		c.recent = append(c.recent, s)
		for s.At.Sub(c.recent[1].At) >= 5*time.Second {
			c.recent = c.recent[1:]
		}
		s.paused = s.paused || s.AppLimited && !c.loaded()
	}
	c.demandPaused = s.paused
	if len(c.window) == 0 {
		c.window = append(c.window, p)
	}
	c.window = append(c.window, s)
	var valid time.Duration
	for i := len(c.window) - 1; i > 0; i-- {
		if !c.window[i].paused {
			valid += c.window[i].At.Sub(c.window[i-1].At)
		}
		if valid >= 30*time.Second && !c.window[i-1].paused {
			c.window = c.window[i-1:]
			break
		}
	}
	if c.path != 0 {
		return c.manage(s, valid, gap, recovering, heavyRecovery)
	}
	if s.PauseTrial {
		return "resource pressure"
	}
	if s.paused {
		return gap
	}
	q := waiting(c.window, 5*time.Second)
	learn := 8 * time.Second
	if c.resumeRate != 0 {
		learn = 5 * time.Second
		if c.resumeGood != 0 {
			learn = 3 * time.Second
		}
	} else if valid >= 6*time.Second && valid < 8*time.Second && q >= 0.30 && (c.pressure >= 2 || c.deepQueue >= 6*time.Second) {
		learn = 6 * time.Second
	}
	if valid < learn {
		return "sampling"
	}
	if q < trialWait.Seconds() {
		return "sampling"
	}
	if c.pressure < 2 && c.deepQueue < learn {
		// TCP RTT excludes notsent. Require two disjoint, loaded windows
		// before using moderate socket delay without an RTT baseline.
		i := len(c.window) - 1
		for i > 0 && s.At.Sub(c.window[i].At) < 5*time.Second {
			i--
		}
		if valid < 10*time.Second || q <= steadyWaitSeconds || c.window[i].At.Sub(c.window[0].At) < 5*time.Second ||
			waiting(c.window[:i+1], 5*time.Second) <= steadyWaitSeconds || s.Unsent <= 4096 {
			return "sampling"
		}
	}
	// Never split a gap from its compensating ACK burst.
	short := func(span time.Duration) []Sample {
		i := len(c.window) - 1
		for i > 0 && (s.At.Sub(c.window[i].At) < span || c.window[i].paused) {
			i--
		}
		return c.window[i:]
	}
	learned := short(10 * time.Second)
	w := summarize(learned)
	if valid >= 10*time.Second && w.stable && w.ack*w.ratio < 1<<61 {
		c.candidate10 = w.rate(1)
	}
	if heavyRecovery {
		return "learning during TCP recovery"
	}
	resume := c.resumeRate != 0 && w.stable && math.Abs(w.ack*w.ratio*8/float64(c.resumeRate)-1) <= .1
	if !resume && valid < 10*time.Second {
		fastDeep := q >= 1 && c.deepQueue >= 6*time.Second
		fastMod := q >= 0.30 && c.pressure >= 2
		if c.resumeRate != 0 || (!fastDeep && !fastMod) || !consistentBlocks(learned) {
			return "sampling"
		}
	} else if !resume && (!w.stable || w.blocks < 2) {
		if !fullWindow || c.window[0].paused {
			return "no stable reference"
		}
		w = summarize(c.window)
	}
	if !w.stable || w.ack*w.ratio >= 1<<61 || !w.delays && s.Queue != "fq_codel/0:" && s.Queue != "fq/0:" {
		return "no stable reference"
	}
	if c.retry.backoff != 0 {
		if math.Abs(w.tx/c.retry.demand-1) > .2 {
			c.retry = trialFailure{}
		} else if s.At.Before(c.retry.until) {
			return "trial cooldown"
		}
	}
	// Preserve 95% of observed demand when the delivery estimate allows it.
	// Leave at least 1% headroom to drain. No overlap means observe only.
	if .95*w.tx > .99*w.ack*w.ratio || w.rate(.98) >= bound(s.Fair) {
		return "no feasible steady rate"
	}
	// Decouple short-term adaptive drain (85%-96% based on queue depth) from
	// the >=95% steady rate restored once the outer socket queue drains.
	steady := max(w.rate(.97), w.floor())
	cut := max(w.rate(.98), w.floor())
	if q > 0.35 {
		frac := min(0.15, max(0.04, q/12.0))
		floor := w.rate(.85)
		if !c.deepUntil.IsZero() && c.deepUntil.Sub(s.At) < 10*time.Second {
			floor = w.rate(.90)
		}
		cut = min(steady, max(floor, w.rate(1-frac)))
	}
	if cut >= w.rate(1) || float64(cut) >= w.tx*8 || cut >= bound(s.Fair) {
		return "already limited"
	}
	if resume && c.resumeGood != 0 {
		cut = min(cut, max(w.floor(), c.resumeGood))
	}
	c.resumeRate, c.resumeGood = 0, 0
	c.before, c.path, c.phase = w, cut, "drain"
	if cut < w.rate(.90) && c.deepUntil.IsZero() {
		c.deepUntil = s.At.Add(15 * time.Second)
	}
	// Compare like-sized supply windows. A burst early in learning can
	// inflate the delivery reference without being a response to shaping.
	a := short(5 * time.Second)[0]
	c.supplyBefore = min(w.tx, float64(s.TX-a.TX)/s.tunSpan(a).Seconds())
	c.initialWait, c.started, c.guard = q, s.At, s
	c.review = s.At.Add(5 * time.Second)
	if c.deadline.IsZero() {
		c.deadline = s.At.Add(5 * time.Minute)
	}
	c.window = nil
	c.changed = true
	if resume {
		return "resume trial"
	}
	return "trial"
}

// Compare two disjoint intervals rather than overlapping rolling estimates.
func consistentBlocks(samples []Sample) bool {
	if slices.ContainsFunc(samples, func(x Sample) bool { return x.paused }) {
		return false
	}
	last := samples[len(samples)-1]
	half := 4 * time.Second
	if last.At.Sub(samples[0].At) < 8*time.Second {
		half = 3 * time.Second
	}
	for i, s := range samples {
		if s.At.Sub(samples[0].At) >= half && last.At.Sub(s.At) >= half {
			a, b := summarize(samples[:i+1]), summarize(samples[i:])
			return a.stable && b.stable && math.Abs(b.ack*b.ratio/(a.ack*a.ratio)-1) <= .1
		}
	}
	return false
}

func minLimit(a, b uint64) uint64 {
	if a == 0 {
		a = math.MaxUint64
	}
	if b == 0 {
		b = math.MaxUint64
	}
	return min(a, b)
}

// Backlog preserves the manual CLI's 200 ms threshold.
func Backlog(unsent, previous, deliveredBPS uint64) (high, draining bool) {
	high = unsent > max(4096, deliveredBPS/40)
	return high, high && unsent < previous-previous/4
}

func trialBacklog(unsent, previous uint64, ackBytesPerSecond float64) (high, draining bool) {
	high = unsent > 4096 && float64(unsent) >= ackBytesPerSecond*trialWait.Seconds()
	return high, high && unsent < previous-previous/4
}

func (c *Control) observe(s Sample, ack float64) {
	// Seed RTT baseline from kernel tcp_info.tcpi_min_rtt on busy starts so
	// moderate congestion (150-500ms) is not blind while Unsent is non-zero.
	if c.baseline == 0 && s.TCP != nil && s.TCP.MinRTTUS > 0 {
		if minRTT := time.Duration(s.TCP.MinRTTUS) * time.Microsecond; minRTT <= s.RTT {
			c.baseline = minRTT
		}
	}
	rise := max(15*time.Millisecond, c.baseline/4)
	high := c.baseline > 0 && s.RTT-c.baseline >= rise
	if s.Unsent <= 4096 && s.Backlog == 0 {
		if c.baseline == 0 || s.RTT < c.baseline {
			c.baseline = s.RTT
		}
		if high {
			if c.stepSince.IsZero() {
				c.stepSince = s.At
			}
			if s.At.Sub(c.stepSince) >= 30*time.Second {
				c.baseline = s.RTT
				c.window = nil
			}
		}
	} else {
		c.stepSince = time.Time{}
	}
	if !high {
		c.stepSince = time.Time{}
	}
	queued, draining := trialBacklog(s.Unsent, c.prev.Unsent, ack)
	// notsent waits before TCP transmission and is invisible to TCP RTT.
	if queued && !draining && float64(s.Unsent) >= ack {
		c.deepQueue += s.At.Sub(c.prev.At)
	} else {
		c.deepQueue = 0
	}
	if high && queued && !draining {
		c.pressure++
	} else {
		c.pressure = 0
	}
}

type comparison struct {
	blocks                                            int
	cakeBPS                                           uint64
	ack, tx, ratio, queued, rtt, delay, peak, maxPeak float64
	stable, delays                                    bool
	invalid, lastOutlier                              bool
}

func (w comparison) rate(fraction float64) uint64 {
	return uint64(math.Ceil(w.ack*w.ratio*fraction)) * 8
}

func (w comparison) floor() uint64 {
	return max(w.rate(.95), uint64(math.Ceil(.95*w.tx))*8)
}

func summarize(samples []Sample) comparison {
	a, b := samples[0], samples[len(samples)-1]
	seconds := b.At.Sub(a.At).Seconds()
	if b.Sent == a.Sent || b.Acked == a.Acked {
		return comparison{invalid: true}
	}
	// Preserve the on-wire reference. Reject intervals dominated by a
	// filling or draining socket rather than sustained transmission.
	drift := math.Abs(float64(b.Unsent)-float64(a.Unsent)) / float64(b.Sent-a.Sent)
	delivery := float64(b.Acked-a.Acked) / float64(b.Sent-a.Sent)
	input := float64(b.Sent-a.Sent) + float64(b.Unsent) - float64(a.Unsent)
	if input <= 0 {
		return comparison{invalid: true}
	}
	w := comparison{
		cakeBPS: b.CakeBPS,
		ack:     float64(b.Acked-a.Acked) / seconds,
		tx:      float64(b.TX-a.TX) / b.tunSpan(a).Seconds(),
		ratio:   float64(b.TX-a.TX) / input * (seconds / b.tunSpan(a).Seconds()),
		invalid: drift > .1 || delivery < .9 || delivery > 1.1,
		stable:  true,
		delays:  true,
	}
	var peaks []float64
	block := a
	for i, s := range samples[1:] {
		p := samples[i]
		dt := s.At.Sub(p.At).Seconds()
		weight := dt / seconds
		w.queued += float64(s.Unsent) * weight / w.ack
		w.rtt += s.RTT.Seconds() * weight
		w.delays = w.delays && s.DelayValid
		w.delay += s.Delay.Seconds() * (s.queueSpan(p).Seconds() / b.queueSpan(a).Seconds())
		pk := s.Peak.Seconds()
		w.maxPeak = max(w.maxPeak, pk)
		peaks = append(peaks, pk)
		// Batch jitter from ACK compression and worker reads. Fold a short
		// final interval into the last block instead of ignoring it.
		span := s.At.Sub(block.At).Seconds()
		if s.At != b.At && (s.paused || span < 4.5 || b.At.Sub(s.At) < 3*time.Second) {
			continue
		}
		w.blocks++
		ack := float64(s.Acked-block.Acked) / span
		tx := float64(s.TX-block.TX) / s.tunSpan(block).Seconds()
		input := float64(s.Sent-block.Sent) + float64(s.Unsent) - float64(block.Unsent)
		outlier := math.Abs(ack/w.ack-1) > .2 || math.Abs(tx/w.tx-1) > .2
		// Never excuse inconsistent byte accounting. Only verification may
		// tolerate an isolated speed deviation followed by a healthy block.
		if input <= 0 || math.Abs(tx*span/input/w.ratio-1) > .2 || outlier && w.lastOutlier {
			w.invalid = true
		}
		w.lastOutlier = outlier
		w.stable = w.stable && !outlier && !w.invalid
		block = s
	}
	if len(peaks) >= 10 {
		slices.Sort(peaks)
		w.peak = peaks[(95*len(peaks)-1)/100]
	} else {
		w.peak = w.maxPeak
	}
	return w
}

// waiting estimates seconds of unsent data at the recent ACK rate.
func waiting(samples []Sample, span time.Duration) float64 {
	if len(samples) < 2 {
		return 0
	}
	size, a := medianQueue(samples, span)
	if size == 0 {
		return 0
	}
	b := samples[len(samples)-1]
	if b.Acked <= a.Acked {
		return math.Inf(1)
	}
	return size * b.At.Sub(a.At).Seconds() / float64(b.Acked-a.Acked)
}

func medianQueue(samples []Sample, span time.Duration) (float64, Sample) {
	b := samples[len(samples)-1]
	var sizes []uint64
	i := len(samples) - 1
	for i > 0 && b.At.Sub(samples[i].At) < span {
		sizes = append(sizes, samples[i].Unsent)
		i--
	}
	slices.Sort(sizes)
	return (float64(sizes[len(sizes)/2]) + float64(sizes[(len(sizes)-1)/2])) / 2, samples[i]
}
