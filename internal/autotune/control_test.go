package autotune

import (
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
)

func tickControl(s *Sample, inner uint64) {
	s.At = s.At.Add(time.Second)
	s.TX += inner
	s.Dequeued += inner
	s.TinBytes = new(*s.TinBytes + inner)
	s.Acked += inner * 11 / 10
	s.Sent += inner * 11 / 10
	s.Packets += 900
	s.Segments += 1000
}

func controlStart() Sample {
	return Sample{QueueStats: QueueStats{TinBytes: new(uint64)}, At: time.Unix(1, 0), RTT: 100 * time.Millisecond, Fair: 20_000_000, exit: "wan",
		Queue: "first", Eligible: true, QueueValid: true, DelayValid: true}
}

func startTrial(t *testing.T) (*Control, Sample, Decision) {
	t.Helper()
	c, s := new(Control), controlStart()
	c.Step(s)
	var d Decision
	for i := 1; i <= 10; i++ {
		tickControl(&s, 1_000_000)
		if i == 2 {
			s.RTT, s.Unsent = 125*time.Millisecond, 300_000
			s.Sent -= s.Unsent // these bytes entered the socket but have not left it
		}
		d = c.Step(s)
		if i < 10 && d.Path != 0 {
			t.Fatalf("early trial at %d: %+v", i, d)
		}
	}
	if d.Path != 7_840_000 || d.Baseline != 100*time.Millisecond || !d.Deadline.Equal(s.At.Add(5*time.Minute)) {
		t.Fatalf("trial: %+v", d)
	}
	s.RTT, s.Unsent = 110*time.Millisecond, 100_000
	return c, s, d
}

func TestPathChangeInvalidatesBaseline(t *testing.T) {
	c, s, trial := startTrial(t)
	s.exit = "alternate"
	tickControl(&s, 950_000)
	if d := c.Step(s); d.Path != 0 || d.Baseline != 0 || d.Deadline != trial.Deadline {
		t.Fatal(d)
	}
}

func TestSlowCAKESerialization(t *testing.T) {
	for _, tc := range []struct {
		mtu, rate uint64
		want      string
	}{
		{1500, 512000, "verified"},
		{900, 512000, "TUN congestion"},
		{1500, 1000000, "TUN congestion"},
		{1500, 0, "TUN congestion"},
	} {
		c, s := new(Control), controlStart()
		s.MTU, s.Queue, s.DelayValid = tc.mtu, "fq_codel/0:", false
		s.Unsent = 140800
		c.Step(s)
		var d Decision
		for range 8 {
			tickControl(&s, 64000)
			d = c.Step(s)
		}
		if d.Path != 501760 || d.Baseline != 0 {
			t.Fatal(d)
		}
		s.CakeBPS, s.Queue, s.DelayValid = tc.rate, "cake/7f01:", true
		s.Delay, s.Peak, s.Backlog = 36*time.Millisecond, 65*time.Millisecond, 3500
		s.Unsent = 0
		for range 45 {
			tickControl(&s, d.Path/8)
			s.Drops++
			d = c.Step(s)
			if d.Path == 0 || d.Reason == "verified" {
				break
			}
		}
		if d.Reason != tc.want {
			t.Fatal(tc, d)
		}
	}
}

func TestSendPauseWithDelivery(t *testing.T) {
	var c Control
	s := controlStart()
	s.RTT, s.Unsent = 4609617*time.Microsecond, 68310
	c.Step(s)
	for _, frame := range []struct{ tx, ack, pending uint64 }{
		{222268, 214390, 301070}, {230864, 221980, 535095},
		{225952, 224510, 771650}, {228104, 215534, 1003211},
	} {
		s.At = s.At.Add(time.Second)
		s.AppLimited = true
		s.TX += frame.tx
		s.Dequeued += frame.tx
		s.Packets += 180
		s.Acked += frame.ack
		s.Unsent = frame.pending
		if d := c.Step(s); d.Path != 0 || d.Reason != "send pause" {
			t.Fatal(d)
		}
	}
	s.At = s.At.Add(time.Second)
	s.TX += 220000
	s.Dequeued += 220000
	s.Packets += 180
	s.Unsent += 225000
	if d := c.Step(s); d.Reason != "no TCP progress" {
		t.Fatal(d)
	}
}

func TestTCPPressure(t *testing.T) {
	for _, tc := range []struct {
		info ocserv.TCPInfo
		want string
	}{
		{ocserv.TCPInfo{BusyUS: 1000, RwndUS: 499}, "receive window pause"},
		{ocserv.TCPInfo{BusyUS: 1000, RwndUS: 500}, "receive window limited"},
		{ocserv.TCPInfo{SendWindow: new(uint32)}, "receive window limited"},
		{ocserv.TCPInfo{BusyUS: 1000, SndbufUS: 499}, "application limited"},
		{ocserv.TCPInfo{BusyUS: 1000, SndbufUS: 500}, "sampling"},
		{ocserv.TCPInfo{BusyUS: 1000, SndbufUS: 1001}, "invalid TCP timers"},
		{ocserv.TCPInfo{TotalRTO: new(uint16(1))}, "TCP recovery"},
		{ocserv.TCPInfo{CAState: 4}, "TCP recovery"},
	} {
		var c Control
		s := controlStart()
		s.TCP = &ocserv.TCPInfo{TotalRTO: new(uint16)}
		c.Step(s)
		tickControl(&s, 1000000)
		s.TCP, s.Unsent, s.AppLimited = &tc.info, 300000, true
		s.Sent -= s.Unsent
		if d := c.Step(s); d.Reason != tc.want || d.Path != 0 {
			t.Fatal(tc, d)
		}
	}
}

func TestRecoveryLearnsWithoutChangingRate(t *testing.T) {
	var c Control
	s := controlStart()
	s.Unsent, s.TCP = 5_500_000, &ocserv.TCPInfo{CAState: 3}
	c.Step(s)
	for i := 1; i <= 10; i++ {
		tickControl(&s, 1_000_000)
		if d := c.Step(s); d.Path != 0 || d.Reason == "no TCP progress" {
			t.Fatal(i, d)
		}
	}
	s.TCP = &ocserv.TCPInfo{}
	tickControl(&s, 1_000_000)
	trial := c.Step(s)
	if trial.Path != 7_840_000 {
		t.Fatal(trial)
	}
	s.TCP = &ocserv.TCPInfo{CAState: 3}
	for i := 1; i <= 20; i++ {
		tickControl(&s, 980_000)
		s.Unsent -= 10_000
		s.Sent += 10_000
		s.Acked += 10_000
		if i > 10 {
			s.Acked -= 300_000
		}
		d := c.Step(s)
		if i < 20 && d.Path != trial.Path || i == 20 && (d.Path != 0 || d.Reason != "ACK collapse") {
			t.Fatal(i, d)
		}
	}
	c2, s, trial := startTrial(t)
	s.TCP = &ocserv.TCPInfo{CAState: 3}
	for range 65 {
		tickControl(&s, trial.Path/8)
		if d := c2.Step(s); d.Path != trial.Path {
			t.Fatal(d)
		}
	}
}

func TestRecoveryWithoutDelivery(t *testing.T) {
	for _, cause := range []string{"ack", "sent", "segments", "loss", "rto"} {
		var c Control
		s := controlStart()
		s.TCP = &ocserv.TCPInfo{TotalRTO: new(uint16)}
		c.Step(s)
		for i, want := range []string{"TCP recovery", "no TCP progress"} {
			tickControl(&s, 1_000_000)
			s.TCP = &ocserv.TCPInfo{CAState: 3}
			switch cause {
			case "ack":
				s.Acked = 0
			case "sent":
				s.Sent = 0
			case "segments":
				s.Segments = 0
			case "loss":
				s.TCP.CAState = 4
			case "rto":
				s.TCP.TotalRTO = new(uint16(i + 1))
			}
			if d := c.Step(s); d.Path != 0 || d.Reason != want {
				t.Fatal(cause, i, d)
			}
		}
	}
}

func TestLearningPauseExpiry(t *testing.T) {
	var c Control
	s := controlStart()
	s.Unsent = 300_000
	c.Step(s)
	for i := 1; i <= 75; i++ {
		tickControl(&s, 1_000_000)
		s.AppLimited = i%2 == 0 || i == 75
		if s.AppLimited {
			s.Unsent = 100_000
		} else {
			s.Unsent = 300_000
		}
		d := c.Step(s)
		if d.Path != 0 || i == 75 && d.Reason != "application limited" || i%2 == 0 && d.Reason != "application pause" {
			t.Fatal(i, d)
		}
		if i < 75 && (len(c.window) == 0 || s.At.Sub(c.window[0].At) > 30*time.Second) {
			t.Fatal("lost or stale history", i)
		}
	}
}

func TestConsecutiveWindowPressure(t *testing.T) {
	var c Control
	s := controlStart()
	s.TCP = &ocserv.TCPInfo{}
	c.Step(s)
	for i, want := range []string{"receive window pause", "receive window limited"} {
		tickControl(&s, 1000000)
		s.TCP = &ocserv.TCPInfo{BusyUS: uint64(i+1) * 1000000, RwndUS: uint64(i+1) * 100}
		if d := c.Step(s); d.Reason != want {
			t.Fatal(d)
		}
	}
}

func TestDeliveryPause(t *testing.T) {
	for _, rtt := range []time.Duration{100 * time.Millisecond, 1500 * time.Millisecond, 4 * time.Second} {
		c, s, trial := startTrial(t)
		s.RTT = rtt
		for i := 1; i <= 5; i++ {
			tickControl(&s, 950000)
			s.Acked -= 1045000
			d := c.Step(s)
			if time.Duration(i)*time.Second >= min(5*time.Second, max(2*time.Second, 2*rtt)) {
				if d.Path != 0 || d.Reason != "no TCP progress" {
					t.Fatal(i, d)
				}
				break
			}
			if d.Path != trial.Path || d.Reason != "ACK pause" {
				t.Fatal(i, d)
			}
		}
	}
	c, s, trial := startTrial(t)
	s.Queue = "cake/7f01:"
	s.Backlog = 5888
	// 86.39% of the shaped rate shows demand, but only 82% of the
	// original ACK rate: the independent two-window safety guard must fire.
	for i := 1; i <= 11; i++ {
		tickControl(&s, 820700)
		s.AppLimited = i >= 6
		if i == 7 {
			s.Acked -= 902770
		}
		if i == 8 {
			s.Acked += 902770
		}
		d := c.Step(s)
		if i == 11 {
			if d.Path != 0 || d.Reason != "ACK collapse" {
				t.Fatal(d)
			}
			break
		}
		if d.Path != trial.Path || d.Reason == "application pause" {
			t.Fatal(i, d)
		}
	}
}

func TestResumeTrial(t *testing.T) {
	for _, tc := range []struct {
		verified bool
		idle     int
		change   bool
		want     int
	}{
		{false, 2, false, 5}, {true, 16, false, 3}, {false, 16, false, 0}, {true, 30, false, 0}, {true, 2, true, 0},
	} {
		c, s, trial := startTrial(t)
		s.Queue = "cake/7f01:"
		for i := 1; i <= 36; i++ {
			tickControl(&s, 950000)
			d := c.Step(s)
			if d.Path == 0 || i == 36 && d.Reason != "verified" {
				t.Fatal(i, d)
			}
			if !tc.verified {
				break
			}
		}
		s.Unsent = 0
		for i := 0; i <= tc.idle; i++ {
			s.At = s.At.Add(time.Second)
			if d := c.Step(s); d.Path != 0 {
				t.Fatal(d)
			}
			s.Queue = "fq_codel/0:"
			if tc.change {
				s.exit = "alternate"
			}
		}
		s.Unsent, s.RTT = 300000, 130*time.Millisecond
		for i := 1; i <= 5; i++ {
			tickControl(&s, 1000000)
			if i == 1 {
				s.Sent -= s.Unsent
			}
			d := c.Step(s)
			if i == tc.want {
				if d.Reason != "resume trial" || d.Path != trial.Path || d.Deadline != trial.Deadline {
					t.Fatal(tc, i, d)
				}
				break
			}
			if d.Path != 0 {
				t.Fatal(tc, i, d)
			}
		}
	}
}

func TestControlWindows(t *testing.T) {
	c, s, trial := startTrial(t)
	s.Fair = 12_000_000
	tickControl(&s, 900_000)
	s.Queue, s.Packets = "replacement", 0
	if d := c.Step(s); d.Path != trial.Path {
		t.Fatal(d)
	}
	for i := 2; i <= 66; i++ {
		tickControl(&s, 900_000)
		d := c.Step(s)
		want := trial.Path
		if i == 66 {
			want = 8_000_000
		}
		if d.Path != want || d.Deadline != trial.Deadline {
			t.Fatalf("second %d: %+v", i, d)
		}
	}
	s.Fair = 6_000_000
	tickControl(&s, 900_000)
	if d := c.Step(s); d.Path != 0 {
		t.Fatal(d)
	}
	s.Fair = 20_000_000
	s.RTT, s.Unsent = 125*time.Millisecond, 300_000
	// Delay the retry so the original lease expires before a full-rate release.
	for range 150 {
		s.At = s.At.Add(time.Second)
		if d := c.Step(s); d.Path != 0 || d.Deadline != trial.Deadline {
			t.Fatal(d)
		}
	}
	var d Decision
	for range 16 {
		tickControl(&s, 1_000_000)
		d = c.Step(s)
	}
	if d.Path != trial.Path || d.Deadline != trial.Deadline {
		t.Fatalf("retry: %+v", d)
	}
	for s.At.Before(trial.Deadline) {
		if d.Path == 0 || d.Deadline != trial.Deadline {
			t.Fatalf("early withdrawal or extension: %+v", d)
		}
		tickControl(&s, min(d.Path/8, 990_000))
		s.RTT, s.Unsent = 110*time.Millisecond, 100_000
		d = c.Step(s)
	}
	if d.Path != 0 || !d.Deadline.IsZero() || d.Reason != "expired" {
		t.Fatal(d)
	}
}

func TestDeliveryReferenceAndJitter(t *testing.T) {
	for _, tc := range []struct {
		from, to int
		want     string
	}{
		{0, 0, "verified"}, {6, 10, "verified"}, {21, 30, "unstable delivery"}, {26, 30, "delivery recheck"},
	} {
		c, s := new(Control), controlStart()
		s.Unsent = 1_500_000
		c.Step(s)
		var d Decision
		for range 15 {
			tickControl(&s, 1_040_000)
			s.Unsent += 44_000
			s.Sent -= 44_000
			s.Acked -= 44_000
			d = c.Step(s)
		}
		if d.Path != 7_904_000 {
			t.Fatal(d)
		}
		s.Unsent = 0
		for range 4 {
			tickControl(&s, 950_000)
			d = c.Step(s)
		}
		if d.Reason != "verify steady rate" {
			t.Fatal(d)
		}
		for i := 1; i <= 30; i++ {
			inner := uint64(910_000)
			if i >= tc.from && i <= tc.to {
				inner = 1_310_000
			}
			tickControl(&s, inner)
			d = c.Step(s)
		}
		if d.Reason != tc.want {
			t.Fatal(tc, d)
		}
		if tc.from == 26 {
			for range 5 {
				tickControl(&s, 910_000)
				d = c.Step(s)
			}
			if d.Reason != "verified" {
				t.Fatal(d)
			}
		}
	}
}

// A one-second ACK gap prevents the fast path without changing the
// aggregate reference. Exercise the full 10s learning path below.
func learnDeep(c *Control, s *Sample, ack uint64) Decision {
	var d Decision
	for i := 1; i <= 11; i++ {
		tickControl(s, 1_000_000)
		s.Acked -= 1_100_000 - ack
		if i == 7 {
			s.Acked -= ack
		}
		if i == 8 {
			s.Acked += ack
		}
		d = c.Step(*s)
	}
	return d
}

func enterDeepDrain(t *testing.T, c *Control, s *Sample) {
	t.Helper()
	d := learnDeep(c, s, 1_100_000)
	for i := 1; i <= 20; i++ {
		tickControl(s, d.Path/8)
		s.Unsent -= 10_000
		s.Acked += 10_000
		s.Sent += 10_000
		d = c.Step(*s)
		if d.Path != uint64(7_840_000-400_000*(i/10)) {
			t.Fatal(i, d)
		}
	}
}

func TestDeepExpiryWithSupplyGap(t *testing.T) {
	for _, congested := range []bool{false, true} {
		c, s := new(Control), controlStart()
		s.Unsent = 5_500_000
		c.Step(s)
		enterDeepDrain(t, c, &s)
		for i := 1; i <= 25; i++ {
			tickControl(&s, 900_000)
			s.Unsent -= min(s.Unsent, 310_000)
			s.AppLimited = i == 20
			if i == 20 && congested {
				s.Backlog = 200_000
			}
			d := c.Step(s)
			if i == 20 && congested {
				if d.Path != 0 || d.Reason != "deep drain unsafe" {
					t.Fatal(d)
				}
				break
			}
			if d.Path == 0 || i == 20 && d.Path != 7_200_000 || i == 25 && d.Path != 7_600_000 {
				t.Fatal(i, d)
			}
		}
	}
}

func TestIndependentSafetyWindows(t *testing.T) {
	c, s, trial := startTrial(t)
	for i := 1; i <= 15; i++ {
		tickControl(&s, 950_000)
		if i <= 5 {
			s.Backlog = 150_000
		} else {
			s.Backlog = 0
			s.Acked -= 200_000
		}
		d := c.Step(s)
		if i < 15 && d.Path != trial.Path || i == 15 && d.Reason != "ACK collapse" {
			t.Fatal(i, d)
		}
	}
}

func TestSettleAfterDrainFloor(t *testing.T) {
	c, s := new(Control), controlStart()
	s.Unsent = 5_500_000
	c.Step(s)
	enterDeepDrain(t, c, &s)
	for i := 1; i <= 25; i++ {
		tickControl(&s, 900_000)
		s.Unsent -= min(s.Unsent, 400_000)
		if i == 14 || i == 15 {
			s.Acked -= 300_000
		}
		if i == 21 {
			s.Unsent = 600_000
		} else if i > 21 {
			s.Unsent = 0
		}
		d := c.Step(s)
		if d.Path == 0 || i == 17 && d.Reason != "settling" || i == 20 && d.Reason != "restore drain floor" || i == 25 && d.Reason != "verify steady rate" {
			t.Fatal(i, d)
		}
	}
}

func TestSettleAndExtendedDrain(t *testing.T) {
	for _, tc := range []string{"settle", "extend", "stalled"} {
		c, s := new(Control), controlStart()
		s.Unsent = 5_500_000
		c.Step(s)
		d := learnDeep(c, &s, 1_100_000)
		deadline := d.Deadline
		for i := 1; i <= 40; i++ {
			tickControl(&s, 995_000)
			s.Unsent -= min(s.Unsent, 110_000)
			if tc == "settle" && i >= 37 {
				s.Unsent = 0
				s.Acked -= 500_000
			}
			d = c.Step(s)
		}
		if tc == "settle" && d.Reason != "settling" || tc != "settle" && d.Reason != "extend drain" {
			t.Fatal(tc, d)
		}
		for i := 1; i <= 10; i++ {
			tickControl(&s, 950_000)
			if tc == "extend" {
				s.Unsent -= min(s.Unsent, 120_000)
			}
			d = c.Step(s)
			if d.Deadline != deadline {
				t.Fatal(d)
			}
			if d.Path == 0 || d.Reason == "verify steady rate" {
				break
			}
		}
		if tc == "stalled" && d.Path != 0 || tc != "stalled" && d.Reason != "verify steady rate" {
			t.Fatal(tc, d)
		}
	}
}

func TestControlRejectsComparison(t *testing.T) {
	for name, change := range map[string]func(*Sample){
		"queue transfer":   func(s *Sample) { s.Backlog = 60000 },
		"growing queue":    func(s *Sample) { s.Backlog += 500 },
		"delay":            func(s *Sample) { s.Delay = time.Millisecond },
		"peak":             func(s *Sample) { s.Peak = time.Millisecond },
		"missing delay":    func(s *Sample) { s.DelayValid = false },
		"rtt":              func(s *Sample) { s.RTT = 140 * time.Millisecond },
		"ack loss":         func(s *Sample) { s.Acked-- },
		"no relief":        func(s *Sample) { s.Unsent = 225_000 },
		"no effective cut": func(s *Sample) { s.TX += 150_000; s.Dequeued += 150_000 },
	} {
		t.Run(name, func(t *testing.T) {
			c, s, _ := startTrial(t)
			var d Decision
			for range 5 {
				tickControl(&s, 950_000)
				d = c.Step(s)
			}
			if d.Reason != "verify steady rate" {
				t.Fatal(d)
			}
			for range 30 {
				tickControl(&s, 900_000)
				change(&s)
				d = c.Step(s)
				if d.Path == 0 {
					break
				}
			}
			if d.Path != 0 {
				t.Fatal(d)
			}
		})
	}
}

func TestDrainAndProbe(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		c, s := new(Control), controlStart()
		s.Queue, s.DelayValid, s.Unsent = "fq_codel/0:", false, 5_500_000
		c.Step(s)
		d := learnDeep(c, &s, 1_100_000)
		if d.Path != 7_840_000 {
			t.Fatal(d)
		}
		s.Queue, s.DelayValid, s.Packets = "cake/7f01:", true, 0
		s.Delay, s.Peak, s.Backlog = 16*time.Millisecond, 20*time.Millisecond, 6000
		for i := 1; i <= 40; i++ {
			tickControl(&s, 1_000_000)
			// Guangzhou: a late burst exceeded 1% while the socket drained.
			if i == 35 && !stuck {
				s.Drops += 50
			}
			if i > 35 && !stuck {
				s.Unsent = 450_000
			}
			d = c.Step(s)
			// A flat queue provides no positive drain forecast, even without loss.
			if i < 40 && d.Path != 7_840_000 {
				t.Fatalf("%d: %+v", i, d)
			}
		}
		if stuck {
			if d.Path != 0 || d.Reason != "drain incomplete" {
				t.Fatal(d)
			}
			continue
		}
		if d.Path != 7_840_000 || d.Reason != "verify steady rate" {
			t.Fatal(d)
		}
		for i := 1; i <= 60; i++ {
			s.AppLimited = i >= 20
			tickControl(&s, 950_000)
			d = c.Step(s)
			if i == 30 && d.Reason != "verified" {
				t.Fatal(d)
			}
		}
		if d.Path != 8_000_000 {
			t.Fatal(d)
		}
		for range 5 {
			s.Unsent += 100_000
			tickControl(&s, 920_000)
			d = c.Step(s)
		}
		if d.Path != 7_840_000 || d.Reason != "probe rollback" {
			t.Fatal(d)
		}
	}
}

func TestSteadyFeasibilityAndDrainForecast(t *testing.T) {
	for _, tc := range []struct{ ack, drained, drops, retrans, want uint64 }{
		{1_030_000, 0, 0, 0, 0},               // 95% of the reference cannot meet 90% of TX
		{1_100_000, 0, 0, 0, 7_840_000},       // flat with no congestion feedback
		{1_100_000, 0, 1, 0, 7_840_000},       // stalled with local drops: observe
		{1_100_000, 0, 0, 6, 7_840_000},       // stalled with retransmissions: observe
		{1_100_000, 80_000, 12, 7, 7_440_000}, // shrinking despite feedback, but too slowly
		{1_100_000, 120_000, 0, 0, 7_440_000}, // reaches the 1s abort boundary, not the 500ms verification target
		{1_100_000, 150_000, 0, 0, 7_840_000}, // on track; do not deepen
	} {
		c, s := new(Control), controlStart()
		s.Unsent = 5_500_000
		c.Step(s)
		d := learnDeep(c, &s, tc.ack)
		if tc.want == 0 {
			if d.Path != 0 || d.Reason != "no feasible steady rate" {
				t.Fatal(d)
			}
			continue
		}
		for range 10 {
			tickControl(&s, 900_000)
			s.Unsent -= tc.drained
			s.Acked += tc.drained
			s.Sent += tc.drained
			s.Drops += tc.drops
			*s.TinBytes += tc.drops * 1000
			s.Retrans += tc.retrans
			d = c.Step(s)
		}
		if d.Path != tc.want {
			t.Fatal(tc, d)
		}
	}
}

func TestLongReferenceWhenRecentBlocksDisagree(t *testing.T) {
	c, s := new(Control), controlStart()
	c.Step(s)
	for i := 1; i <= 30; i++ {
		// A delayed ACK gives 6s + 4s blocks. The last is 24% above
		// the 10s mean, but within 20% of the 30s mean.
		inner := uint64(1_120_000)
		if i > 26 {
			inner = 1_320_000
		} else if i > 20 {
			inner = 900_000
		}
		tickControl(&s, inner)
		if i == 25 {
			s.Acked -= 990_000
		} else if i == 26 {
			s.Acked += 990_000
		}
		if i == 2 {
			s.Unsent = 400_000
			s.Sent -= s.Unsent
		}
		if i >= 29 {
			s.RTT = 125 * time.Millisecond
		}
		d := c.Step(s)
		if i < 30 && d.Path != 0 || i == 30 && d.Path != 8_644_912 {
			t.Fatal(i, d)
		}
	}
}

func TestInitialDrainRate(t *testing.T) {
	for _, tc := range []struct{ unsent, want uint64 }{
		{164_999, 0}, {165_000, 7_840_000}, {1_100_000, 7_840_000}, {3_300_000, 7_840_000},
	} {
		c, s := new(Control), controlStart()
		c.Step(s)
		var d Decision
		for i := 1; i <= 30; i++ {
			tickControl(&s, 1_000_000)
			if i > 1 {
				s.Unsent = tc.unsent
			}
			if i >= 29 {
				s.RTT = 125 * time.Millisecond
			}
			d = c.Step(s)
			if d.Path != 0 {
				break
			}
		}
		if d.Path != tc.want {
			t.Fatal(tc, d)
		}
	}
}

func TestDrainConfirmation(t *testing.T) {
	for _, tc := range []struct {
		zeroFrom, pauseFrom, stop int
		reason                    string
	}{
		{7, 99, 10, "verify steady rate"},
		{38, 39, 40, "verify steady rate"},
		{40, 39, 40, "drain timeout"},
		{38, 35, 40, "application limited"},
	} {
		c, s, _ := startTrial(t)
		s.Unsent = 300_000
		for i := 1; i <= tc.stop; i++ {
			tickControl(&s, 950_000)
			if i >= tc.zeroFrom {
				s.Unsent = 0
			}
			s.AppLimited = i >= tc.pauseFrom
			d := c.Step(s)
			if i < tc.stop && (d.Path == 0 || d.Reason == "verify steady rate") || i == tc.stop && d.Reason != tc.reason {
				t.Fatal(tc, i, d)
			}
		}
		if tc.pauseFrom == 39 && tc.zeroFrom == 38 {
			for range 3 {
				tickControl(&s, 950000)
				if d := c.Step(s); d.Reason != "application pause" || d.Path == 0 {
					t.Fatal(d)
				}
			}
			tickControl(&s, 950_000)
			if d := c.Step(s); d.Reason != "application limited" || d.Path != 0 {
				t.Fatal(d)
			}
		}
	}
}

func TestCongestionFeedbackWithStableDelivery(t *testing.T) {
	c, s, trial := startTrial(t)
	var d Decision
	for range 35 {
		tickControl(&s, 950_000)
		s.Drops += 12
		s.Retrans += 7
		d = c.Step(s)
		if d.Path != trial.Path {
			t.Fatal(d)
		}
	}
	if d.Reason != "verified" {
		t.Fatal(d)
	}
}

func TestQueueJitterDuringHold(t *testing.T) {
	c, s, _ := startTrial(t)
	var d Decision
	for i := 1; i <= 45; i++ {
		// Four to five packets, with slightly slower service in each bucket.
		bucket := max(0, (i-31)/5)
		tickControl(&s, uint64(950_000-10_000*bucket))
		s.Backlog = 4000
		if (i-1)%5 < 2*bucket {
			s.Backlog += 1000
		}
		d = c.Step(s)
		if d.Path == 0 {
			t.Fatal(i, d)
		}
	}
	if d.Reason != "verified" {
		t.Fatal(d)
	}
}

func TestPausedBurstDoesNotShortenVerification(t *testing.T) {
	c, s, _ := startTrial(t)
	var d Decision
	for i := 1; i <= 36; i++ {
		tickControl(&s, 950_000)
		s.AppLimited = i == 14
		if s.AppLimited {
			s.Drops += 32
		}
		d = c.Step(s)
		if i < 36 && (d.Path == 0 || d.Reason == "verified") {
			t.Fatal(i, d)
		}
	}
	if d.Reason != "verified" || d.Path == 0 {
		t.Fatal(d)
	}
}

func TestTrialSafetyWindows(t *testing.T) {
	for _, tc := range []struct {
		reason  string
		seconds int
		adjust  func(*Sample)
	}{
		{"ACK collapse", 10, func(s *Sample) { s.Acked -= 150_000 }},
		{"TUN congestion", 10, func(s *Sample) { s.Drops++; s.Backlog = 60_000 }},
		{"TUN congestion", 10, func(s *Sample) { s.Backlog = 100_000 }},
		{"TUN device drop", 1, func(s *Sample) { s.DeviceDrops++ }},
		{"dequeue/TUN divergence", 10, func(s *Sample) { s.Dequeued += 100_000 }},
		{"application limited", 6, func(s *Sample) { s.AppLimited = true }},
		{"receive window limited", 1, func(s *Sample) { s.RwndLimited = true }},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			c, s, trial := startTrial(t)
			for i := 1; i <= tc.seconds; i++ {
				tickControl(&s, 950_000)
				tc.adjust(&s)
				d := c.Step(s)
				if i < tc.seconds && d.Path != trial.Path || i == tc.seconds && (d.Path != 0 || d.Reason != tc.reason) {
					t.Fatalf("second %d: %+v", i, d)
				}
			}
		})
	}
}

func TestTrialVerificationTimeout(t *testing.T) {
	c, s, _ := startTrial(t)
	for i := 1; i <= 51; i++ {
		s.AppLimited = i > 5 && i%2 == 0
		tickControl(&s, 950_000)
		d := c.Step(s)
		if i < 51 && d.Path == 0 || i == 51 && (d.Path != 0 || d.Reason != "verification timeout") {
			t.Fatalf("second %d: %+v", i, d)
		}
	}
}

func TestControlInterruptions(t *testing.T) {
	for name, change := range map[string]func(*Sample){
		"idle":          func(s *Sample) { s.TX -= 900_000; s.Unsent = 0 },
		"limited":       func(s *Sample) { s.Limited = true },
		"policy":        func(s *Sample) { s.Native = 15_000_000 },
		"missing queue": func(s *Sample) { s.QueueValid = false },
		"ineligible":    func(s *Sample) { s.Eligible = false },
		"reset":         func(s *Sample) { s.Sent = 0 },
		"packet reset":  func(s *Sample) { s.Packets = 0 },
		"stale":         func(s *Sample) { s.At = s.At.Add(5 * time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			c, s, _ := startTrial(t)
			tickControl(&s, 900_000)
			change(&s)
			d := c.Step(s)
			if d.Path != 0 || (d.Reason == "reset" && d.Baseline != 0) {
				t.Fatal(d)
			}
		})
	}
}

func TestControlPressure(t *testing.T) {
	c, s := new(Control), controlStart()
	c.Step(s)
	for range 31 {
		tickControl(&s, 1_000_000)
		c.Step(s)
	}
	s.RTT = 124 * time.Millisecond
	for i, n := range []uint64{500_000, 500_000, 500_000, 300_000, 220_000, 300_000} {
		if i == 2 {
			s.RTT = 125 * time.Millisecond
		}
		s.Unsent = n
		tickControl(&s, 1_000_000)
		if d := c.Step(s); d.Path != 0 {
			t.Fatal(d)
		}
	}
	s.Unsent = 0
	var d Decision
	for range 31 {
		tickControl(&s, 1_000_000)
		d = c.Step(s)
	}
	if d.Baseline != s.RTT || d.Path != 0 {
		t.Fatal(d)
	}
}

func TestModerateQueueAndShapingLoss(t *testing.T) {
	for _, pending := range []uint64{550_000, 660_000} {
		c, s := new(Control), controlStart()
		s.Queue, s.Unsent = "cake/7f01:", pending
		c.Step(s)
		var d Decision
		for i := 1; i <= 10; i++ {
			tickControl(&s, 1_000_000)
			d = c.Step(s)
			if (d.Path != 0) != (i == 10 && pending > 550_000) {
				t.Fatal(pending, i, d)
			}
		}
		if d.Path == 0 {
			continue
		}
		s.CakeBPS, s.Unsent = d.Path, 0
		s.Delay, s.Peak = 28*time.Millisecond, 65*time.Millisecond
		for range 75 {
			tickControl(&s, 980_000)
			s.Drops += 80
			*s.TinBytes += 80_000
			d = c.Step(s)
			if d.Path != s.CakeBPS {
				t.Fatal(d)
			}
		}
		if d.Reason != "verified" {
			t.Fatal(d)
		}
		s.DeviceDrops++
		tickControl(&s, 980_000)
		if d = c.Step(s); d.Path != 0 || d.Reason != "TUN device drop" {
			t.Fatal(d)
		}
	}
}

func TestShapingLossCooldown(t *testing.T) {
	c, s := new(Control), controlStart()
	s.Unsent, s.Queue, s.MTU = 2_000_000, "cake/7f01:", 1434
	c.Step(s)
	d := learnDeep(c, &s, 1_100_000)
	lease := d.Deadline
	for _, delay := range []int{30, 60, 120} {
		if d.Path != 7_840_000 || d.Deadline != lease {
			t.Fatal(delay, d)
		}
		s.CakeBPS = d.Path
		for i := 1; i <= 10; i++ {
			tickControl(&s, 980_000)
			s.Drops += 20 // 2.17% loss with roughly unchanged supply
			*s.TinBytes += 20_000
			s.Unsent -= 10_000
			d = c.Step(s)
			if i < 10 && d.Path != s.CakeBPS || i == 10 && (d.Path != 0 || d.Reason != "sustained shaping loss") {
				t.Fatal(i, d)
			}
		}
		s.CakeBPS = 0
		for i := 1; i <= delay; i++ {
			tickControl(&s, 1_000_000)
			d = c.Step(s)
			if i < delay && d.Path != 0 || i == delay && (d.Reason != "trial" || d.Deadline != lease) {
				t.Fatal(i, delay, d)
			}
		}
	}
}

func TestSparseDrainNeedsFreshPackets(t *testing.T) {
	for _, pps := range []uint64{5, 10} {
		c, s, trial := startTrial(t)
		s.CakeBPS, s.Unsent = trial.Path, 0
		for i := 1; i <= 24; i++ {
			tickControl(&s, trial.Path/8)
			s.Packets -= 900 - pps
			d := c.Step(s)
			if d.Deadline != trial.Deadline {
				t.Fatal(i, d)
			}
			// Drain completes at t=4. Only packets after that count.
			if pps == 10 && i == 14 {
				if d.Reason != "verify steady rate" {
					t.Fatal(i, d)
				}
				break
			}
			if i == 24 {
				if d.Path != 0 || d.Reason != "settle timeout" {
					t.Fatal(i, d)
				}
			} else if d.Path != trial.Path || i >= 4 && d.Reason != "settling" {
				t.Fatal(i, d)
			}
		}
	}
}

func TestDrainLossReview(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop int
		want string
	}{
		{"small dropped packets", 15, "verify steady rate"},
		{"large dropped packets", 10, "sustained shaping loss"},
		{"reset", 10, "sustained shaping loss"},
		{"missing", 10, "sustained shaping loss"},
		{"persistent", 15, "sustained shaping loss"},
		{"device loss", 11, "TUN device drop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, s, trial := startTrial(t)
			s.CakeBPS, s.Unsent = trial.Path, 300_000
			for i := 1; i <= tc.stop; i++ {
				tickControl(&s, 980_000)
				if i >= 6 {
					s.Unsent = 0
				}
				// Same drop counts, but only small dropped packets imply
				// reduced supply. Mean transmitted packet size is ~1089 B.
				if i <= 5 {
					s.Drops += 100
					*s.TinBytes += 100_000
				} else if i <= 10 || tc.name == "persistent" {
					s.Drops += 60
					if tc.name == "large dropped packets" {
						*s.TinBytes += 60_000
					} else {
						*s.TinBytes += 60 * 64
					}
				}
				frame := s
				if i == 7 && tc.name == "reset" {
					frame.TinBytes = new(uint64)
				}
				if i == 7 && tc.name == "missing" {
					frame.TinBytes = nil
				}
				if i == 11 && tc.name == "device loss" {
					frame.DeviceDrops++
				}
				d := c.Step(frame)
				if d.Deadline != trial.Deadline || i < tc.stop && d.Path != trial.Path || i == tc.stop && d.Reason != tc.want {
					t.Fatal(i, d)
				}
			}
		})
	}
}

func TestBoundedDelayRequiresDrainProgress(t *testing.T) {
	for _, draining := range []bool{true, false} {
		c, s := new(Control), controlStart()
		s.MTU, s.Queue, s.Unsent = 1434, "cake/7f01:", 900_000
		c.Step(s)
		var d Decision
		for range 8 {
			tickControl(&s, 205_000)
			d = c.Step(s)
		}
		if d.Path != 1_607_200 {
			t.Fatal(d)
		}
		s.CakeBPS, s.Delay, s.Peak = d.Path, 27*time.Millisecond, 31*time.Millisecond
		for range 10 {
			tickControl(&s, 200_900)
			s.Drops++
			if draining {
				s.Unsent -= 20_000
				s.Sent += 20_000
				s.Acked += 20_000
			}
			d = c.Step(s)
		}
		if draining && d.Path != s.CakeBPS || !draining && (d.Path != 0 || d.Reason != "TUN congestion") {
			t.Fatal(draining, d)
		}
	}
}

func TestBurstBeforeConstantSupply(t *testing.T) {
	c, s := new(Control), controlStart()
	s.Unsent = 2_000_000
	c.Step(s)
	var d Decision
	for i := range 8 {
		inner := uint64(1_000_000)
		if i == 0 {
			inner += 150_000
		}
		tickControl(&s, inner)
		s.Acked -= (inner - 1_000_000) * 11 / 10
		d = c.Step(s)
	}
	if d.Path != 7_840_000 {
		t.Fatal(d)
	}
	for range 10 {
		tickControl(&s, 980_000)
		s.Drops += 20
		*s.TinBytes += 20_000
		d = c.Step(s)
	}
	if d.Path != 0 || d.Reason != "sustained shaping loss" {
		t.Fatal(d)
	}
}

func TestUnlimitedToShapedDelay(t *testing.T) {
	c, s, d := startTrial(t)
	s.CakeBPS = d.Path
	s.Delay, s.Peak = 12*time.Millisecond, 22*time.Millisecond
	for range 35 {
		tickControl(&s, 980_000)
		d = c.Step(s)
	}
	if d.Reason != "verified" || d.Path != s.CakeBPS {
		t.Fatal(d)
	}
}

func TestControlNoReference(t *testing.T) {
	for _, limit := range []uint64{0, 8_000_000} {
		c, s := new(Control), controlStart()
		s.Native = limit
		c.Step(s)
		for i := range 60 {
			tickControl(&s, 1_000_000)
			if i > 0 {
				s.RTT, s.Unsent = 125*time.Millisecond, 300_000
			}
			if limit == 0 && i%5 == 0 {
				s.Sent += 1_000_000
			}
			if d := c.Step(s); d.Path != 0 {
				t.Fatal(d)
			}
		}
	}
}
