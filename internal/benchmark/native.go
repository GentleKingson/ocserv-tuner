package benchmark

import (
	"context"

	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"
)

type Round struct {
	Number, Flows, Size                           int
	Bytes, Rate                                   uint64
	Direction, Target, Device, Path, Outer, Probe string
	Duration                                      time.Duration
	Controlled, Keepalive                         bool
}
type Sample struct {
	Sustained               bool    `json:",omitempty"`
	Short                   bool    `json:",omitempty"`
	Fairness                float64 `json:",omitempty"`
	StartupBytes            *uint64 `json:",omitempty"`
	WindowBytes             uint64  `json:",omitempty"`
	Round                   Round
	Bytes                   uint64
	Duration, Warmup        time.Duration
	BPS                     float64
	Resume                  Latency
	RTT, Loaded, Connect    Latency
	Loss                    PacketLoss
	Status, Reason          string
	Client                  Resources
	Server                  Resources `json:",omitzero"`
	ExactPMTU, NATConfirmed bool
}

// Legacy peers use a one-byte start signal of 1 and omit confirmation.
// Echoing the byte count in "start" offers receiver confirmation to new peers.
const (
	downloadStart   byte = 1
	downloadConfirm byte = 2
)

func (s *Session) handle(c net.Conn, f frame) {
	if f.Kind != "data" || f.Round < 1 || f.Round > s.Profile.Rounds || f.Flows < 1 || f.Flows > s.Profile.Flows || f.Bytes == 0 || f.Bytes > s.Profile.Bytes || f.Direction != "upload" && f.Direction != "download" || s.Profile.Direction != "both" && s.Profile.Direction != f.Direction {
		return
	}
	if f.Sustained != s.Profile.Sustained || f.Sustained && (f.Flows != s.Profile.Flows || f.Bidirectional != (s.Profile.Direction == "both")) {
		return
	}
	if !s.reserve(f.Direction, f.Flows) {
		return
	}
	defer s.release(f.Direction)
	if s.budget.Take(f.Bytes) != f.Bytes {
		return
	}
	group := s.beginGroup(f)
	if writeFrame(c, frame{Kind: "start", Sustained: f.Sustained, Seq: f.Seq, Bytes: f.Bytes}) != nil {
		return
	}
	if f.Sustained {
		s.handleWindow(c, f, group)
		return
	}
	if f.Direction == "download" {
		var goByte [1]byte
		if _, e := io.ReadFull(c, goByte[:]); e != nil {
			return
		}
		if goByte[0] != downloadStart && goByte[0] != downloadConfirm {
			return
		}
		if send(s.ctx, c, f.Bytes, s.Profile.streamRate(), uint64(f.Flows)) != nil {
			return
		}
		if goByte[0] == downloadConfirm {
			ack, err := readFrame(c)
			if err != nil || ack.Kind != "received" || ack.Seq != f.Seq || ack.Bytes != f.Bytes {
				return
			}
		}
		s.record(group, f, f.Bytes, goByte[0] == downloadConfirm)
		writeFrame(c, frame{Kind: "sent", Seq: f.Seq, Bytes: f.Bytes})
		return
	}
	n, e := io.CopyN(io.Discard, c, int64(f.Bytes))
	if e == nil {
		s.record(group, f, f.Bytes, true)
		writeFrame(c, frame{Kind: "received", Bytes: uint64(n), Seq: f.Seq})
	}
}
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func send(ctx context.Context, c net.Conn, n, rate, flows uint64) error {
	block := make([]byte, 32768)
	start := time.Now()
	for written := uint64(0); written < n; {
		size := min(n-written, uint64(len(block)))
		if rate > 0 {
			d, e := Estimate(written+size, max(1, rate/flows))
			if e != nil {
				return e
			}
			if e = sleep(ctx, d-time.Since(start)); e != nil {
				return e
			}
		}
		m, e := c.Write(block[:size])
		if e != nil {
			return e
		}
		written += uint64(m)
	}
	return nil
}
func (s *Session) stream(ctx context.Context, f frame, start <-chan struct{}, ready chan<- error, received func(), epoch *time.Time, window *streamBytes) (uint64, time.Duration, error) {
	elapsed := stopwatch()
	conn, e := dialTLS(ctx, s.address, s.device, s.config)
	if e != nil {
		ready <- e
		return 0, 0, e
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	signal := downloadStart
	if e = writeFrame(conn, f); e == nil {
		var reply frame
		reply, e = readFrame(conn)
		if reply.Bytes == f.Bytes {
			signal = downloadConfirm
		} else {
			s.legacy.Store(true)
		}
		if e == nil && (reply.Sustained != f.Sustained || f.Sustained && signal != downloadConfirm || reply.Kind != "start" || reply.Seq != f.Seq) {
			e = errFrame
		}
	}
	warm := elapsed()
	ready <- e
	if e != nil {
		return 0, warm, e
	}
	select {
	case <-start:
	case <-ctx.Done():
		return 0, warm, ctx.Err()
	}
	if f.Sustained {
		ack, err := s.streamWindow(ctx, conn, f, *epoch, &window.startup)
		if err != nil {
			return 0, warm, err
		}
		window.measured = ack.WindowBytes
		return ack.Bytes, warm, nil
	}
	if f.Direction == "download" {
		if _, e := conn.Write([]byte{signal}); e != nil {
			return 0, warm, e
		}
		n, e := io.CopyN(io.Discard, conn, int64(f.Bytes))
		if e != nil {
			return 0, warm, e
		}
		received()
		if signal == downloadConfirm {
			if e = writeFrame(conn, frame{Kind: "received", Seq: f.Seq, Bytes: uint64(n)}); e != nil {
				return 0, warm, e
			}
		}
		ack, e := readFrame(conn)
		if e != nil || ack.Seq != f.Seq || ack.Kind != "sent" || ack.Bytes != f.Bytes {
			return 0, warm, errFrame
		}
		return uint64(n), warm, nil
	}
	if e = send(ctx, conn, f.Bytes, s.Profile.streamRate(), uint64(f.Flows)); e != nil {
		return 0, warm, e
	}
	reply, e := readFrame(conn)
	if e != nil || reply.Kind != "received" || reply.Seq != f.Seq || reply.Bytes != f.Bytes {
		return 0, warm, errFrame
	}
	received()
	return reply.Bytes, warm, nil
}
func (s *Session) Measure(parent context.Context, r Round) (Sample, error) {
	sample := Sample{Round: r, Status: "invalid"}
	if s.control == nil || r.Number < 1 || r.Number > s.Profile.Rounds || r.Flows != 1 && r.Flows != 4 && r.Flows != 8 || r.Flows > s.Profile.Flows || r.Bytes < uint64(r.Flows) || r.Bytes > s.Profile.Bytes {
		return sample, errFrame
	}
	sample.Sustained = s.Profile.Sustained
	if sample.Sustained && (r.Direction != s.Profile.Direction || r.Flows != s.Profile.Flows) {
		return sample, errFrame
	}
	ctx, cancel := context.WithDeadline(parent, s.budget.until)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if e := ctx.Err(); e != nil {
		return sample, e
	}
	ap := netip.MustParseAddrPort(s.address)
	dst := ap.Addr()
	protocol := "tcp"
	if r.Direction == "udp" {
		protocol = "udp"
	}
	path, e := system.TransportRoute(ctx, protocol, ap)
	if e != nil {
		return sample, e
	}
	if !dst.IsLoopback() && (system.VerifyPath(path, r.Device) != nil || r.Device != s.device) {
		return sample, fmt.Errorf("route not authorized")
	}
	if r.Direction == "udp" {
		sample, e := s.datagrams(ctx, r)
		if e != nil {
			return sample, e
		}
		after, e := system.TransportRoute(ctx, protocol, ap)
		if e != nil || !path.SameRoute(after) {
			return sample, fmt.Errorf("UDP route changed")
		}
		sample.Client = resourceDelta(path, after)
		return sample, nil
	}
	if r.Direction != "upload" && r.Direction != "download" && r.Direction != "both" || s.Profile.Direction != "both" && s.Profile.Direction != r.Direction {
		return sample, errFrame
	}
	if s.budget.Take(r.Bytes) != r.Bytes {
		return sample, fmt.Errorf("budget exhausted")
	}
	count := r.Flows
	if r.Direction == "both" {
		count *= 2
	}
	if sample.Sustained && (r.Bytes < uint64(count) || time.Until(s.budget.until) <= transferTime) {
		return sample, s.reportBudgetFailure()
	}
	ready := make(chan error, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	type result struct {
		n    uint64
		warm time.Duration
		err  error
	}
	results := make([]result, count)
	// Closing start publishes the common clock to all streams. Exclude
	// the final download confirmation round trip from measured goodput.
	var elapsed func() time.Duration
	var epoch time.Time
	windows := make([]streamBytes, count)
	durations := make([]time.Duration, count)
	for i := range count {
		direction := r.Direction
		if direction == "both" {
			direction = []string{"upload", "download"}[i%2]
		}
		n := r.Bytes / uint64(count)
		if uint64(i) < r.Bytes%uint64(count) {
			n++
		}
		f := frame{Sustained: sample.Sustained, Bidirectional: r.Direction == "both", Kind: "data", Token: s.key, ID: s.cred.ID, Seq: s.seq.Add(1), Round: r.Number, Flows: r.Flows, Bytes: n, Direction: direction}
		wg.Go(func() {
			a, b, e := s.stream(ctx, f, start, ready, func() { durations[i] = elapsed() }, &epoch, &windows[i])
			results[i] = result{a, b, e}
			if e != nil {
				cancel()
			}
		})
	}
	for range count {
		if <-ready != nil {
			cancel()
		}
	}
	// TLS setup may have used the last part of the window budget.
	// Cancel waiting streams without broadcasting the start signal.
	if sample.Sustained && ctx.Err() == nil && time.Until(s.budget.until) <= transferTime {
		cancel()
		wg.Wait()
		return sample, s.reportBudgetFailure()
	}
	epoch = time.Now()
	elapsed = stopwatch()
	close(start)
	finished := make(chan struct{})
	loaded := make(chan Latency, 1)
	go func() {
		var timings []time.Duration
		for {
			start := stopwatch()
			if _, e := s.Echo(ctx, 1, 0); e != nil {
				loaded <- Statistics(timings, len(timings)+1)
				return
			}
			if !sample.Sustained || time.Since(epoch) >= warmupTime && time.Since(epoch) < transferTime {
				timings = append(timings, start())
			}
			if sample.Sustained && time.Since(epoch) >= transferTime {
				loaded <- Statistics(timings, len(timings))
				return
			}
			select {
			case <-finished:
				loaded <- Statistics(timings, len(timings))
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	wg.Wait()
	for _, d := range durations {
		sample.Duration = max(sample.Duration, d)
	}
	close(finished)
	sample.Loaded = <-loaded
	for _, res := range results {
		if res.err == errSustainedBudget {
			return sample, res.err
		}
	}
	var sum, squares [2]float64
	if sample.Sustained && r.Direction == "download" {
		sample.StartupBytes = new(uint64)
	}
	for i, res := range results {
		sample.WindowBytes += windows[i].measured
		if sample.StartupBytes != nil {
			*sample.StartupBytes += windows[i].startup
		}
		if res.err != nil {
			return sample, res.err
		}
		var rate float64
		if sample.Sustained {
			rate = Goodput(windows[i].measured, windowTime)
		} else {
			rate = Goodput(res.n, durations[i])
		}
		// Do not compare upload and download on an asymmetric link.
		d := i % (count / r.Flows)
		sum[d] += rate
		squares[d] += rate * rate
		sample.Bytes += res.n
		sample.Warmup = max(sample.Warmup, res.warm)
	}
	if r.Flows > 1 {
		sample.Fairness = 1
		for d := range count / r.Flows {
			if squares[d] == 0 {
				sample.Fairness = 0
				break
			}
			sample.Fairness = min(sample.Fairness, sum[d]*sum[d]/(float64(r.Flows)*squares[d]))
		}
	}
	after, e := system.TransportRoute(ctx, protocol, ap)
	if e != nil || !path.SameRoute(after) {
		return sample, fmt.Errorf("path changed")
	}
	sample.BPS = Goodput(sample.Bytes, sample.Duration)
	if sample.Sustained {
		if sample.WindowBytes == 0 {
			return sample, s.reportBudgetFailure()
		}
		sample.Warmup = warmupTime
		sample.Duration = windowTime
		sample.BPS = Goodput(sample.WindowBytes, windowTime)
	} else {
		sample.Short = sample.Duration < time.Second
	}
	sample.Status = "complete"
	sample.Client = resourceDelta(path, after)
	return sample, nil
}
func (s *Session) Echo(ctx context.Context, count int, interval time.Duration) (Latency, error) {
	return s.echoUntil(ctx, count, interval, s.budget.until)
}
func echoFits(left, interval, last time.Duration) bool { return left > interval+last }
func (s *Session) echoUntil(ctx context.Context, count int, interval time.Duration, until time.Time) (Latency, error) {
	var times []time.Duration
	deadline := s.budget.until
	if limit, ok := ctx.Deadline(); ok {
		deadline = minTime(deadline, limit)
	}
	// A timed-out reply cannot be skipped on this ordered control stream.
	stop := context.AfterFunc(ctx, func() { s.control.SetDeadline(time.Now()) })
	defer stop()
	for i := range count {
		if i > 0 {
			if !echoFits(time.Until(until), interval, times[i-1]) {
				break
			}
			if e := sleep(ctx, interval); e != nil {
				return Statistics(times, i), e
			}
		}
		begin := time.Now()
		s.control.SetDeadline(minTime(deadline, begin.Add(12*time.Second)))
		if err := ctx.Err(); err != nil {
			return Statistics(times, i), err
		}
		seq := s.pings.Add(1)
		if e := writeFrame(s.control, frame{Kind: "ping", ID: s.cred.ID, Seq: seq}); e != nil {
			return Statistics(times, i+1), e
		}
		f, e := readFrame(s.control)
		if e != nil || f.Seq != seq || f.Kind != "ping" {
			return Statistics(times, i+1), errFrame
		}
		times = append(times, time.Since(begin))
	}
	return Statistics(times, len(times)), nil
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
