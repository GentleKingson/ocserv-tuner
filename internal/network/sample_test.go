package network

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func TestResetCounter(t *testing.T) {
	a := system.Counter{BootID: "a", Identity: "ns:1", Measurement: system.Valid("rx", uint64(90))}
	for _, c := range []struct {
		boot, id string
		v        uint64
		ok       bool
	}{{"b", "ns:1", 93, false}, {"a", "ns:2", 1, false}, {"a", "ns:1", 1, false}, {"a", "ns:1", 93, true}} {
		b := a
		b.BootID = c.boot
		b.Identity = c.id
		b.Value = c.v
		d := Delta(a, b)
		if (d.Status == "valid") != c.ok || c.ok && d.Value != 3 {
			t.Fatal(d)
		}
	}
}

func TestSample(t *testing.T) {
	root := t.TempDir()
	for name, value := range map[string]string{"proc/sys/kernel/random/boot_id": "boot", "proc/net/snmp": "Udp: New RcvbufErrors\nUdp: 4 7", "proc/net/softnet_stat": "00000003 0000000f 00000001", "proc/stat": "cpu 1 2 3 4 5 6 7 8"} {
		p := filepath.Join(root, name)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte(value), 0600); e != nil {
			t.Fatal(e)
		}
	}
	s, e := Sample(t.Context(), root)
	if e != nil || s.Counters["Udp.RcvbufErrors"].Value != 7 || s.Counters["softnet.dropped"].Value != 15 || s.Counters["cpu.steal"].Value != 8 {
		t.Fatal(e, s.Counters)
	}
	for _, bad := range []string{"Udp: A", "Udp: A B\nUdp: 1", "Udp: A\nUdp: 18446744073709551616"} {
		if parsePairs(bad, func(string, uint64) {}) == nil {
			t.Error(bad)
		}
	}
}

func TestSocket(t *testing.T) {
	s := socketStats("UNCONN 0 0 0.0.0.0:443 0.0.0.0:* users:((\"ocserv-worker\",pid=4,fd=3)) ino:23 skmem:(r90,rb100,t0,tb0,d5)\nUNCONN 0 0 *:53 *:* users:((\"named\",pid=1,fd=3)) ino:42 skmem:(r0,rb10,d7)")
	if len(s) != 1 || s["4:23"].drops != 5 {
		t.Fatal(s)
	}
}

func TestAbsentStats(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "ip"), []byte("#!/bin/sh\necho '[{\"ifname\":\"test0\",\"ifindex\":5,\"mtu\":1500,\"stats64\":{\"rx\":{\"dropped\":0}}}]'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := Sample(t.Context(), "/")
	if err != nil || s.Counters["test0.rx_missed"].Status == "valid" || s.Counters["test0.rx_dropped"].Status != "valid" {
		t.Fatal(err, s.Counters["test0.rx_missed"])
	}
}
