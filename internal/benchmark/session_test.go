package benchmark

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestReplayAndRebind(t *testing.T) {
	p, _ := Preset("quick")
	s, e := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	addr := s.Addr()
	raw := s.Credential()
	var c credential
	if e = json.Unmarshal(raw, &c); e != nil {
		t.Fatal(e)
	}
	bad := c
	bad.Pin = "wrong"
	b, _ := json.Marshal(bad)
	if _, e = Pair(t.Context(), addr, b); e == nil {
		t.Fatal("bad pin")
	}
	bad = c
	bad.Expires = time.Now().Add(-time.Minute)
	b, _ = json.Marshal(bad)
	if _, e = Pair(t.Context(), addr, b); e == nil {
		t.Fatal("expired")
	}
	client, e := Pair(t.Context(), addr, raw)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = Pair(t.Context(), addr, raw); e == nil {
		t.Fatal("replay")
	}
	if s.acceptUDP(netip.MustParseAddrPort("127.0.0.2:1"), "bad") {
		t.Fatal("unverified source")
	}
	if _, e = readFrame(bytes.NewReader([]byte{255, 255, 255, 255})); e == nil {
		t.Fatal("oversized")
	}
	client.Close()
	s.Close()
	l, e := net.Listen("tcp", addr)
	if e != nil {
		t.Fatal(e)
	}
	l.Close()
}

func TestForgedCompletion(t *testing.T) {
	p, _ := Preset("quick")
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
	fake := Sample{Round: Round{Path: "B", Bytes: p.Bytes, Number: 1, Flows: 1, Direction: "both"}, Duration: 1, Warmup: 1, Bytes: p.Bytes, Status: "complete"}
	if c.Finish(Summarize([]Sample{fake})) == nil {
		t.Fatal("accepted invented transfer")
	}
}
func TestControlDeadlineAndRate(t *testing.T) {
	p, _ := Preset("quick")
	p.Rate = 1 << 20
	p.Bytes = 65536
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
		t.Fatal(e)
	}
	if summary.Samples[0].Duration < 480*time.Millisecond {
		t.Error("exceeded bidirectional rate")
	}
	c.control.SetDeadline(time.Now().Add(-time.Second))
	if e = c.Finish(summary); e != nil {
		t.Fatal(e)
	}
}
func TestUDPChallengeConsumed(t *testing.T) {
	p, _ := Preset("quick")
	p.Rate = 1e6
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
	u, e := net.Dial("udp", s.Addr())
	if e != nil {
		t.Fatal(e)
	}
	defer u.Close()
	data := make([]byte, 72)
	for seq, kind := range []byte{1, 3, 3} {
		binary.BigEndian.PutUint64(data[32:], uint64(seq+1))
		data[40] = kind
		sign(c.key, data)
		u.SetDeadline(time.Now().Add(300 * time.Millisecond))
		if _, e = u.Write(data); e != nil {
			t.Fatal(e)
		}
		_, e = u.Read(data)
		if seq < 2 && e != nil {
			t.Fatal(e)
		}
		if seq == 2 && e == nil {
			t.Fatal("reused challenge")
		}
	}
}

func TestUDPNeedsExplicitRate(t *testing.T) {
	p, _ := Preset("quick")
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
	_, err = client.Measure(t.Context(), Round{Direction: "udp", Bytes: 65536, Flows: 1, Number: 1, Rate: 10000000})
	if err != errFrame {
		t.Fatalf("expected refusal before sending UDP, got %v", err)
	}
}

func TestPairedDownloadEvidence(t *testing.T) {
	p, _ := Preset("quick")
	p.Direction, p.Rounds, p.Flows, p.Bytes = "download", 2, 4, 65536
	s, err := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var calls atomic.Int32
	s.mu.Lock()
	s.snapshot = func() system.Path {
		index := calls.Add(1)
		// Only the last transfer (round 2, four streams) has a timeout.
		return system.Path{Metrics: map[string]system.Measurement[uint64]{
			"timeouts": system.Valid("TCP", uint64(index/8)),
		}}
	}
	s.mu.Unlock()
	c, err := Pair(t.Context(), s.Addr(), s.Credential())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	summary, err := c.Run(t.Context(), "lo", "DTLS", 1)
	if err != nil {
		t.Fatal(err)
	}
	summary.Server.Timeouts = new(uint64(999))
	for i := range summary.Samples {
		v := &summary.Samples[i]
		v.Server.Timeouts = new(uint64(999))
		v.Client.UDPOverflows = new(uint64(0))
		if v.Round.Number == 1 {
			v.Client.UDPOverflows = new(uint64(3))
		}
	}
	slices.Reverse(summary.Samples)
	if err := c.Finish(summary); err != nil {
		t.Fatal(err)
	}
	result, err := s.Result()
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Samples) != 4 || calls.Load() != 8 {
		t.Fatal(result, calls.Load())
	}
	for i, v := range result.Samples {
		var want uint64
		if i == 0 {
			want = 1
		}
		if v.Server.Timeouts == nil || *v.Server.Timeouts != want || v.DownloadPressure() {
			t.Fatalf("misattributed server evidence: %+v", v)
		}
	}
}

func TestLegacyDownloadEvidence(t *testing.T) {
	var summary Summary
	if err := strict([]byte(`{"Samples":[{"Round":{"Direction":"download"},"Client":{"Retrans":1},"Status":"complete"}],"Server":{"Retrans":3}}`), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Samples[0].DownloadPressure() {
		t.Fatal("session counter used as per-round evidence")
	}
}

// tailConn exposes an increment only once the server reads the receiver's
// confirmation. A write into the sender's local buffer cannot observe it.
type tailConn struct {
	net.Conn
	input     bytes.Buffer
	output    bytes.Buffer
	onConfirm func()
	started   bool
}

func (c *tailConn) Read(p []byte) (int, error) {
	if c.started && c.onConfirm != nil {
		c.onConfirm()
		c.onConfirm = nil
	}
	c.started = true
	return c.input.Read(p)
}

func (c *tailConn) Write(p []byte) (int, error) { return c.output.Write(p) }

func TestDownloadTailEvidence(t *testing.T) {
	p, _ := Preset("quick")
	p.Rounds = 3
	var timeouts uint64
	s := Session{Profile: p, ctx: t.Context(), budget: NewBudget(p.Bytes), snapshot: func() system.Path {
		return system.Path{Metrics: map[string]system.Measurement[uint64]{"timeouts": system.Valid("TCP", timeouts)}}
	}}
	for round := 1; round <= 3; round++ {
		f := frame{Kind: "data", Direction: "download", Seq: uint64(round), Round: round, Flows: 1, Bytes: 1024}
		c := new(tailConn)
		if round == 3 {
			c.input.WriteByte(1) // legacy client
		} else {
			c.input.WriteByte(2)
			if err := writeFrame(&c.input, frame{Kind: "received", Seq: f.Seq, Bytes: f.Bytes}); err != nil {
				t.Fatal(err)
			}
		}
		if round == 1 {
			c.onConfirm = func() { timeouts++ }
		}
		s.handle(c, f)
		group := s.receipts[receipt{round, 1, "download"}]
		if group == nil || !group.complete {
			t.Fatal("transfer rejected", round)
		}
		got := group.server.Timeouts
		if round == 3 {
			if got != nil {
				t.Fatal("legacy transfer lacks receiver confirmation")
			}
			continue
		}
		if got == nil || *got != uint64(2-round) {
			t.Fatalf("round %d missed or misattributed the tail timeout", round)
		}
		timeouts += 5 // unrelated traffic between groups
	}
}

func TestFQAutoServerPath(t *testing.T) {
	for _, replace := range []bool{false, true} {
		p, _ := Preset("quick")
		p.Bytes, p.Direction = 64<<10, "download"
		probes := 0
		server, err := ListenWithTunnel(t.Context(), netip.MustParseAddr("127.0.0.1"), p, func(_ context.Context, peer netip.Addr) (TunnelPath, error) {
			probes++
			identity := "server"
			if replace && probes == 2 {
				identity = "new"
			}
			return TunnelPath{Identity: identity, Peer: peer.String()}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		client, err := Pair(t.Context(), server.Addr(), server.Credential())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		summary, err := client.Run(t.Context(), "lo", "DTLS", 1)
		if err != nil {
			t.Fatal(err)
		}
		summary.Tunnel = &TunnelPath{Identity: "client"}
		finishErr := client.Finish(summary)
		got, err := server.Result()
		if probes != 2 {
			t.Fatal(probes)
		}
		if replace {
			if err == nil || finishErr == nil {
				t.Fatal("changed interface accepted")
			}
		} else if err != nil || finishErr != nil || got.Tunnel == nil || got.Tunnel.Identity != "server" || got.Tunnel.Collected.IsZero() {
			t.Fatal(got.Tunnel, err, finishErr)
		}
	}
}
