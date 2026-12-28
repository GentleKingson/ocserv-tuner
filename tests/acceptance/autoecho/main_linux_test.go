package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRequestAndMatch(t *testing.T) {
	b := request(65535, 63488) // sum 0x1ffff needs a second carry fold.
	if binary.BigEndian.Uint16(b[2:]) != 65534 {
		t.Fatal("bad checksum")
	}
	samples := make([]sample, 2)
	b = request(17, 1)
	if match(samples, b[:], 8, 17) != &samples[1] || match(samples, b[:], 0, 17) != nil || match(samples, b[:], 8, 18) != nil || match(samples[:1], b[:], 8, 17) != nil || match(samples, b[:7], 8, 17) != nil {
		t.Fatal("incorrect request association")
	}
}

func TestReport(t *testing.T) {
	sent := time.Unix(1, 0)
	var out, diag bytes.Buffer
	report(&out, &diag, []sample{
		{planned: sent.Add(-3), sent: sent, read: sent.Add(2001), sched: 1000000005, tx: 1000000007, rx: 1000002000},
		{planned: sent, sent: sent, read: sent.Add(timeout + 1)},
		{planned: sent, sent: sent, read: sent.Add(50), rx: 1000000100},
		{planned: sent, sent: sent},
	})
	if out.String() != "0 1000000 2 2001\n1 1000000 0 -1\n2 1000000 0 50\n3 1000000 0 -1\n" {
		t.Fatal(out.String())
	}
	_, rows, _ := strings.Cut(diag.String(), "\n")
	if rows != `0 3 1000000000 1000000005 1000000007 1000002000 1000002001 5 2 1993 1
1 0 1000000000 NA NA NA 6000000001 NA NA NA NA
2 0 1000000000 NA NA 1000000100 1000000050 NA NA NA NA
3 0 1000000000 NA NA NA NA NA NA NA NA
` {
		t.Fatal(rows)
	}
}

func TestTruncatedControl(t *testing.T) {
	if ns, stage := stamps([]byte{1, 2, 3}, syscall.MSG_CTRUNC); ns != 0 || stage != -1 {
		t.Fatalf("%d %d", ns, stage)
	}
}

func TestLoopback(t *testing.T) {
	if os.Getenv("AUTOECHO_LOOPBACK") != "1" {
		t.Skip("opt in with AUTOECHO_LOOPBACK=1 and CAP_NET_RAW")
	}
	samples, err := measure(net.IPv4(127, 0, 0, 1), 5, 10*time.Millisecond, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range samples {
		if s.sent.Before(s.planned) || s.read.Before(s.sent) || s.read.Sub(s.sent) > timeout || s.sched < s.sent.UnixNano() || s.tx < s.sched || s.rx < s.tx || s.read.UnixNano() < s.rx {
			t.Fatalf("sample %d: %+v", i, s)
		}
	}
}
