package ocserv

import (
	"context"
	"encoding/binary"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDiagLoopback(t *testing.T) {
	t.Run("IPv4", func(t *testing.T) { testDiagLoopback(t, "4", "127.0.0.1:0", syscall.AF_INET) })
	t.Run("IPv6", func(t *testing.T) { testDiagLoopback(t, "6", "[::1]:0", syscall.AF_INET6) })
}

func testDiagLoopback(t *testing.T, version, address string, family byte) {
	ln, err := net.Listen("tcp"+version, address)
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	client, err := net.Dial("tcp"+version, ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if _, err := client.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(server, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	udp, err := net.Dial("udp"+version, ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	table := make(diagTable)
	before := time.Now()
	if err := table.dump(t.Context(), "/proc", family, syscall.IPPROTO_TCP); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOENT) {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	after := time.Now()
	if err := table.dump(t.Context(), "/proc", family, syscall.IPPROTO_UDP); err != nil {
		t.Fatal(err)
	}
	var tcpOK, udpOK bool
	for _, d := range table {
		if d.peer.String() != ln.Addr().String() {
			continue
		}
		if d.udp && d.local.String() == udp.LocalAddr().String() {
			udpOK = d.established && d.cookie != ""
			t.Logf("UDP proc fallback: %t", d.fromProc)
		}
		if !d.udp && d.local.String() == client.LocalAddr().String() {
			var s AutoSession
			tcpOK = d.tcp(&s) && d.cookie != "" && s.Sent == 5 && s.DataSegments > 0 && !s.TCPAt.Before(before) && !s.TCPAt.After(after) && s.TCPAt != s.TCPAt.Round(0)
		}
	}
	if !tcpOK || !udpOK {
		t.Fatalf("TCP=%t UDP=%t", tcpOK, udpOK)
	}
}

func TestDiagWorker(t *testing.T) {
	proc := t.TempDir()
	dir := filepath.Join(proc, "23")
	for _, path := range []string{"23/fd", "24/fd"} {
		if err := os.MkdirAll(filepath.Join(proc, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "comm"), []byte("ocserv-worker\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[81]", filepath.Join(dir, "fd/8")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 216)
	b[0], b[7] = 1, 0x81
	for i, v := range map[int]uint32{68: 12345, 100: 4, 136: 55, 144: 9, 156: 47} {
		binary.NativeEndian.PutUint32(b[i:], v)
	}
	for i, v := range map[int]uint64{120: 4500, 176: 56999, 200: 6500, 208: 1500} {
		binary.NativeEndian.PutUint64(b[i:], v)
	}
	d := diagSocket{local: netip.MustParseAddrPort("192.0.2.1:443"), peer: netip.MustParseAddrPort("192.0.2.5:4321"), cookie: "ab", group: 44, established: true, info: b, cong: []byte("bbr\x00"), at: time.Now()}
	u := autoUser{ID: 23, Local: "192.0.2.1", Peer: "192.0.2.5", Username: "user", Vhost: "site", Device: "vpn0"}
	row := strings.Fields("23 user site 192.0.2.5 10.0.0.1 vpn0 1m (no-dtls) connected")
	owners, err := socketOwners(t.Context(), proc)
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(d diagSocket) (AutoSession, bool) {
		var s AutoSession
		ok := diagTable{"socket:[81]": d}.lookup(&s, u, dir, row, owners, 44)
		return s, ok
	}
	s, ok := lookup(d)
	if !ok || s.Protocol != "tls" || s.Worker != "ab" || s.Sent != 5000 || s.Acked != 4500 || s.RTT != 12345*time.Microsecond || s.RwndLimited != 56 || s.Retrans != 4 || s.Segments != 55 || s.DataSegments != 47 || s.Unsent != 9 || !s.BBR || !s.AppLimited || s.TCPAt != d.at {
		t.Fatal("incorrect TCP sample")
	}
	if s.TCP.RwndUS != 56999 || s.TCP.SendWindow != nil || s.TCP.TotalRTO != nil {
		t.Fatal(s.TCP)
	}
	extended := d
	extended.info = append(b, make([]byte, 32)...)
	extended.info[1] = 3
	for i, v := range map[int]uint32{24: 7, 80: 16, 148: 112000, 228: 32123} {
		binary.NativeEndian.PutUint32(extended.info[i:], v)
	}
	binary.NativeEndian.PutUint64(extended.info[104:], 2_000_000)
	binary.NativeEndian.PutUint64(extended.info[160:], 1_500_000)
	binary.NativeEndian.PutUint64(extended.info[168:], 123456)
	binary.NativeEndian.PutUint64(extended.info[184:], 5678)
	binary.NativeEndian.PutUint16(extended.info[240:], 11)
	bbr := make([]byte, 20)
	binary.NativeEndian.PutUint32(bbr[0:], 1_750_000)
	binary.NativeEndian.PutUint32(bbr[8:], 110000)
	extended.bbr = bbr
	full, ok := lookup(extended)
	if x := full.TCP; !ok || x.CAState != 3 || x.Unacked != 7 || x.Cwnd != 16 || x.BusyUS != 123456 || x.SndbufUS != 5678 || *x.SendWindow != 32123 || *x.TotalRTO != 11 ||
		x.MinRTTUS != 112000 || x.PacingRateBPS != 16_000_000 || x.DeliveryRateBPS != 12_000_000 || x.BBRBwBPS != 14_000_000 {
		t.Fatal(x)
	}
	for _, change := range []func(*diagSocket){
		func(d *diagSocket) { d.info = b[:215] },
		func(d *diagSocket) { d.cong = nil },
		func(d *diagSocket) { d.cookie = "" },
		func(d *diagSocket) { d.group = 45 },
		func(d *diagSocket) { d.peer = d.local },
	} {
		bad := d
		change(&bad)
		if _, ok := lookup(bad); ok {
			t.Fatal("accepted invalid socket")
		}
	}
	udpFD := filepath.Join(dir, "fd/9")
	if err := os.Symlink("socket:[82]", udpFD); err != nil {
		t.Fatal(err)
	}
	owners, err = socketOwners(t.Context(), proc)
	if err != nil {
		t.Fatal(err)
	}
	row[7] = "(AES-128-GCM)"
	u.Other = map[string]jsontext.Value{"DTLS cipher": []byte(`"(DTLS1.2)-(PSK)-(AES-128-GCM)"`)}
	table := diagTable{"socket:[81]": d, "socket:[82]": {
		local: netip.MustParseAddrPort("192.0.2.1:8443"), peer: netip.MustParseAddrPort("192.0.2.5:4444"),
		cookie: "bc", group: 44, established: true, udp: true,
	}}
	var dtls AutoSession
	if !table.lookup(&dtls, u, dir, row, owners, 44) || dtls.Protocol != "dtls" || dtls.Worker != "ab/bc" || dtls.LocalPort != 8443 || dtls.PeerPort != 4444 {
		t.Fatal("incorrect DTLS sample")
	}
	if err := os.Remove(udpFD); err != nil {
		t.Fatal(err)
	}
	if table.lookup(new(AutoSession), u, dir, row, owners, 44) {
		t.Fatal("lost UDP fd classified as fallback")
	}
	if err := os.Symlink("socket:[81]", filepath.Join(proc, "24/fd/7")); err != nil {
		t.Fatal(err)
	}
	owners, err = socketOwners(t.Context(), proc)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lookup(d); ok {
		t.Fatal("accepted shared socket")
	}
}

func TestEmptySampler(t *testing.T) {
	calls := 0
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls++
		if name != "occtl" || strings.Join(args, " ") != "--json show users" {
			t.Fatal("unexpected query")
		}
		return []byte("[]"), nil
	}
	rows, err := collectSessions(t.Context(), run, "", "", "", nil, nil)
	if err != nil || len(rows) != 0 || calls != 1 {
		t.Fatal("expected one empty query")
	}
}

func TestSamplerCache(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"self/ns", "11/ns", "system.slice/ocserv.service"} {
		if err := os.MkdirAll(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"self/ns/net", "11/ns/net"} {
		if err := os.Symlink("net:[42]", filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(file, body string) {
		if err := os.WriteFile(filepath.Join(root, "11", file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const group = "/system.slice/ocserv.service"
	write("cgroup", "0::"+group)
	stat := "11 (ocserv) S " + strings.Repeat("0 ", 18)
	write("stat", stat+"123")
	var s Sampler
	calls := 0
	id := strings.Repeat("a", 32)
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "systemctl" || strings.Join(args, " ") != "show -p ControlGroup -p MainPID -p InvocationID -- ocserv.service" {
			t.Fatal("unexpected query")
		}
		calls++
		return []byte("MainPID=11\nControlGroup=" + group + "\nInvocationID=" + id), nil
	}
	verify := func() bool { return s.verify(t.Context(), run, "ocserv.service", "", root, root) }
	if !verify() || !verify() || calls != 1 {
		t.Fatal("identity not cached")
	}
	write("stat", stat+"124")
	if !verify() || calls != 2 || s.main.start != "124" {
		t.Fatal("missed pid reuse")
	}
	s.checked = s.checked.Add(-2 * time.Minute)
	id = strings.Repeat("b", 32)
	if !verify() || calls != 3 || s.invocation != id {
		t.Fatal("missed refresh")
	}
	write("cgroup", "0::/other")
	if verify() || calls != 4 || s.pid != "" {
		t.Fatal("trusted stale cgroup")
	}
}
