package benchmark

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

const (
	warmupTime   = time.Second
	windowTime   = 4 * time.Second
	transferTime = warmupTime + windowTime
	// Allow data already queued in TCP and the final receipts to drain,
	// without letting a stalled peer consume the entire session.
	drainTime = 12 * time.Second
)

var errSustainedBudget = errors.New("sustained TCP budget insufficient for 1s warmup and 4s window")

// A short remaining deadline can abort a round before any data streams
// exist. Report this over the paired control channel before disconnecting.
func (s *Session) reportBudgetFailure() error {
	if err := s.control.SetDeadline(s.budget.until); err != nil {
		return errors.Join(errSustainedBudget, err)
	}
	err := writeFrame(s.control, frame{Kind: "budget", ID: s.cred.ID, Seq: s.pings.Add(1)})
	return errors.Join(errSustainedBudget, err)
}

func (v Sample) validTCP() bool {
	if v.StartupBytes != nil && (!v.Sustained || v.Round.Direction != "download" || v.WindowBytes > v.Bytes || *v.StartupBytes > v.Bytes-v.WindowBytes) {
		return false
	}
	if v.Fairness < 0 || v.Fairness > 1 || v.Fairness != 0 && v.Round.Flows < 2 {
		return false
	}
	if !v.Sustained {
		return v.WindowBytes == 0 && v.Warmup > 0 && v.Bytes == v.Round.Bytes
	}
	return v.Warmup == warmupTime && v.Duration == windowTime && v.Bytes > 0 && v.Bytes <= v.Round.Bytes && v.WindowBytes > 0 && v.WindowBytes <= v.Bytes && v.BPS == Goodput(v.WindowBytes, windowTime)
}

// Each block has a four-byte length. Zero ends the payload, leaving TLS open
// for receiver confirmation. An EOF without that marker is an interruption.
const blockSize = 32768

func sendWindow(ctx context.Context, c net.Conn, f frame, rate uint64, start time.Time) (uint64, error) {
	end := start.Add(transferTime)
	chunk := uint64(blockSize)
	if rate != 0 {
		rate /= uint64(f.Flows)
		if rate == 0 {
			return 0, errSustainedBudget
		}
		chunk = min(chunk, max(1, rate/400)) // pace in at most 20ms steps
	}
	block := make([]byte, 4+chunk)
	var n uint64
	for n < f.Bytes && time.Now().Before(end) {
		size := min(chunk, f.Bytes-n)
		if rate != 0 {
			due, err := Estimate(n+size, rate)
			if err != nil {
				return n, err
			}
			if err = sleep(ctx, time.Until(start.Add(min(due, transferTime)))); err != nil {
				return n, err
			}
			if due >= transferTime || !time.Now().Before(end) {
				break
			}
		}
		binary.BigEndian.PutUint32(block, uint32(size))
		if _, err := c.Write(block[:size+4]); err != nil {
			return n, err
		}
		n += size
	}
	_, err := c.Write([]byte{0, 0, 0, 0})
	return n, err
}

type streamBytes struct{ startup, measured uint64 }

func receiveWindow(c net.Conn, f frame, start time.Time, startup *uint64) (frame, error) {
	ack := frame{Kind: "received", Seq: f.Seq, Sustained: true}
	buf := make([]byte, blockSize)
	for {
		if _, err := io.ReadFull(c, buf[:4]); err != nil {
			return ack, err
		}
		left := uint64(binary.BigEndian.Uint32(buf))
		if left == 0 {
			if ack.Bytes != f.Bytes && time.Since(start) < transferTime {
				return ack, errFrame
			}
			return ack, nil
		}
		if left > blockSize || left > f.Bytes-ack.Bytes {
			return ack, errFrame
		}
		for left > 0 {
			n, err := c.Read(buf[:left])
			elapsed := time.Since(start)
			ack.Bytes += uint64(n)
			if elapsed < warmupTime {
				*startup += uint64(n)
			} else if elapsed < transferTime {
				ack.WindowBytes += uint64(n)
			}
			left -= uint64(n)
			if err != nil {
				return ack, err
			}
		}
	}
}

func validAck(ack, f frame, n uint64) bool {
	return ack.Sustained && ack.Kind == "received" && ack.Seq == f.Seq && ack.Bytes == n && ack.WindowBytes <= n
}

// Each stream must contribute during the common window and finish
// before exhausting its byte allocation.
func windowResult(ack, f frame) (frame, error) {
	if ack.Bytes == f.Bytes || ack.WindowBytes == 0 {
		return ack, errSustainedBudget
	}
	return ack, nil
}

func (s *Session) handleWindow(c net.Conn, f frame, group *traffic) {
	var signal [1]byte
	if _, err := io.ReadFull(c, signal[:]); err != nil || signal[0] != downloadConfirm {
		return
	}
	start := group.clock()
	if err := c.SetDeadline(minTime(s.budget.until, start.Add(transferTime+drainTime))); err != nil {
		return
	}
	var ack frame
	if f.Direction == "download" {
		n, err := sendWindow(s.ctx, c, f, s.Profile.streamRate(), start)
		if err != nil {
			return
		}
		ack, err = readFrame(c)
		if err != nil || !validAck(ack, f, n) {
			return
		}
		ack.Kind = "sent"
	} else {
		// The upload sender waits for this receipt so even a faster final
		// packet cannot end the server's common receive window early.
		if _, err := c.Write([]byte{downloadConfirm}); err != nil {
			return
		}
		var err error
		ack, err = receiveWindow(c, f, start, new(uint64))
		if err != nil {
			return
		}
	}
	if _, err := windowResult(ack, f); err != nil {
		s.exhausted.Store(true)
	} else {
		f.WindowBytes = ack.WindowBytes
		s.record(group, f, ack.Bytes, true)
	}
	writeFrame(c, ack)
}

func (s *Session) streamWindow(ctx context.Context, c net.Conn, f frame, start time.Time, startup *uint64) (frame, error) {
	deadline, _ := ctx.Deadline()
	if err := c.SetDeadline(minTime(deadline, start.Add(transferTime+drainTime))); err != nil {
		return frame{}, err
	}
	if _, err := c.Write([]byte{downloadConfirm}); err != nil {
		return frame{}, err
	}
	if f.Direction == "download" {
		ack, err := receiveWindow(c, f, start, startup)
		if err != nil {
			return frame{}, err
		}
		if err = writeFrame(c, ack); err != nil {
			return frame{}, err
		}
		reply, err := readFrame(c)
		if err != nil {
			return frame{}, err
		}
		if reply.Kind != "sent" || !reply.Sustained || reply.Seq != ack.Seq || reply.Bytes != ack.Bytes || reply.WindowBytes != ack.WindowBytes {
			return frame{}, errFrame
		}
		return windowResult(ack, f)
	}
	var signal [1]byte
	if _, err := io.ReadFull(c, signal[:]); err != nil {
		return frame{}, err
	}
	if signal[0] != downloadConfirm {
		return frame{}, errFrame
	}
	n, err := sendWindow(ctx, c, f, s.Profile.streamRate(), time.Now())
	if err != nil {
		return frame{}, err
	}
	ack, err := readFrame(c)
	if err != nil {
		return frame{}, err
	}
	if !validAck(ack, f, n) {
		return frame{}, errFrame
	}
	return windowResult(ack, f)
}
