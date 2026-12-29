package ocserv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOuterBBR(t *testing.T) {
	const socket = `0 42 local:443 remote:123 users:(("ocserv-worker",pid=17,fd=12)) cgroup:/system.slice/ocserv.service `
	other := strings.Replace(socket, "ocserv.service", "ocserv-other.service", 1) + "cubic"
	if m := outerBBR(other, "ocserv.service", nil); m.Status == "valid" {
		t.Fatal(m)
	}
	if m := outerBBR(socket+"bbr rtt:12\n"+other, "ocserv.service", nil); m.Status != "valid" || !m.Value {
		t.Fatal(m)
	}
	if m := outerBBR(socket+"bbr\n"+socket+"cubic", "ocserv.service", nil); m.Status != "valid" || m.Value {
		t.Fatal(m)
	}
}

func TestReconnectedWorker(t *testing.T) {
	for _, r := range []struct {
		raw, protocol string
		pid           int
	}{
		{`[{"ID":"8","Username":"secret","DTLS cipher":"AES"}]`, "dtls", 8},
		{`[{"ID":9,"Username":"secret"}]`, "unknown", 9},
		{`{"ID":10,"DTLS cipher":"(none)","TLS ciphersuite":"x"}`, "tls", 10},
	} {
		users, e := ParseUsers([]byte(r.raw))
		if e != nil || len(users) != 1 || users[0].PID != r.pid || users[0].Protocol != r.protocol {
			t.Fatal(users, e)
		}
	}
	if _, e := ParseUsers([]byte(`[{"ID":-1}]`)); e == nil {
		t.Fatal("negative id")
	}
}

func TestDiscoverUnits(t *testing.T) {
	root := t.TempDir()
	got, e := Discover(t.Context(), Options{Root: root})
	if e != nil || len(got) != 0 {
		t.Fatal(got, e)
	}
	if err := os.MkdirAll(filepath.Join(root, "opt"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "opt/my vpn.conf"), []byte("udp-port = 443\nauth = secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, e = Discover(t.Context(), Options{Root: root, Units: []Unit{{Service: "ocserv.service", Args: []string{"/opt/ocserv", "--config=/opt/my vpn.conf"}}, {Service: "ocserv-b.service", Args: []string{"ocserv", "-c", "/etc/b.conf"}}}})
	data, err := json.Marshal(got)
	if err != nil || e != nil || len(got) != 2 || got[0].Settings["udp-port"] != "443" || strings.Contains(string(data), "secret") {
		t.Fatal(got, e)
	}
	got, e = Discover(t.Context(), Options{Root: root, Config: "/custom", Units: []Unit{
		{Service: "ocserv.service", Args: []string{"ocserv", "-c", "/other"}},
		{Service: "ocserv-tuner-autotune.service", Args: []string{"/usr/local/sbin/ocserv-tuner", "autotune", "run"}},
	}})
	if e != nil || len(got) != 1 || len(got[0].Candidates) < 2 || !TunerUnit("ocserv-tuner-autotune.service") {
		t.Fatal(got, e)
	}
}

func TestListenerOwnership(t *testing.T) {
	raw := `tcp LISTEN 0 128 [::]:443 [::]:* users:(("ocserv",pid=20,fd=7))
udp UNCONN 0 0 0.0.0.0:443 0.0.0.0:* users:(("ocserv",pid=201,fd=8))
udp UNCONN 0 0 *:444 *:*`
	if listening(raw, "tcp", "443", 20).Value != true || listening(raw, "udp", "443", 20).Value || listening(raw, "udp", "444", 20).Status == "valid" {
		t.Fatal("wrong process or no permission")
	}
}
