package benchmark

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func TestLossAndGoodput(t *testing.T) {
	l := Loss([]uint64{1, 3, 3, 2, 6}, 6)
	if l.Lost != 2 || l.Duplicates != 1 || l.Reordered != 1 || Goodput(1e6, 2*time.Second) != 4e6 || Goodput(1, 0) != 0 {
		t.Fatal(l)
	}
	p, _ := Preset("quick")
	p.Flows = 4
	p.Rate = 10000000
	server, e := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	c, e := Pair(t.Context(), server.Addr(), server.Credential())
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	for _, d := range []string{"upload", "download", "both", "udp"} {
		sample, e := c.Measure(t.Context(), Round{Direction: d, Bytes: 65536, Flows: 4, Number: 1, Rate: 10000000})
		if e != nil || sample.Bytes == 0 || sample.Bytes > 65536 || sample.BPS <= 0 {
			t.Fatal(d, sample, e)
		}
	}
}
func TestFreshSessionComparison(t *testing.T) {
	var runs []Summary
	for range 2 {
		p, _ := Preset("quick")
		p.Bytes = 65536
		p.Rate = 1 << 20
		s, e := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
		if e != nil {
			t.Fatal(e)
		}
		defer s.Close()
		c, e := Pair(t.Context(), s.Addr(), s.Credential())
		if e != nil {
			t.Fatal(e)
		}
		summary, e := c.Run(t.Context(), "lo", "TLS", 2)
		if e != nil {
			t.Fatal(e)
		}
		if summary.Samples[0].Loaded.Count == 0 {
			t.Error("missing loaded RTT")
		}
		if e = c.Finish(summary); e != nil {
			t.Fatal(e)
		}
		c.Close()
		runs = append(runs, summary)
	}
	if Compare(runs[0], runs[1], "throughput").Verdict == "Inconclusive" {
		t.Fatal("new ephemeral port is not a route change")
	}
}

func TestStandardAndFullReceipts(t *testing.T) {
	for _, name := range []string{"standard", "full"} {
		p, _ := Preset(name)
		p.Bytes = 2 << 20
		p.Rate = 100000000
		s, e := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
		if e != nil {
			t.Fatal(e)
		}
		defer s.Close()
		c, e := Pair(t.Context(), s.Addr(), s.Credential())
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		summary, e := c.Run(t.Context(), "lo", "TLS", 1)
		if e != nil {
			t.Fatal(name, e)
		}
		if e = c.Finish(summary); e != nil {
			t.Fatal(name, e)
		}
		if got, e := s.Result(); e != nil || !got.Complete || got.Budget > p.Bytes {
			t.Fatal(name, e)
		}
	}
}

func TestSlowControlEcho(t *testing.T) {
	t.Parallel()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	s := Session{control: client, budget: NewBudget(1024)}
	s.budget.until = time.Now().Add(6 * time.Second)
	go func() {
		if ping, err := readFrame(server); err == nil {
			time.Sleep(3100 * time.Millisecond)
			writeFrame(server, ping)
		}
	}()
	if got, err := s.Echo(t.Context(), 1, 0); err != nil || got.Count != 1 {
		t.Fatal(got, err)
	}
	s.budget.until = time.Now().Add(50 * time.Millisecond)
	if _, err := s.Echo(t.Context(), 1, 0); err == nil || time.Since(s.budget.until) > time.Second {
		t.Fatal("control echo ignored session deadline", err)
	}
}

func TestSustainedWindow(t *testing.T) {
	for _, direction := range []string{"download", "upload", "both"} {
		t.Run(direction, func(t *testing.T) {
			t.Parallel()
			p, _ := Preset("quick")
			p.Sustained, p.Direction, p.Flows, p.Rate = true, direction, 4, 4000000
			server, err := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			client, err := Pair(t.Context(), server.Addr(), server.Credential())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			summary, err := client.Run(t.Context(), "lo", "TLS", 1)
			if err != nil || len(summary.Samples) != 1 {
				t.Fatal(summary, err)
			}
			v := summary.Samples[0]
			if (v.StartupBytes != nil) != (direction == "download") || v.StartupBytes != nil && (*v.StartupBytes < 350000 || *v.StartupBytes > 500000) {
				t.Fatal("unexpected first second", v)
			}
			if !v.Sustained || v.Round.Flows != 4 || v.Duration != 4*time.Second || v.Warmup != time.Second || v.Bytes > 2500000 || v.Bytes <= v.WindowBytes || v.WindowBytes < 1700000 || v.BPS != float64(v.WindowBytes)*2 {
				t.Fatal(v)
			}
			if err = client.Finish(summary); err != nil {
				t.Fatal(err)
			}
			if result, err := server.Result(); err != nil || result.BPS != v.BPS || v.Fairness <= 0 || v.Fairness > 1 || result.Samples[0].Fairness != v.Fairness {
				t.Fatal(result, err)
			}
		})
	}
}

func TestSustainedBudget(t *testing.T) {
	p, _ := Preset("quick")
	p.Sustained, p.Direction, p.Bytes = true, "download", 65536
	server, err := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := Pair(t.Context(), server.Addr(), server.Credential())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err = client.Run(t.Context(), "lo", "TLS", 1); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal(err)
	}
	client.Close()
	if _, err = server.Result(); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal(err)
	}
}

func TestSustainedReceiverBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		raw     []byte
		valid   bool
	}{
		{"early-end", 2 * time.Second, []byte{0, 0, 0, 1, 1, 0, 0, 0, 0}, false},
		{"truncated", 6 * time.Second, []byte{0, 0, 0, 1, 1}, false},
		{"overflow", 6 * time.Second, []byte{0, 0, 0, 4}, false},
		{"late-tail", 6 * time.Second, []byte{0, 0, 0, 1, 1, 0, 0, 0, 0}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := new(tailConn)
			c.input.Write(tc.raw)
			var startup uint64
			got, err := receiveWindow(c, frame{Bytes: 3}, time.Now().Add(-tc.elapsed), &startup)
			if (err == nil) != tc.valid || tc.valid && (got.Bytes != 1 || got.WindowBytes != 0 || startup != 0) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestSustainedRejectsOldPeer(t *testing.T) {
	p, _ := Preset("quick")
	p.Sustained = true
	server := Session{Profile: p, budget: NewBudget(p.Bytes)}
	c := new(tailConn)
	server.handle(c, frame{Kind: "data", Direction: "upload", Round: 1, Flows: 1, Bytes: 2048})
	if c.output.Len() != 0 || server.budget.remaining.Load() != p.Bytes {
		t.Fatal("legacy sender accepted")
	}
}

func TestSustainedCancellation(t *testing.T) {
	p, _ := Preset("quick")
	p.Sustained, p.Direction, p.Rate = true, "upload", 4000000
	server, err := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := Pair(t.Context(), server.Addr(), server.Credential())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
	defer cancel()
	start := time.Now()
	if result, err := client.Run(ctx, "lo", "TLS", 1); err == nil || result.Complete || time.Since(start) > 3*time.Second {
		t.Fatal(result, err)
	}
}

func TestSustainedRateBudget(t *testing.T) {
	p, _ := Preset("quick")
	p.Sustained, p.Flows, p.Rate = true, 4, 8
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal(err)
	}
}

func TestLegacyFinishWire(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { testLegacyFinishWire(t, true) })
	t.Run("receipts-only", func(t *testing.T) { testLegacyFinishWire(t, false) })
}

func testLegacyFinishWire(t *testing.T, legacy bool) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	s := Session{control: client, budget: NewBudget(1024)}
	s.legacy.Store(legacy)
	s.budget.until = time.Now().Add(3 * time.Second)
	server.SetDeadline(s.budget.until)
	summary := Summary{Samples: []Sample{{Short: true, StartupBytes: new(uint64(50)), Fairness: .9, Client: Resources{Timeouts: new(uint64(1)), UDPOverflows: new(uint64(2)), TCPOut: new(uint64(30)), UDPIn: new(uint64(20))}}}}
	done := make(chan error, 1)
	go func() { done <- s.Finish(summary) }()
	msg, err := readFrame(server)
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, msg.Bytes)
	if _, err := io.ReadFull(server, raw); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"Fairness", "TCPOut", "UDPIn", "StartupBytes", "WindowBytes", "Sustained"} {
		if strings.Contains(string(raw), field) {
			t.Fatal(string(raw))
		}
	}
	for _, field := range []string{"Short", "UDPOverflows", "Timeouts"} {
		if strings.Contains(string(raw), field) == legacy {
			t.Fatal(string(raw))
		}
	}
	if err := writeFrame(server, frame{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || !summary.Samples[0].Short || summary.Samples[0].Client.Timeouts == nil {
		t.Fatal(summary, err)
	}
}

func TestSustainedDurationBudget(t *testing.T) {
	p, _ := Preset("quick")
	p.Sustained, p.Duration = true, 5100*time.Millisecond
	server, err := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := Pair(t.Context(), server.Addr(), server.Credential())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err = client.Run(t.Context(), "lo", "TLS", 100); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal(err)
	}
	client.Close()
	if _, err = server.Result(); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal(err)
	}
}

func TestSustainedRejectsUDP(t *testing.T) {
	p, _ := Preset("quick")
	p.Sustained, p.Rate = true, 1e6
	server, err := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := Pair(t.Context(), server.Addr(), server.Credential())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	u, err := net.Dial("udp", server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	packet := make([]byte, 72)
	packet[39], packet[40] = 1, 1
	sign(client.key, packet)
	u.SetDeadline(time.Now().Add(250 * time.Millisecond))
	if _, err = u.Write(packet); err != nil {
		t.Fatal(err)
	}
	if _, err = u.Read(packet); err == nil {
		t.Error("UDP challenge accepted")
	}

	s := Session{Profile: p, address: server.Addr(), receipts: map[receipt]*traffic{{1, 1, "both"}: {uploads: 1, downloads: 1, complete: true, bytes: 500, window: 400, reserved: 1024}}}
	s.udpSent.Store(100)
	tcp := Sample{Round: Round{Number: 1, Direction: "both", Flows: 1, Target: "127.0.0.1", Path: "B", Duration: p.Duration, Rate: p.Rate, Bytes: 1024}, Status: "complete", Sustained: true, Bytes: 500, WindowBytes: 400, Warmup: time.Second, Duration: 4 * time.Second, BPS: 800}
	udp := tcp
	udp.Round.Direction, udp.Bytes = "udp", 100
	summary := Summarize([]Sample{udp, tcp})
	if summary.Complete {
		t.Error("UDP accepted by Summarize")
	}
	if s.validateSummary(Summary{Samples: []Sample{udp, tcp}, Complete: true}) {
		t.Fatal("UDP accepted in sustained TCP report")
	}
}

func TestSustainedSetupBudget(t *testing.T) {
	p, _ := Preset("quick")
	p.Sustained, p.Duration, p.Direction, p.Rate = true, 5400*time.Millisecond, "download", 1e6
	server, err := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	server.mu.Lock()
	server.transfer = func(c net.Conn, f frame) {
		time.Sleep(500 * time.Millisecond)
		server.handle(c, f)
	}
	server.mu.Unlock()
	client, err := Pair(t.Context(), server.Addr(), server.Credential())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err = client.Run(ctx, "lo", "TLS", 1); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal(err)
	}
	client.Close()
	if _, err = server.Result(); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal(err)
	}
}

func (*tailConn) SetDeadline(time.Time) error { return nil }

func TestSustainedRejectsEmptyStream(t *testing.T) {
	p, _ := Preset("quick")
	p.Sustained, p.Direction, p.Flows = true, "upload", 4
	s := Session{Profile: p, budget: NewBudget(p.Bytes), snapshot: func() system.Path { return system.Path{} }}
	f := frame{Direction: "upload", Seq: 4, Round: 1, Flows: 4, Bytes: 3, Sustained: true, WindowBytes: 1}
	group := s.beginGroup(f)
	for range 3 {
		s.record(group, f, 1, true)
	}
	group.clock = func() time.Time { return time.Now().Add(-6 * time.Second) }
	payload := []byte{0, 0, 0, 1, 1, 0, 0, 0, 0}
	c := new(tailConn)
	c.input.WriteByte(downloadConfirm)
	c.input.Write(payload)
	f.WindowBytes = 0
	s.handleWindow(c, f, group)
	if group.complete || !s.exhausted.Load() {
		t.Error("server counted tail-only upload toward four streams")
	}

	f.Direction = "download"
	c = new(tailConn)
	c.input.Write(payload)
	if err := writeFrame(&c.input, frame{Kind: "sent", Seq: 4, Bytes: 1, Sustained: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.streamWindow(t.Context(), c, f, group.clock(), new(uint64)); err != errSustainedBudget {
		t.Error("client accepted tail-only download", err)
	}
}
