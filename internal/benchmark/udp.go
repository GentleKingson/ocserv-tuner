package benchmark

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"net"
	"net/netip"
	"time"
)

type PacketLoss struct{ Sent, Lost, Duplicates, Reordered, Longest uint64 }

func Loss(seq []uint64, sent uint64) PacketLoss {
	out := PacketLoss{Sent: sent}
	seen := map[uint64]bool{}
	var last uint64
	for _, n := range seq {
		if n == 0 || n > sent {
			continue
		}
		if seen[n] {
			out.Duplicates++
			continue
		}
		seen[n] = true
		if n < last {
			out.Reordered++
		}
		last = max(last, n)
	}
	out.Lost = sent - uint64(len(seen))
	var gap uint64
	for n := range sent {
		if seen[n+1] {
			gap = 0
		} else {
			gap++
			out.Longest = max(gap, out.Longest)
		}
	}
	return out
}

// Each datagram is bound to a temporary TLS-issued key. The first two
// exchanges prove return reachability before an echo can carry payload.
func sign(key string, b []byte) {
	m := hmac.New(sha256.New, []byte(key))
	m.Write(b[32:])
	copy(b, m.Sum(nil))
}
func validTag(key string, b []byte) bool {
	if len(b) < 72 {
		return false
	}
	m := hmac.New(sha256.New, []byte(key))
	m.Write(b[32:])
	return hmac.Equal(b[:32], m.Sum(nil))
}
func (s *Session) serveUDP() {
	if s.Profile.Sustained {
		return
	}
	b := make([]byte, 1501)
	var peer netip.AddrPort
	var challenge string
	var last uint64
	var next time.Time
	for {
		n, addr, e := s.udp.ReadFromUDPAddrPort(b)
		if e != nil {
			return
		}
		s.mu.Lock()
		key, ip := s.key, s.peer
		s.mu.Unlock()
		if s.Profile.Rate == 0 || key == "" || addr.Addr().Unmap() != ip || n > 1500 || !validTag(key, b[:n]) || s.Profile.Direction != "both" || time.Now().After(s.budget.until) {
			continue
		}
		seq := binary.BigEndian.Uint64(b[32:])
		if seq <= last {
			continue
		}
		switch b[40] {
		case 1:
			if n != 72 || peer.IsValid() {
				continue
			}
			peer = addr
			challenge = rand.Text()
			copy(b[41:67], challenge)
			b[40] = 2
		case 3:
			if n != 72 || addr != peer || challenge == "" || string(b[41:67]) != challenge {
				continue
			}
			s.mu.Lock()
			s.udpPeer = addr
			challenge = ""
			s.mu.Unlock()
			b[40] = 4
		case 5:
			if !s.acceptUDP(addr, key) || s.budget.Take(uint64(n)*2) != uint64(n)*2 {
				continue
			}
			delay, e := Estimate(uint64(n*2), s.Profile.Rate)
			if e != nil {
				return
			}
			if e = sleep(s.ctx, time.Until(next)); e != nil {
				return
			}
			next = time.Now().Add(delay)
			s.udpSent.Add(uint64(n))
			b[40] = 6
		default:
			continue
		}
		last = seq
		sign(key, b[:n])
		if _, e = s.udp.WriteToUDPAddrPort(b[:n], addr); e != nil {
			return
		}
	}
}
func (s *Session) datagrams(ctx context.Context, r Round) (Sample, error) {
	sample := Sample{Round: r, Status: "invalid"}
	if s.Profile.Direction != "both" || r.Rate == 0 || r.Rate > 1e12 || r.Rate > s.Profile.Rate {
		return sample, errFrame
	}
	if s.udp == nil {
		p, e := system.TransportRoute(ctx, "udp", netip.MustParseAddrPort(s.address))
		if e != nil {
			return sample, e
		}
		conn, e := p.Dial(ctx, "udp", s.address, s.device)
		if e != nil {
			return sample, e
		}
		c := conn.(*net.UDPConn)
		s.udp = c
		context.AfterFunc(s.ctx, func() { c.Close() })
	}
	c := s.udp
	stop := context.AfterFunc(ctx, func() { c.SetDeadline(time.Now()) })
	defer stop()
	exchange := func(b []byte, kind byte) (time.Duration, error) {
		if e := ctx.Err(); e != nil {
			return 0, e
		}
		seq := s.seq.Add(1)
		binary.BigEndian.PutUint64(b[32:], seq)
		b[40] = kind
		sign(s.key, b)
		start := time.Now()
		c.SetDeadline(minTime(start.Add(3*time.Second), s.budget.until))
		if _, e := c.Write(b); e != nil {
			return 0, e
		}
		n, e := c.Read(b)
		if e != nil {
			return 0, e
		}
		if n != len(b) || !validTag(s.key, b) || binary.BigEndian.Uint64(b[32:]) != seq || b[40] != kind+1 {
			return 0, errFrame
		}
		return time.Since(start), nil
	}
	if s.challenge == "" {
		b := make([]byte, 72)
		if _, e := exchange(b, 1); e != nil {
			return sample, e
		}
		if _, e := exchange(b, 3); e != nil {
			return sample, e
		}
		s.challenge = "verified"
	}
	size := r.Size
	if size == 0 {
		size = 1200
	}
	if size < 72 || size > 1500 {
		return sample, errFrame
	}
	var times []time.Duration
	var received []uint64
	var sent uint64
	cost := uint64(size * 2)
	count := min(r.Bytes/cost, 6000)
	if count == 0 {
		return sample, fmt.Errorf("UDP budget too small")
	}
	elapsed := stopwatch()
	base := s.seq.Load()
	sentAt := make(map[uint64]time.Duration)
	replies := make(map[uint64]bool)
	buffer := make([]byte, size)
	type arrival struct {
		seq uint64
		at  time.Duration
		err error
	}
	arrivals := make(chan arrival, count)
	done := make(chan struct{})
	stopped := make(chan struct{})
	if e := c.SetReadDeadline(s.budget.until); e != nil {
		return sample, e
	}
	go func() {
		defer close(stopped)
		buf := make([]byte, size+1)
		for {
			n, e := c.Read(buf)
			at := elapsed()
			if e == nil && (n != size || buf[40] != 6 || !validTag(s.key, buf[:n])) {
				continue
			}
			select {
			case arrivals <- arrival{binary.BigEndian.Uint64(buf[32:]), at, e}:
			case <-done:
				return
			}
			if e != nil {
				return
			}
		}
	}()
	defer func() { close(done); c.SetReadDeadline(time.Now()); <-stopped }()
	for index, pct := range []uint64{10, 25, 50, 75, 90, 100} {
		delay, e := Estimate(cost, max(1, r.Rate*pct/100))
		if e != nil {
			return sample, e
		}
		end := count * uint64(index+1) / 6
		stageStart := base + sent
		pending := end - sent
		for sent < end {
			if e = sleep(ctx, delay); e != nil {
				return sample, e
			}
			if s.budget.Take(cost) != cost {
				return sample, fmt.Errorf("budget exhausted")
			}
			seq := s.seq.Add(1)
			binary.BigEndian.PutUint64(buffer[32:], seq)
			buffer[40] = 5
			sign(s.key, buffer)
			sentAt[seq] = elapsed()
			if e = c.SetWriteDeadline(s.budget.until); e != nil {
				return sample, e
			}
			if _, e = c.Write(buffer); e != nil {
				return sample, e
			}
			sent++
		}
		timeout := time.After(3 * time.Second)
	collect:
		for pending > 0 {
			var a arrival
			select {
			case a = <-arrivals:
			case <-timeout:
				break collect
			case <-ctx.Done():
				return sample, ctx.Err()
			}
			if a.err != nil {
				return sample, a.err
			}
			seq := a.seq
			when, ok := sentAt[seq]
			if !ok {
				continue
			}
			received = append(received, seq-base)
			if replies[seq] {
				continue
			}
			replies[seq] = true
			if seq > stageStart {
				pending--
			}
			times = append(times, a.at-when)
			sample.Bytes += uint64(size)
		}
		if sent-uint64(len(replies)) > sent/20 {
			break
		}
	}
	if e := ctx.Err(); e != nil {
		return sample, e
	}
	sample.Loss = Loss(received, sent)
	sample.RTT = Statistics(times, int(sent))
	sample.Duration = elapsed()
	sample.BPS = Goodput(sample.Bytes, sample.Duration)
	sample.Status = "complete"
	if len(received) == 0 {
		return sample, fmt.Errorf("no UDP replies")
	}
	return sample, nil
}
