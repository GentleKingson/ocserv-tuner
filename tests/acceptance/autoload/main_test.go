package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestInnerSenderIsolation(t *testing.T) {
	t.Setenv("AUTOLOAD_CC", "invalid")
	if l, err := listen("127.0.0.1:0"); err == nil {
		l.Close()
		t.Fatal("unknown algorithm silently inherited the host default")
	}
	t.Setenv("AUTOLOAD_CC", "cubic")
	l, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	peer, err := net.DialTimeout("tcp4", l.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) {
		lowat, err := syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, 25)
		if err != nil || uint32(lowat) != ^uint32(0) {
			t.Errorf("inner TCP_NOTSENT_LOWAT = %d, err = %v", lowat, err)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// Simulate a reader descheduled between receiving data and returning it.
type delayedConn struct{ net.Conn }

func (c delayedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		time.Sleep(1100 * time.Millisecond)
	}
	return n, err
}

func TestSharedWindows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, aw := net.Pipe()
		b, bw := net.Pipe()
		defer a.Close()
		defer aw.Close()
		defer b.Close()
		defer bw.Close()
		go func() {
			if _, err := aw.Write([]byte("abc")); err != nil {
				t.Error(err)
			}
			if _, err := bw.Write([]byte("xy")); err != nil {
				t.Error(err)
			}
			time.Sleep(1500 * time.Millisecond)
			if _, err := aw.Write([]byte("defg")); err != nil {
				t.Error(err)
			}
		}()
		var out, diag bytes.Buffer
		start := time.Now().UnixMicro()
		if err := measure([]net.Conn{a, delayedConn{b}}, 2, &out, &diag); err != nil {
			t.Fatal(err)
		}
		mid, late, end := start+1000000, start+1100000, start+2000000
		if out.String() != fmt.Sprintf("1 3 %d %d\n2 6 %d %d\n", start, mid, mid, end) {
			t.Fatal(out.String())
		}
		if diag.String() != fmt.Sprintf("1 1 3 %d %d\n1 2 0 %d %d\n2 1 4 %d %d\n2 2 2 %d %d\n", start, mid, start, late, mid, end, late, end) {
			t.Fatal(diag.String())
		}
	})
}

func TestEarlyClose(t *testing.T) {
	c, peer := net.Pipe()
	defer c.Close()
	peer.Close()
	var out bytes.Buffer
	if err := measure([]net.Conn{c}, 600, &out, io.Discard); !errors.Is(err, io.ErrClosedPipe) || out.Len() != 0 {
		t.Fatalf("err=%v output=%q", err, out.String())
	}
}

func TestDownloadPast600Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, server := net.Pipe()
		defer c.Close()
		go func() {
			defer server.Close()
			if err := download(server); !errors.Is(err, io.ErrClosedPipe) {
				t.Error(err)
			}
		}()
		time.Sleep(11 * time.Minute)
		if _, err := io.CopyN(io.Discard, c, 1); err != nil {
			t.Fatal(err)
		}
	})
}
