package autotune

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

func pathFingerprint(exit string) string {
	if exit == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(exit))
	return hex.EncodeToString(sum[:8])
}

// Status is deliberately separate from the private sampling data.
type Status struct {
	At        time.Time
	Service   string
	ReadOnly  bool
	Sessions  []SessionStatus
	Resources ResourceStatus `json:",omitzero"`
	CollectUS int64          `json:",omitzero"`
	AppliedAt time.Time      `json:",omitzero"`
}

type SessionStatus struct {
	QueueStats
	TCP                                                                  *ocserv.TCPInfo `json:",omitempty"`
	TCPAt, TUNAt, QueueAt                                                time.Time       `json:",omitzero"`
	UDPStart, UDPEnd                                                     time.Time       `json:",omitzero"`
	UDPState                                                             string          `json:",omitzero"`
	PathKey                                                              string          `json:",omitempty"`
	PreviousPhase, Queue                                                 string
	PreviousPathBPS, SentDelta, DequeuedBytes, DeviceDrops, DataSegments uint64
	IntervalUS                                                           int64
	DemandPaused                                                         bool
	SupplyResponse                                                       string    `json:",omitempty"`
	RetryAfter                                                           time.Time `json:",omitzero"`
	FailedBPS, PreviousGoodBPS                                           uint64    `json:",omitzero"`
	FailureReason                                                        string    `json:",omitempty"`
	Unlimited                                                            bool      `json:",omitzero"`
	Phase                                                                string
	ReferenceBPS, AckDelta, TXDelta                                      uint64
	Candidate10BPS                                                       uint64 `json:",omitzero"`
	WaitUS, RemainingMS                                                  int64
	ValidSamples                                                         int
	AppLimited, RwndLimited, NativeLimited                               bool
	Device, Candidate, Protocol, Reason, BudgetSource                    string
	NativeKnown, QueueValid, DelayValid                                  bool
	NativeBPS, FairBPS, PathBPS, EffectiveBPS, BudgetBPS                 uint64
	BaselineUS, RTTUS, DelayUS, PeakUS                                   int64
	RTTDeltaUS                                                           *int64 `json:",omitzero"`
	UnsentBytes, BacklogBytes, Drops, Packets, Retrans, Segments         uint64
	NextReview                                                           time.Time
	Deadline                                                             time.Time `json:",omitzero"`
}

type engine struct {
	sampler  ocserv.Sampler
	udp      udpSampler
	started  time.Time
	prepared map[string]transaction.AutoTarget // nil for offline preview
	live     map[string]transaction.AutoLive   // current-tick RTNL snapshot for AutoWriter fast-path
	tracks   map[string]*track
	groups   map[string]*group
	resourceMonitor
}

type track struct {
	reading
	control                           Control
	protocol                          string
	confirmed                         int
	previousTX, previousTCP           float64
	since                             time.Time
	inner, outer, need, fair, applied uint64
	bound                             bool
	unlimited                         bool
	idleSince                         time.Time
}

func (m *track) observe(r reading) {
	p, s := m.session, r.session
	prev, now := m.sample, r.sample
	dt := now.tunSpan(prev)
	newSession := p.Identity != s.Identity || p.Worker != s.Worker || p.Account != s.Account || p.Index != s.Index || p.Protocol != s.Protocol
	if newSession || !now.comparable(prev) ||
		p.NativeKnown != s.NativeKnown || p.NativeBPS != s.NativeBPS || now.TX < prev.TX || s.Sent < p.Sent || s.Acked < p.Acked ||
		s.Retrans < p.Retrans || s.Segments < p.Segments || s.RwndLimited < p.RwndLimited {
		protocol := "unknown"
		if p.Device != "" && (p.Protocol != s.Protocol || p.Worker != s.Worker) {
			protocol = "switching"
		}
		deadline, deepUntil := m.control.deadline, m.control.deepUntil
		*m = track{reading: r, protocol: protocol}
		if !newSession {
			m.control.deadline = deadline
			m.control.deepUntil = deepUntil
		}
		return
	}
	tx, tcp := now.TX-prev.TX, s.Sent-p.Sent
	udp := uint64(0)
	if s.Protocol == "dtls" && r.outer >= m.reading.outer {
		udp = r.outer - m.reading.outer
	}
	// Native shaping happens after the TUN. Use its ceiling only to identify
	// the channel, never to synthesize delivered bytes for either controller.
	expected := float64(tx)
	nativeBound := s.NativeKnown && s.NativeBPS > 0 && expected*8 >= .95*float64(s.NativeBPS)*dt.Seconds()
	if nativeBound {
		expected = min(expected, float64(s.NativeBPS)/8*dt.Seconds())
	}
	previous := m.protocol
	// TUN supplies new bytes to the TCP send buffer, not directly to the
	// wire. Account for both accumulation and draining across sample edges.
	accepted := float64(tcp) + float64(s.Unsent) - float64(p.Unsent)
	match := func(sent, want float64) bool { return sent >= .8*want && sent <= 1.5*want }
	tls := match(accepted, expected) || m.protocol == "tls" && m.previousTX > 0 && tcp > 0 &&
		match(accepted+m.previousTCP, expected+m.previousTX)
	m.previousTX, m.previousTCP = 0, 0
	if s.Protocol == "tls" && expected >= 4096 {
		m.previousTX, m.previousTCP = expected, accepted
	}
	switch {
	case s.Protocol != "tls" && s.Protocol != "dtls":
		m.protocol = s.Protocol
	case tx == 0: // Idle sockets provide no evidence of a protocol change.
	case expected < 4096:
		m.confirmed = 0
	case s.Protocol == "tls" && tls,
		s.Protocol == "dtls" && (float64(udp) >= .8*expected && float64(udp) <= 2*expected || r.udpActive && r.outer == 0) && float64(tcp) < expected/10:
		m.confirmed++
		if m.confirmed >= 2 {
			m.protocol = s.Protocol
		}
	case s.Protocol == "dtls" && float64(tcp) >= .8*expected && float64(udp) < expected/10:
		m.protocol = "fallback"
		m.confirmed = 0
	case s.Protocol == "dtls" && r.udpState == "unsampled" && m.protocol == "dtls" && float64(tcp) < expected/10:
		// No new evidence. Do not count it toward another confirmation.
		m.confirmed = 0
	default:
		m.protocol = "unknown"
		m.confirmed = 0
	}
	if previous != m.protocol {
		m.control = Control{deadline: m.control.deadline, deepUntil: m.control.deepUntil}
	}
	if previous != m.protocol || r.root.identity != m.root.identity || r.outer < m.reading.outer || r.skip != "" || m.skip != "" {
		m.since = time.Time{}
		m.fair = 0
	} else {
		m.inner += tx
		m.outer += r.outer - m.reading.outer
		m.bound = m.bound || now.Backlog > 0 || (m.protocol == "tls" && s.Unsent > 4096) ||
			float64(tx)*8/dt.Seconds() >= .95*float64(minLimit(m.applied, s.NativeBPS))
	}
	r.sample.Limited = nativeBound
	r.sample.AppLimited = s.AppLimited
	r.sample.RwndLimited = s.RwndLimited > p.RwndLimited
	m.reading = r
}

func (e *engine) step(at time.Time, rows []reading, preview bool) ([]SessionStatus, map[string]transaction.AutoTarget) {
	tracks := make(map[string]*track)
	members := map[string][]*track{}
	for _, r := range rows {
		if r.sample.At.IsZero() {
			r.sample.At = at
		}
		r.sample.TCP = r.session.TCP
		if !r.sample.synchronized(at) {
			r.skip = "stale or skewed counters"
			r.sample.QueueValid = false
		}
		m := e.tracks[r.session.Device]
		if m == nil {
			m = &track{}
		}
		m.observe(r)
		tracks[r.session.Device] = m
		if r.skip == "" && (m.protocol == "tls" || m.protocol == "dtls") && r.root.identity != "" {
			members[r.root.identity] = append(members[r.root.identity], m)
		} else {
			m.fair = 0
		}
	}
	e.tracks = tracks
	groups := map[string]*group{}
	for key, list := range members {
		g := e.groups[key]
		if g == nil {
			g = &group{}
		}
		stamp := list[0].sample.QueueAt
		if stamp.IsZero() {
			stamp = at
		}
		g.allocate(stamp, list[0].root, list, e.resources.Reason != "")
		groups[key] = g
		for _, m := range list {
			if g.start == stamp || m.since.IsZero() {
				m.since = stamp
				m.inner, m.outer, m.bound = 0, 0, false
			}
		}
	}
	e.groups = groups
	targets := map[string]transaction.AutoTarget{}
	status := make([]SessionStatus, 0, len(rows))
	for _, r := range rows {
		s := r.session
		m := tracks[s.Device]
		sample := m.sample
		sample.Fair = m.fair
		sample.PauseTrial = e.resources.Reason != ""
		sample.Eligible = m.protocol == "tls" && s.BBR && m.skip == ""
		prev := m.control.prev
		previousPath, previousPhase, before := m.control.path, m.control.phase, m.control.before
		wasActive := previousPath != 0
		d := m.control.Step(sample)
		v := SessionStatus{Device: s.Device, Candidate: s.Protocol, Protocol: m.protocol, NativeKnown: s.NativeKnown, NativeBPS: s.NativeBPS, FairBPS: m.fair, PathBPS: d.Path,
			BaselineUS: d.Baseline.Microseconds(), Reason: d.Reason, Deadline: d.Deadline, NextReview: at.Add(time.Second), BudgetSource: "unknown",
			QueueValid: sample.QueueValid, DelayValid: sample.DelayValid, BacklogBytes: sample.Backlog, Drops: sample.Drops, Packets: sample.Packets, DelayUS: sample.Delay.Microseconds(), PeakUS: sample.Peak.Microseconds()}
		v.QueueStats = sample.QueueStats
		v.TCPAt, v.TUNAt, v.QueueAt = sample.At, sample.TUNAt, sample.QueueAt
		v.UDPStart, v.UDPEnd, v.UDPState = m.udpStart, m.udpEnd, m.udpState
		v.PathKey = pathFingerprint(sample.exit)
		v.Phase = m.control.phase
		if v.Phase == "" {
			v.Phase = "learn"
		}
		v.PreviousPhase, v.PreviousPathBPS = previousPhase, previousPath
		v.Queue, v.DequeuedBytes, v.DeviceDrops = sample.Queue, sample.Dequeued, sample.DeviceDrops
		v.ReferenceBPS = max(before.rate(1), m.control.before.rate(1))
		v.Candidate10BPS = m.control.candidate10
		v.DemandPaused = m.control.demandPaused
		v.SupplyResponse = m.control.response
		if failure := m.control.retry; failure.backoff != 0 {
			v.FailedBPS, v.PreviousGoodBPS, v.FailureReason = failure.rate, failure.good, failure.reason
			if d.Path == 0 {
				v.SupplyResponse = failure.response
				v.RetryAfter = failure.until
			}
		}
		for i, x := range m.control.window {
			if i > 0 && !x.paused {
				v.ValidSamples++
			}
		}
		v.AppLimited, v.RwndLimited, v.NativeLimited = sample.AppLimited, m.control.prev.RwndLimited, sample.Limited
		if !d.Deadline.IsZero() {
			v.RemainingMS = d.Deadline.Sub(at).Milliseconds()
		}
		if !prev.At.IsZero() && sample.TX >= prev.TX {
			v.IntervalUS = sample.At.Sub(prev.At).Microseconds()
			v.TXDelta = sample.TX - prev.TX
		}
		if m.protocol == "tls" {
			v.TCP = sample.TCP
			v.DataSegments = sample.Segments
			if !prev.At.IsZero() && sample.Sent >= prev.Sent {
				v.SentDelta = sample.Sent - prev.Sent
			}
			if !prev.At.IsZero() && sample.Acked > prev.Acked {
				v.AckDelta = sample.Acked - prev.Acked
				v.WaitUS = int64(float64(sample.Unsent) * float64(v.IntervalUS) / float64(v.AckDelta))
			}
			v.RTTUS = s.RTT.Microseconds()
			if d.Baseline > 0 && s.RTT > 0 {
				v.RTTDeltaUS = new(v.RTTUS - v.BaselineUS)
			}
			v.UnsentBytes = s.Unsent
			v.Retrans = s.Retrans
			v.Segments = s.Segments
		}
		if g := groups[m.root.identity]; g != nil && g.budget > 0 {
			v.BudgetSource = "fixed CAKE + conntrack"
			v.BudgetBPS = g.budget
		}
		switch {
		case m.skip != "":
			v.Reason = m.skip
		case m.protocol != "tls" && m.protocol != "dtls":
			v.Reason = "data channel unconfirmed"
		case m.fair != 0 && d.Path == 0 && !wasActive && (d.Reason == "" || d.Reason == "sampling" || d.Reason == "no stable reference"):
			v.Reason = "fair allocation"
		case !sample.Eligible:
			v.Reason = "no TLS + BBR path trial"
		}
		rate := minLimit(m.fair, d.Path)
		owned := m.applied != 0 || m.unlimited
		m.applied = 0
		m.unlimited = false
		if rate < math.MaxUint64 && (s.NativeBPS == 0 || rate < s.NativeBPS) && !preview {
			targets[s.Device] = transaction.AutoTarget{Index: s.Index, Identity: s.Identity, Rate: rate}
			m.applied = rate
		} else if !preview && owned && sample.Eligible && sample.Queue == "cake/7f01:" && at.Before(d.Deadline) {
			// Keep the owned root through busy retries, never beyond its lease.
			if sample.TX != prev.TX || sample.Backlog != 0 || sample.Unsent != 0 || sample.Sent != prev.Sent {
				m.idleSince = time.Time{}
			} else if m.idleSince.IsZero() {
				m.idleSince = prev.At
			}
			if m.idleSince.IsZero() || at.Sub(m.idleSince) < 5*time.Second {
				targets[s.Device] = transaction.AutoTarget{Index: s.Index, Identity: s.Identity, Unlimited: true}
				m.unlimited, v.Unlimited = true, true
			}
		}
		if !m.unlimited {
			m.idleSince = time.Time{}
		}
		if preview && d.Path != 0 {
			m.control.withdraw("preview")
		}
		v.EffectiveBPS = s.NativeBPS
		if t, ok := e.prepared[s.Device]; ok && t.Index == s.Index && t.Identity == s.Identity && sample.Queue == "cake/7f01:" && m.applied == 0 {
			v.Unlimited = true
		}
		if m.applied != 0 {
			v.EffectiveBPS = m.applied
		}
		status = append(status, v)
	}
	return status, targets
}
