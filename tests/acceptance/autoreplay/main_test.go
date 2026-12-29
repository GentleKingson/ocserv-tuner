package main

import (
	"bytes"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/autotune"
)

func TestReplay(t *testing.T) {
	for _, wrong := range []bool{false, true} {
		var trace bytes.Buffer
		v := autotune.SessionStatus{Candidate: "tls", Protocol: "tls", NativeKnown: true, QueueValid: true, Queue: "fq_codel/0:", RTTUS: 90000, UnsentBytes: 2000000, TXDelta: 375000, SentDelta: 400000, AckDelta: 400000}
		for i := 0; i <= 8; i++ {
			v.DataSegments += 300
			v.Packets += 280
			v.DequeuedBytes += v.TXDelta
			if i == 8 && !wrong {
				v.PathBPS = 2940000
			}
			if err := json.MarshalWrite(&trace, autotune.Status{At: time.Unix(int64(i), 0), Sessions: []autotune.SessionStatus{v}}); err != nil {
				t.Fatal(err)
			}
			trace.WriteByte('\n')
		}
		if wrong {
			trace.WriteString("invalid after divergence\n")
		}
		n, err := replay(&trace)
		if wrong && (n != 8 || err == nil || !strings.Contains(err.Error(), "2940000 bit/s")) || !wrong && (n != 9 || err != nil) {
			t.Fatal(n, err)
		}
	}
}

func TestReplayPauseResume(t *testing.T) {
	var trace bytes.Buffer
	var ctrl autotune.Control
	var s autotune.Sample
	s.QueueStats.TinBytes = new(uint64(0))
	v := autotune.SessionStatus{
		Device: "vpns0", Candidate: "tls", Protocol: "tls", PathKey: "0123456789abcdef",
		NativeKnown: true, QueueValid: true, DelayValid: true, Queue: "cake/7f01:",
		RTTUS: 90000, DelayUS: 5000, PeakUS: 10000,
	}
	var path uint64
	emit := func(sec int64, tx, sent, ack, unsent uint64) {
		v.PreviousPathBPS = path
		v.TXDelta, v.SentDelta, v.AckDelta, v.UnsentBytes = tx, sent, ack, unsent
		if tx > 0 {
			v.DataSegments += 300
			v.Packets += 280
			v.DequeuedBytes += tx
			*s.TinBytes += tx
			v.TinBytes = new(*s.TinBytes)
		}
		v.BacklogBytes = 0
		at := time.Unix(sec, 0)
		s.At, s.TUNAt, s.QueueAt = at, at, at
		s.Eligible, s.QueueValid, s.DelayValid = true, true, true
		s.PathKey, s.Queue = v.PathKey, v.Queue
		s.RTT = time.Duration(v.RTTUS) * time.Microsecond
		s.Delay = time.Duration(v.DelayUS) * time.Microsecond
		s.Peak = time.Duration(v.PeakUS) * time.Microsecond
		s.TX += tx
		s.Dequeued = v.DequeuedBytes
		s.Sent += sent
		s.Acked += ack
		s.Unsent = unsent
		s.Packets = v.Packets
		s.Segments = v.DataSegments
		d := ctrl.Step(s)
		v.PathBPS = d.Path
		path = d.Path
		if err := json.MarshalWrite(&trace, autotune.Status{At: at, Sessions: []autotune.SessionStatus{v}}); err != nil {
			t.Fatal(err)
		}
		trace.WriteByte('\n')
	}
	// t=0..1 establishes quiet RTT baseline (70ms), t=2..11 congests at 95ms -> trial at t=11;
	// t=12 idle -> saves resumeRate; t=13..18 resumes in 5s (< 10s cold learn).
	v.RTTUS = 70000
	emit(0, 375000, 400000, 400000, 0)
	emit(1, 375000, 400000, 400000, 0)
	v.RTTUS = 95000
	emit(2, 375000, 180000, 400000, 220000)
	for sec := int64(3); sec <= 11; sec++ {
		emit(sec, 375000, 400000, 400000, 220000)
	}
	if path == 0 {
		t.Fatal("expected initial trial")
	}
	emit(12, 0, 0, 0, 0)
	if path != 0 {
		t.Fatal("expected idle withdraw")
	}
	emit(13, 375000, 180000, 400000, 220000)
	for sec := int64(14); sec <= 19; sec++ {
		emit(sec, 375000, 400000, 400000, 220000)
	}
	if path == 0 {
		t.Fatal("expected fast resume trial within 6s of activity")
	}
	n, err := replay(&trace)
	if err != nil || n != 20 {
		t.Fatalf("replay failed at %d: %v", n, err)
	}
}
