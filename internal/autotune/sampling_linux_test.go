package autotune

import (
	"context"
	"testing"
	"time"
)

func TestSeparateCounterClocks(t *testing.T) {
	a := controlStart()
	a.QueueAt, a.TUNAt = a.At, a.At
	b := a
	tickControl(&b, 109000)
	b.TUNAt, b.QueueAt = b.At.Add(90*time.Millisecond), b.At
	b.Dequeued = 100000
	if !b.synchronized(b.TUNAt) || !b.comparable(a) || !aligned(a, b) || b.synchronized(b.At.Add(501*time.Millisecond)) {
		t.Fatal("expected equal rates on different clocks and rejection after expiry")
	}
	b.TUNAt = b.At.Add(101 * time.Millisecond)
	if b.synchronized(b.TUNAt) || b.comparable(a) {
		t.Fatal("skewed counters accepted")
	}
}

func TestSavedAppLimitedSample(t *testing.T) {
	for _, pending := range []uint64{0, 300000, 600000} {
		var c Control
		s := controlStart()
		c.Step(s)
		var d Decision
		for i := 1; i <= 11; i++ {
			tickControl(&s, 1000000)
			if i == 2 {
				s.RTT, s.Unsent = 125*time.Millisecond, pending
				s.Sent -= pending
			}
			if i == 3 {
				s.AppLimited = true
				s.Unsent = min(pending, 300000)
				s.Sent += pending - s.Unsent // the drained bytes were sent too
			}
			d = c.Step(s)
			want := pending == 300000 && i >= 10 || pending == 600000 && i == 11
			if (d.Path != 0) != want || pending == 600000 && i == 3 && d.Reason != "application pause" {
				t.Fatal(i, pending, d)
			}
		}
	}
}

func TestUDPWindowLifetime(t *testing.T) {
	var key flow
	var m track
	m.session.Device, m.session.Worker, m.session.Protocol = "tun", "worker", "dtls"
	m.protocol = "dtls"
	m.sample.At = time.Now()
	tracks := map[string]*track{"tun": &m}
	r := m.reading
	r.sample.At = m.sample.At.Add(time.Second)
	wanted := map[flow]*reading{key: &r}
	for _, age := range []time.Duration{0, -time.Second} {
		u := udpSampler{done: make(chan udpWindow, 1), cancel: func() {}}
		u.done <- udpWindow{start: m.sample.At.Add(age), end: r.sample.At, workers: map[flow]string{key: "worker"}, seen: map[flow]int{key: 2}, valid: true}
		r.udpActive = false
		u.sample(t.Context(), wanted, tracks)
		if r.udpActive != (age == 0) || u.done != nil {
			t.Fatal(age, r.udpState)
		}
	}
	r.sample.TX = 50000
	ctx, cancel := context.WithCancel(t.Context())
	var u udpSampler
	u.sample(ctx, wanted, tracks)
	cancel()
	u.stop()
	if r.udpState != "unsampled" || u.done != nil {
		t.Fatal(r.udpState)
	}
	m.observe(r)
	if m.protocol != "dtls" {
		t.Fatal(m.protocol)
	}
	r.sample.At = r.sample.At.Add(time.Second)
	r.sample.TX += 50000
	r.session.Sent += 50000
	m.observe(r)
	if m.protocol != "fallback" {
		t.Fatal(m.protocol)
	}
}
