package system

import (
	"net/netip"
	"testing"
)

func TestSplitRoute(t *testing.T) {
	p := Path{Device: "eth0", Source: "2001:db8::2", Destination: "2001:db8::1", Outer: "TLS"}
	if VerifyPath(p, "tun0") == nil {
		t.Fatal("split")
	}
	p.Device = "tun0"
	if VerifyPath(p, "tun0") != nil || p.Outer != "TLS" {
		t.Fatal(p)
	}
	q := p
	q.Source = "2001:db8::3"
	if p.SameRoute(q) {
		t.Fatal("reconnect")
	}
	local, e := Route(t.Context(), netip.MustParseAddr("127.0.0.1"))
	if e != nil || local.Device == "" {
		t.Fatal(local, e)
	}
}
