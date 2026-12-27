package cli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

func TestAdaptiveFeedback(t *testing.T) {
	var sample outerSample
	if err := sample.parse(strings.Fields("sk:770e8 bytes_sent:3000000 bytes_acked:2460985 notsent:694008")); err != nil || sample.acked != 2460985 || sample.unsent != 694008 || sample.cookie != 0x770e8 {
		t.Fatal(sample, err)
	}
	for _, raw := range []string{"sk:123", "bytes_acked:4", "sk:7 bytes_acked:5 notsent:-1"} {
		if err := new(outerSample).parse(strings.Fields(raw)); err == nil {
			t.Fatal(raw)
		}
	}
	c := rateControl{previous: sample}
	rate := uint64(2400000)
	step := func(acked, unsent, want uint64) {
		t.Helper()
		sample.at = sample.at.Add(time.Second)
		sample.acked += acked
		sample.unsent = unsent
		var err error
		rate, err = c.next(sample, rate, 800000, 2400000)
		if err != nil || rate != want {
			t.Fatalf("got %d want %d: %v", rate, want, err)
		}
	}
	step(200000, 40001, 2400000)
	step(200000, 40000, 2400000) // exactly 200 ms resets the streak
	step(200000, 50000, 2400000)
	step(200000, 50000, 1440000)
	step(0, 100000, 1440000)
	step(0, 100000, 800000)
	for range 4 {
		step(0, 0, 800000)
	}
	step(50000, 0, 800000)
	step(50000, 0, 1000000)
	step(50000, 100000, 1000000)
	step(50000, 60000, 1000000) // backlog is draining
	rate = 2200000
	step(300000, 0, 2200000)
	step(300000, 0, 2200000)
	step(300000, 0, 2400000)
	sample.cookie++
	sample.at = sample.at.Add(time.Second)
	if _, err := c.next(sample, rate, 800000, 2400000); !errors.Is(err, transaction.ErrDrift) {
		t.Fatal(err)
	}
}
