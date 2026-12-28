package ocserv

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutoNativeTX(t *testing.T) {
	for _, tc := range []struct {
		row   string
		bps   uint64
		known bool
	}{
		{`{"Limit RX":"80.0 kB/s","Limit TX":"40.0 kB/s"}`, 320000, true},
		{`{"Limit TX":"1000 bytes/s"}`, 8000, true},
		{`{"Limit TX":"999.0 kB/s"}`, 7992000, true},
		{`{"Limit TX":"1.0 MB/s"}`, 0, false},
		{`{"Limit TX":"2.0 GB/s"}`, 0, false},
		{`{"Limit TX":"4.1 kB/s"}`, 0, false},
		{`{"Limit TX":"18446744073709551615 bytes/s"}`, 0, false},
		{`{"Limit TX":40000}`, 0, false},
		{`{"Limit TX":null}`, 0, false},
		{`{"Limit TX":"40.0 kB/s","limit-tx":"10.0 kB/s"}`, 0, false},
		{`{"Limit RX":"80.0 kB/s"}`, 0, false},
		{`{"raw_connected_at":15,"DPD":"10","KeepAlive":"5","Restricted to routes":"False","Limit RX":"80.0 kB/s"}`, 0, true},
	} {
		var u autoUser
		if err := jsonv2.Unmarshal([]byte(tc.row), &u); err != nil {
			t.Fatal(err)
		}
		if bps, known := u.nativeTX(); bps != tc.bps || known != tc.known {
			t.Errorf("%s: %d, %t", tc.row, bps, known)
		}
	}
}

func TestAutoSessions(t *testing.T) {
	const group = "/system.slice/ocserv.service"
	const user = `{"ID":23,"State":"connected","Username":"private","vhost":"site","Device":"vpn0","Remote IP":"192.0.2.5","Local Device IP":"192.0.2.1","TLS ciphersuite":"(TLS1.3)-AES","Limit TX":"40.0 kB/s"}`
	const text = `23 private site 192.0.2.5 10.0.0.1 vpn0 1m:10s (no-dtls) connected`
	const tcp = `0 9 192.0.2.1:443 192.0.2.5:4321 users:(("ocserv-worker",pid=23,fd=8)) ino:81 sk:ab cgroup:/system.slice/ocserv.service <-> ts sack bbr rtt:12.345/1 bytes_sent:5000 bytes_acked:4500 segs_out:55 data_segs_out:47 app_limited bbr:(bw:12Mbps) notsent:9 retrans:1/4 rwnd_limited:56ms(1.2%)`
	const udp = `ESTAB 0 0 192.0.2.1:8443 192.0.2.5:4444 users:(("ocserv-worker",pid=23,fd=9)) ino:82 sk:bc cgroup:/system.slice/ocserv.service`
	dtlsUser := strings.TrimSuffix(user, "}") + `,"DTLS cipher":"(DTLS1.2)-(PSK)-(AES-128-GCM)"}`
	dtlsText := strings.ReplaceAll(text, "(no-dtls)", "(AES-128-GCM)")
	proc := t.TempDir()
	for _, dir := range []string{"23/fd", "23/fdinfo", "23/ns", "23/net", "self/ns"} {
		if err := os.MkdirAll(filepath.Join(proc, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, target := range map[string]string{"23/fd/8": "socket:[81]", "23/fd/9": "socket:[82]", "23/ns/net": "net:[4]", "self/ns/net": "net:[4]"} {
		if err := os.Symlink(target, filepath.Join(proc, path)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, value string) {
		if err := os.WriteFile(filepath.Join(proc, "23", path), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("cgroup", "0::"+group)
	write("net/udp", "1: 010200C0:20FB 050200C0:115C 01 0:0 0:0 0 0 0 82")
	shortUDP, _, _ := strings.Cut(udp, " ino:")
	stat := "23 (ocserv-worker) S " + strings.Repeat("0 ", 18)
	for _, tc := range []struct{ name, users, table, stream, datagram, protocol string }{
		{"tls", user, text, tcp, "", "tls"},
		{"retransmitted_payload", user, text, strings.Replace(tcp, "bytes_sent:5000", "bytes_sent:6500 bytes_retrans:1500", 1), "", "tls"},
		{"invalid_retransmitted_bytes", user, text, tcp + " bytes_retrans:5001", "", ""},
		{"login_in_progress", `{"ID":24,"State":"pre-auth","Routes":[],"Routes":"default"},` + user, text, tcp, "", "tls"},
		{"duplicate_routes_connected", strings.TrimSuffix(user, "}") + `,"Routes":[],"Routes":"default"}`, text, tcp, "", "error"},
		{"ambiguous_login", `{"ID":24,"State":"pre-auth","Routes":[],"Routes":"default","ID":23},` + user, text, tcp, "", "error"},
		{"dtls", dtlsUser, dtlsText, tcp, udp, "dtls"},
		{"proc_udp", dtlsUser, dtlsText, tcp, shortUDP, "dtls"},
		{"proc_udp_wrong_port", dtlsUser, dtlsText, tcp, strings.ReplaceAll(shortUDP, "4444", "4445"), "unknown"},
		{"fallback", dtlsUser, dtlsText, tcp, "", "fallback"},
		{"switching", user, text, tcp, udp, "switching"},
		{"missing", user, "", tcp, "", "unknown"},
		{"conflict", dtlsUser, text, tcp, "", "unknown"},
		{"wrong_udp", dtlsUser, dtlsText, tcp, strings.ReplaceAll(udp, "192.0.2.5", "192.0.2.7"), "unknown"},
		{"duplicate", user + "," + user, text, tcp, "", ""},
		{"shared", user + "," + strings.ReplaceAll(user, "23", "24"), text, tcp, "", ""},
		{"sockets", user, text, tcp + "\n" + tcp, "", ""},
		{"inode", user, text, strings.ReplaceAll(tcp, "ino:81", "ino:55"), "", ""},
		{"group", user, text, strings.ReplaceAll(tcp, "system.slice", "other.slice"), "", ""},
		{"rtt", user, text, strings.ReplaceAll(tcp, "12.345", "bad"), "", ""},
		{"worker_reuse", user, text, tcp, "", ""},
		{"device_reuse", user, text, tcp, "", ""},
		{"duplicate_key", strings.ReplaceAll(user, `"ID":23`, `"ID":12,"ID":23`), text, tcp, "", "error"},
		{"query_failure", user, text, tcp, "", "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write("stat", stat+"100")
			write("fdinfo/7", "iff:\tvpn0\n")
			run := func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name + " " + strings.Join(args, " ") {
				case "systemctl show -p ControlGroup --value -- ocserv.service":
					return []byte(group), nil
				case "occtl --json --socket-file /run/occtl.socket show users":
					return []byte("[" + tc.users + "]"), nil
				case "occtl --socket-file /run/occtl.socket show users":
					return []byte(tc.table), nil
				case "ss -HtinpeO state established":
					return []byte(tc.stream), nil
				case "ss -HunapeO":
					if tc.name == "query_failure" {
						return nil, errors.New("private")
					}
					if tc.name == "worker_reuse" {
						write("stat", stat+"101")
					}
					if tc.name == "device_reuse" {
						write("fdinfo/7", "iff:\tvpn1")
					}
					return []byte(tc.datagram), nil
				}
				t.Fatal("unexpected command")
				return nil, nil
			}
			got, err := autoSessions(t.Context(), run, "ocserv.service", "/run/occtl.socket", proc, func(string) (int, string, error) { return 10, "identity", nil })
			if tc.protocol == "error" {
				if err == nil || strings.Contains(err.Error(), "private") || len(got) != 0 {
					t.Fatal("unsafe failure")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.protocol == "" {
				if len(got) != 0 {
					t.Fatal("accepted ambiguous sample")
				}
				return
			}
			if len(got) != 1 || got[0].Protocol != tc.protocol {
				t.Fatalf("unexpected result %v", got)
			}
			s := got[0]
			if s.DataSegments != 47 {
				t.Fatal(s.DataSegments)
			}
			if s.Account != "site\x00private" || !strings.HasPrefix(s.Worker, "23/100/ab") || s.Index != 10 || s.Identity != "identity" || s.Peer != "192.0.2.5" || s.Local != "192.0.2.1" || !s.NativeKnown || s.NativeBPS != 320000 || !s.BBR || !s.AppLimited || s.RTT != 12345*time.Microsecond || s.Acked != 4500 || s.Sent != 5000 || s.Unsent != 9 || s.Retrans != 4 || s.Segments != 55 || s.RwndLimited != 56 {
				t.Fatal("incorrect sample")
			}
			local, peer := uint16(443), uint16(4321)
			if tc.protocol == "dtls" {
				local, peer = 8443, 4444
			}
			if s.LocalPort != local || s.PeerPort != peer {
				t.Fatal("incorrect outer ports")
			}
			b, err := json.Marshal(s)
			out := fmt.Sprintf("%+v %#v %s", s, s, b)
			if err != nil || strings.Contains(out, "private") || strings.Contains(out, "192.0.2.") || strings.Contains(out, "Port") {
				t.Fatal("unsafe report")
			}
		})
	}
}
