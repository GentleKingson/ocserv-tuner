// Command autoload measures TCP download goodput in the isolated IPv4 network.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
)

func download(c net.Conn) error {
	buf := make([]byte, 32768)
	for {
		if err := c.SetWriteDeadline(time.Now().Add(15 * time.Minute)); err != nil {
			return err
		}
		if _, err := c.Write(buf); err != nil {
			return err
		}
	}
}

func listen(addr string) (net.Listener, error) {
	var config net.ListenConfig
	if cc := os.Getenv("AUTOLOAD_CC"); cc != "" {
		if cc != "bbr" && cc != "cubic" {
			return nil, errors.New("AUTOLOAD_CC must be bbr or cubic")
		}
		// Accepted sockets inherit both settings. Keep the inner sender at
		// UINT_MAX even when testing a lower namespace default for the tunnel.
		config.Control = func(_, _ string, raw syscall.RawConn) error {
			var optErr error
			err := raw.Control(func(fd uintptr) {
				const tcpNotsentLowat = 25 // linux/tcp.h: TCP_NOTSENT_LOWAT
				optErr = syscall.SetsockoptString(int(fd), syscall.IPPROTO_TCP, syscall.TCP_CONGESTION, cc)
				if optErr == nil {
					optErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpNotsentLowat, -1)
				}
			})
			return errors.Join(err, optErr)
		}
	}
	return config.Listen(context.Background(), "tcp4", addr)
}

func serve(addr string) error {
	l, err := listen(addr)
	if err != nil {
		return err
	}
	defer l.Close()
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer c.Close()
			// Readers close with data still in flight at the last deadline.
			if err := download(c); !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
				fmt.Fprintln(os.Stderr, err)
			}
		}()
	}
}

type sample struct {
	begin, end time.Time
	bytes      int64
	err        error
}

func receive(c net.Conn, start time.Time, seconds int, results chan<- sample, done <-chan struct{}) {
	buf := make([]byte, 65536)
	now := time.Now()
	var pending int
	for seq := 1; seq <= seconds; seq++ {
		deadline := start.Add(time.Duration(seq) * time.Second)
		s := sample{begin: now, err: c.SetReadDeadline(deadline)}
		for s.err == nil && now.Before(deadline) {
			// Charge each Read once, in the half-open window containing
			// its completion. A late return stays pending across deadlines.
			s.bytes += int64(pending)
			pending, s.err = c.Read(buf)
			now = time.Now()
			if errors.Is(s.err, os.ErrDeadlineExceeded) {
				s.err = nil
			}
		}
		s.end = now
		select {
		case results <- s:
		case <-done:
			return
		}
		if s.err != nil {
			return
		}
	}
}

func measure(conns []net.Conn, seconds int, out, diag io.Writer) error {
	done := make(chan struct{})
	defer close(done)
	streams := make([]chan sample, len(conns))
	start := time.Now()
	for i, c := range conns {
		streams[i] = make(chan sample, 1)
		go receive(c, start, seconds, streams[i], done)
	}
	begin := start
	for seq := 1; seq <= seconds; seq++ {
		end := begin.Add(time.Second)
		var total int64
		for i, ch := range streams {
			s := <-ch
			if s.err != nil {
				return fmt.Errorf("stream %d second %d: %w", i+1, seq, s.err)
			}
			total += s.bytes
			if _, err := fmt.Fprintln(diag, seq, i+1, s.bytes, s.begin.UnixMicro(), s.end.UnixMicro()); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(out, seq, total, begin.UnixMicro(), end.UnixMicro()); err != nil {
			return err
		}
		begin = end
	}
	return nil
}

func run(args []string) error {
	addr := "198.51.100.2:7777"
	switch os.Getenv("AUTOLOAD_HEALTHY") {
	case "", "0":
	case "1":
		addr = "198.51.100.2:7778"
	default:
		return errors.New("AUTOLOAD_HEALTHY must be 0 or 1")
	}
	if len(args) == 0 {
		return serve(addr)
	}
	seconds, err := strconv.Atoi(args[0])
	streams := 1
	if err == nil && len(args) == 2 {
		streams, err = strconv.Atoi(args[1])
	}
	if err != nil || len(args) > 2 || seconds < 1 || seconds > 86400 || streams < 1 || streams > 1024 {
		return errors.New("usage: autoload [SECONDS (1..86400) [STREAMS (1..1024)]]")
	}
	conns := make([]net.Conn, streams)
	errs := make([]error, streams)
	var wg sync.WaitGroup
	for i := range conns {
		wg.Go(func() { conns[i], errs[i] = net.DialTimeout("tcp4", addr, 5*time.Second) })
	}
	wg.Wait()
	for _, c := range conns {
		if c != nil {
			defer c.Close()
		}
	}
	for i, err := range errs {
		if err != nil {
			return fmt.Errorf("stream %d: %w", i+1, err)
		}
	}
	return measure(conns, seconds, os.Stdout, os.Stderr)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
