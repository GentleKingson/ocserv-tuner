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
		{Service: "ocserv-tuner-qdisc.service", Args: []string{"/usr/local/sbin/ocserv-tuner", "recover", "--queue"}},
	}})
	if e != nil || len(got) != 1 || len(got[0].Candidates) < 2 || !TunerUnit("ocserv-tuner-qdisc.service") {
		t.Fatal(got, e)
	}
}

func TestDiscoverSkipsNonOcservCompanionUnits(t *testing.T) {
	root := t.TempDir()
	units := []Unit{
		{
			Service:   "ocserv.service",
			Active:    true,
			Args:      []string{"ocserv-main     ", ""},
			ExecStart: "{ path=/usr/sbin/ocserv ; argv[]=/usr/sbin/ocserv --foreground --config /etc/ocserv/ocserv.conf ; ignore_errors=no }",
		},
		{
			Service:   "ocservpilot-agent.service",
			Active:    true,
			Args:      []string{"/usr/bin/ocpilot-agent", "agent", ""},
			ExecStart: "{ path=/usr/bin/ocpilot-agent ; argv[]=/usr/bin/ocpilot-agent agent ; ignore_errors=no }",
		},
		{
			Service:   "ocserv-exporter.service",
			Active:    true,
			ExecStart: "{ path=/usr/local/bin/ocserv-exporter ; argv[]=/usr/local/bin/ocserv-exporter --config /etc/ocserv/ocserv.conf ; ignore_errors=no }",
		},
	}
	got, err := Discover(t.Context(), Options{Root: root, Units: units})
	if err != nil || len(got) != 1 || got[0].Service != "ocserv.service" || got[0].Config != "/etc/ocserv/ocserv.conf" {
		t.Fatalf("expected only ocserv.service, got %+v err=%v", got, err)
	}

	// Stopped ocserv unit (empty Args, ExecStart only) and env-wrapped ocserv stay included.
	wrapped := []Unit{
		{
			Service:   "ocserv.service",
			Active:    false,
			ExecStart: "{ path=/usr/sbin/ocserv ; argv[]=/usr/sbin/ocserv -c /etc/ocserv/ocserv.conf ; ignore_errors=no }",
		},
		{
			Service:   "ocserv-env.service",
			Active:    false,
			ExecStart: "{ path=/usr/bin/env ; argv[]=/usr/bin/env OCSERV_MODE=1 /usr/sbin/ocserv -f -c /etc/ocserv/env.conf ; ignore_errors=no }",
		},
		{
			Service:   "ocservpilot-agent.service",
			Active:    true,
			ExecStart: "{ path=/usr/bin/ocpilot-agent ; argv[]=/usr/bin/ocpilot-agent agent ; ignore_errors=no }",
		},
	}
	got, err = Discover(t.Context(), Options{Root: root, Units: wrapped})
	if err != nil || len(got) != 2 || got[0].Service != "ocserv.service" || got[1].Service != "ocserv-env.service" {
		t.Fatalf("expected ocserv.service and ocserv-env.service, got %+v err=%v", got, err)
	}

	// Explicitly targeted custom wrapper unit is still preserved when requested via --service.
	explicit, err := Discover(t.Context(), Options{
		Root:    root,
		Service: "my-vpn.service",
		Units: []Unit{
			{Service: "my-vpn.service", Active: true, ExecStart: "{ path=/bin/sh ; argv[]=/bin/sh -c 'exec /usr/sbin/ocserv -c /etc/ocserv/ocserv.conf' ; ignore_errors=no }"},
			{Service: "ocservpilot-agent.service", Active: true, ExecStart: "{ path=/usr/bin/ocpilot-agent ; argv[]=/usr/bin/ocpilot-agent agent ; ignore_errors=no }"},
		},
	})
	if err != nil || len(explicit) != 1 || explicit[0].Service != "my-vpn.service" {
		t.Fatalf("expected explicit wrapper service to be kept, got %+v err=%v", explicit, err)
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
