// Command autoecho measures ICMP latency inside an isolated Linux test network.
package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"
)

const (
	timeout = 5 * time.Second
	// linux/net_tstamp.h: TX_SOFTWARE, RX_SOFTWARE, SOFTWARE, TX_SCHED.
	timestampFlags = 1<<1 | 1<<3 | 1<<4 | 1<<8
	txSoftware     = 0 // linux/errqueue.h: SCM_TSTAMP_SND
	txSched        = 1
)

type sample struct {
	planned, sent, read time.Time
	sched, tx, rx       int64 // Software stamps are CLOCK_REALTIME ns, zero if absent.
}

func request(id, seq uint16) [64]byte {
	b := [64]byte{8}
	binary.BigEndian.PutUint16(b[4:], id)
	binary.BigEndian.PutUint16(b[6:], seq)
	sum := uint32(8<<8) + uint32(id) + uint32(seq)
	for sum > 65535 {
		sum = sum&65535 + sum>>16
	}
	binary.BigEndian.PutUint16(b[2:], ^uint16(sum))
	return b
}

func match(samples []sample, b []byte, kind byte, id uint16) *sample {
	if len(b) != 64 || b[0] != kind || b[1] != 0 || binary.BigEndian.Uint16(b[4:]) != id {
		return nil
	}
	i := int(binary.BigEndian.Uint16(b[6:]))
	if i >= len(samples) {
		return nil
	}
	return &samples[i]
}

func stamps(oob []byte, flags int) (ns int64, stage int) {
	stage = -1
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil || flags&syscall.MSG_CTRUNC != 0 {
		return
	}
	for _, m := range msgs {
		d := m.Data
		switch {
		case m.Header.Level == syscall.SOL_SOCKET && m.Header.Type == syscall.SO_TIMESTAMPING:
			// SCM_TIMESTAMPING has three native timespecs; only ts[0] is software.
			var ts syscall.Timespec
			if len(d) >= 3*binary.Size(ts) {
				_, err := binary.Decode(d, binary.NativeEndian, &ts)
				if err == nil && ts.Sec >= 0 && ts.Nsec >= 0 && ts.Nsec < 1e9 {
					ns = ts.Nano()
				}
			}
		case m.Header.Level == syscall.IPPROTO_IP && m.Header.Type == syscall.IP_RECVERR && len(d) >= 16:
			// sock_extended_err: only SO_EE_ORIGIN_TIMESTAMPING carries a TX stage.
			if d[4] == 4 && binary.NativeEndian.Uint32(d) == uint32(syscall.ENOMSG) {
				stage = int(binary.NativeEndian.Uint32(d[8:]))
			}
		}
	}
	return
}

func drain(fd int, samples []sample, id uint16) error {
	var b [1500]byte
	var oob [512]byte
	for {
		n, k, flags, _, err := syscall.Recvmsg(fd, b[:], oob[:], syscall.MSG_ERRQUEUE|syscall.MSG_DONTWAIT)
		if err == syscall.EAGAIN {
			return nil
		}
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		// The echoed outgoing packet may include link and IP headers. Match the
		// original request, not queue order (events can be missing or reordered).
		if n < 64 || flags&syscall.MSG_TRUNC != 0 {
			continue
		}
		s := match(samples, b[n-64:n], 8, id)
		if s == nil {
			continue
		}
		ns, stage := stamps(oob[:k], flags)
		switch stage {
		case txSched:
			if s.sched == 0 {
				s.sched = ns
			}
		case txSoftware:
			if s.tx == 0 {
				s.tx = ns
			}
		}
	}
}

func receive(c *net.IPConn, samples []sample, dest net.IP, id uint16) error {
	var b [1500]byte
	var oob [512]byte
	for left := len(samples); left > 0; {
		n, k, flags, src, err := c.ReadMsgIP(b[:], oob[:])
		now := time.Now()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil
		}
		if err != nil {
			return err
		}
		if n < 20 || !src.IP.Equal(dest) || b[0]>>4 != 4 || flags&syscall.MSG_TRUNC != 0 {
			continue
		}
		h := int(b[0]&15) * 4
		if h < 20 || h > n {
			continue
		}
		s := match(samples, b[h:n], 0, id)
		if s != nil && s.read.IsZero() {
			s.read = now
			s.rx, _ = stamps(oob[:k], flags)
			left--
		}
	}
	return nil
}

func measure(dest net.IP, count int, interval, phase time.Duration) ([]sample, error) {
	c, err := net.ListenIP("ip4:icmp", &net.IPAddr{IP: net.IPv4zero})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	raw, err := c.SyscallConn()
	if err != nil {
		return nil, err
	}
	var optErr error
	if err := raw.Control(func(fd uintptr) {
		optErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_TIMESTAMPING, timestampFlags)
	}); err != nil {
		return nil, err
	}
	if optErr != nil {
		fmt.Fprintln(os.Stderr, "SO_TIMESTAMPING unavailable:", optErr)
	}
	samples := make([]sample, count)
	id := uint16(os.Getpid())
	collect := func() error {
		var e error
		if err := raw.Control(func(fd uintptr) { e = drain(int(fd), samples, id) }); err != nil {
			return err
		}
		return e
	}
	done := make(chan error, 1)
	go func() { done <- receive(c, samples, dest, id) }()
	addr := &net.IPAddr{IP: dest}
	start := time.Now().Add(phase)
	for i := range samples {
		b := request(id, uint16(i))
		s := &samples[i]
		s.planned = start.Add(time.Duration(i) * interval)
		time.Sleep(time.Until(s.planned))
		s.sent = time.Now()
		if _, err := c.WriteToIP(b[:], addr); err != nil {
			return nil, err
		}
		if err := collect(); err != nil {
			return nil, err
		}
	}
	if err := c.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	if err := <-done; err != nil {
		return nil, err
	}
	return samples, collect()
}

func delta(end, start int64) any {
	if start <= 0 || end < start {
		return "NA"
	}
	return end - start
}

func report(out, diag io.Writer, samples []sample) {
	fmt.Fprintln(diag, "seq send_late_ns sent_unix_ns tx_sched_unix_ns tx_software_unix_ns rx_software_unix_ns read_unix_ns send_sched_ns sched_tx_ns tx_rx_ns rx_read_ns")
	for i, s := range samples {
		d := s.read.Sub(s.sent)
		var read int64
		if !s.read.IsZero() {
			read = s.read.UnixNano()
		}
		if s.read.IsZero() || d < 0 || d > timeout {
			// Keep observed late stamps in the diagnostic stream only.
			d = -1
		}
		fmt.Fprintln(out, i, s.sent.UnixMicro(), d.Microseconds(), d.Nanoseconds())
		sent := s.sent.UnixNano()
		fmt.Fprintln(diag, i, s.sent.Sub(s.planned).Nanoseconds(), sent,
			stamp(s.sched), stamp(s.tx), stamp(s.rx), stamp(read),
			delta(s.sched, sent), delta(s.tx, s.sched), delta(s.rx, s.tx), delta(read, s.rx))
	}
}

func stamp(t int64) any {
	if t <= 0 {
		return "NA"
	}
	return t
}

func main() {
	if len(os.Args) != 4 && len(os.Args) != 5 {
		usage()
	}
	count, e1 := strconv.Atoi(os.Args[1])
	interval, e2 := strconv.Atoi(os.Args[2])
	phase, e3 := strconv.Atoi(os.Args[3])
	dest := net.ParseIP("198.51.100.2")
	if len(os.Args) == 5 {
		dest = net.ParseIP(os.Args[4])
	}
	if e1 != nil || e2 != nil || e3 != nil || count < 1 || count > 65536 || interval < 1 || interval > 86400000 || phase < 0 || phase > 86400000 || dest.To4() == nil {
		usage()
	}
	samples, err := measure(dest, count, time.Duration(interval)*time.Millisecond, time.Duration(phase)*time.Millisecond)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	report(os.Stdout, os.Stderr, samples)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: autoecho COUNT INTERVAL_MS PHASE_MS [IPv4]")
	os.Exit(2)
}
