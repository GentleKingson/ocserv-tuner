package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func TestLimitedSnapshot(t *testing.T) {
	raw, e := os.ReadFile("../system/testdata/limited.json")
	if e != nil {
		t.Fatal(e)
	}
	s, e := system.Decode(bytes.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	b, e := json.Marshal(s)
	if e != nil {
		t.Fatal(e)
	}
	s, e = system.Decode(bytes.NewReader(b))
	if e != nil {
		t.Fatal(e)
	}
	zero := s.Deltas["Udp.RcvbufErrors"]
	if zero.Status != "valid" || zero.Value != 0 || s.Capabilities["udp"].Status != "unavailable" {
		t.Fatal(s)
	}
	for _, bad := range []string{string(raw) + "{}", `{"schema_version":2}`, `{"schema_version":1,"bad":0}`, strings.Replace(string(raw), "valid", "not-a-state", 1)} {
		if _, e := system.Decode(strings.NewReader(bad)); e == nil {
			t.Fatal(bad)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := Collect(ctx, CollectOptions{Root: t.TempDir()}); e == nil {
		t.Fatal("cancel ignored")
	}
	var delay time.Duration
	_, e = Collect(t.Context(), CollectOptions{Root: t.TempDir(), Wait: func(ctx context.Context, d time.Duration) error { delay = d; return nil }})
	if e != nil || delay != 20*time.Second {
		t.Fatal(e, delay)
	}
}

func TestWorkerShare(t *testing.T) {
	m := func(v uint64) system.Measurement[uint64] { return system.Valid("test", v) }
	d := map[string]system.Measurement[uint64]{"cpu.total": m(400), "worker.7.ticks": m(92)}
	workerShare(d, 4)
	if d["worker.7.busy_pct"].Value != 92 {
		t.Fatal(d)
	}
}

func TestMissingValue(t *testing.T) {
	b, err := os.ReadFile("../system/testdata/limited.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"", `"value":null,`} {
		if _, err = system.Decode(strings.NewReader(strings.Replace(string(b), `"value":0,`, v, 1))); err == nil {
			t.Error("missing sample became zero")
		}
	}
}
