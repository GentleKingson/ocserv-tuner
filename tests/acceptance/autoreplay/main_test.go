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
