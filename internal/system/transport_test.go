package system

import (
	"net/netip"
	"testing"
)

func TestPortPolicy(t *testing.T) {
	ap := netip.MustParseAddrPort("127.0.0.1:443")
	p, e := TransportRoute(t.Context(), "tcp", ap)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Dialer("tcp", "wrong"); e == nil {
		t.Fatal("wrong interface allowed")
	}
}
