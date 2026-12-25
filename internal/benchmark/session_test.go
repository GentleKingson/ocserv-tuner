package benchmark

import (
	"bytes"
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
