package benchmark

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/netip"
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
