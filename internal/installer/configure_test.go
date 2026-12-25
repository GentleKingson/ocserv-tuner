package installer

import (
	"context"
	"strings"
	"testing"
)

func TestFirstStart(t *testing.T) {
	d := Draft{Domain: "vpn.example", Cert: "/etc/ocserv/test.crt", Key: "/etc/ocserv/test.key", Port: 443, Start: true}
	if _, e := Configure(t.Context(), d); e == nil {
		t.Fatal("test certificate")
	}
	if readiness(true, false).State != "NETWORK_PENDING" || readiness(true, true).State != "READY" {
		t.Fatal("network verification")
	}
	if _, e := render([]byte("auth = pam\n"), Draft{Pool: "10.0.0.0/24", DNS: "1.1.1.1\nauth=pam"}); e == nil {
		t.Fatal("injection")
	}
}

func TestRenderVPN(t *testing.T) {
	d := Draft{Domain: "vpn.example", Auth: "plain", Cert: "/etc/ocserv/vpn.crt", Key: "/etc/ocserv/vpn.key", Port: 443, Pool: "10.77.0.0/24", MTU: 1400, DNS: "198.51.100.2", Routes: "198.51.100.0/24"}
	b, e := render([]byte("auth = pam\nroute = default\n# comment\n"), d)
	if e != nil || !strings.Contains(string(b), "route = 198.51.100.0/255.255.255.0\n") || strings.Contains(string(b), "route = default") || !strings.Contains(string(b), "# comment") {
		t.Fatal(string(b), e)
	}
	d.DNS += "\nauth = pam"
	if _, e = render(nil, d); e == nil {
		t.Fatal("invalid DNS")
	}
}

func TestDelayedSockets(t *testing.T) {
	calls := 0
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		calls++
		if calls == 1 {
			return nil, nil
		}
		return []byte("users:((\"ocserv-main\",pid=87))"), nil
	}
	if e := waitListeners(t.Context(), 443, run); e != nil || calls != 3 {
		t.Fatal(e, calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if e := waitListeners(ctx, 443, run); e == nil {
		t.Fatal("ignored cancellation")
	}
}
