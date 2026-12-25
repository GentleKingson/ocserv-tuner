package installer

import (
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
