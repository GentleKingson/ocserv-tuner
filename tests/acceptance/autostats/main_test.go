package main

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestTimeoutRank(t *testing.T) {
	samples := make([]*float64, 21)
	for i := range 20 {
		samples[i] = new(float64(20 - i))
	}
	e, err := summarize(samples, 20)
	if err != nil || e.Sent != 21 || *e.Median != 10.5 || *e.Success != 19 || *e.All != 20 || e.AllStatus != "ok" {
		t.Fatal(e, err)
	}
	e, err = summarize(samples[1:], 20)
	if err != nil || *e.TimeoutRate != 0.05 || *e.All != 19 {
		t.Fatal(e, err)
	}
	e, err = summarize(samples[2:], 20)
	if err != nil || e.All != nil || e.AllStatus != "timeout" || *e.Success != 18 {
		t.Fatal(e, err)
	}
	e, err = summarize(samples[20:], 20)
	if err != nil || e.AllStatus != "timeout" || e.Success != nil || e.Median != nil || *e.TimeoutRate != 1 {
		t.Fatal(e, err)
	}
}

func TestRetention(t *testing.T) {
	r := run{new(uint64(100)), 1000, []*float64{}, []*float64{}}
	p := pair{ID: "a", Comparable: new(true), Off: r, On: r}
	p.On.Duration = 2000
	for n, band := range map[uint64]string{200: "excellent", 196: "excellent", 195: "pass", 190: "pass", 189: "conditional", 180: "conditional", 179: "below_90", 0: "below_90"} {
		p.On.Bytes = &n
		got, err := p.compare(1000)
		if err != nil || got.Band != band || *got.Retention != float64(n)/200 || *got.BPSDiff != float64(n)*4-800 {
			t.Fatal(n, got, err)
		}
	}
	p.Off.Bytes = new(uint64(0))
	got, err := p.compare(1000)
	if err != nil || got.Band != "incomparable" || got.Reason != "zero_control" || got.Retention != nil || got.BPSDiff != nil {
		t.Fatal(got, err)
	}
}

func TestPairedMedianCI(t *testing.T) {
	values := []float64{5, 2, 1, 3, 4, 6, 7, 8, 9}
	if s := paired(values[:5]); s.CI95 != nil || *s.Median != 3 || s.Status != "insufficient_pairs" {
		t.Fatal(s)
	}
	if s := paired(values[:6]); *s.CI95 != [2]float64{1, 6} || *s.Median != 3.5 || s.Status != "ok" {
		t.Fatal(s)
	}
	if s := paired(values); *s.CI95 != [2]float64{2, 8} || *s.Median != 5 {
		t.Fatal(s)
	}
}

func example(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("example.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExample(t *testing.T) {
	var buf bytes.Buffer
	if err := execute(strings.NewReader(example(t)), &buf); err != nil {
		t.Fatal(err)
	}
	var out report
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Pairs) != 2 || *out.PassRate != 1 || out.Retention.N != 1 || *out.Retention.Median != 0.95 || *out.BPSDiff.Median != -40000 {
		t.Fatal(buf.String())
	}
	if out.SuccessDiff.N != 1 || *out.SuccessDiff.Median != -120 || out.AllDiff.N != 0 || out.AllDiff.Median != nil || out.Pairs[0].On.AllDelta != nil {
		t.Fatal(buf.String())
	}
	b := out.Pairs[1]
	if b.Reason != "unmatched_demand" || b.Retention != nil || b.Off.Idle.AllStatus != "unknown" || b.Off.SuccessDelta != nil || *b.On.AllDelta != -2 {
		t.Fatal(buf.String())
	}
}

func TestInvalidInput(t *testing.T) {
	data := example(t)
	for _, change := range [][2]string{
		{"100000", "null"}, {"100000", "-1"}, {"100000", "18446744073709551616"},
		{`"duration_ms": 1000`, `"duration_ms": 0`}, {`"interval_ms"`, `"INTERVAL_MS"`},
		{`"b"`, `"a"`}, {`"a"`, `" "`}, {"true", "null"}, {`"comparable": true,`, ""},
		{`"id": "a"`, `"id":"x","id":"a"`}, {`"off"`, `"unknown"`},
		{"[10,12]", "null"}, {"[10,12]", "[-1]"}, {"[10,12]", "[1001]"}, {"[10,12]", "[1e400]"},
		{"[10,12]", `["10"]`}, {"", "{}"},
	} {
		var buf bytes.Buffer
		if err := execute(strings.NewReader(strings.Replace(data, change[0], change[1], 1)), &buf); err == nil || buf.Len() != 0 {
			t.Errorf("accepted %q: %s", change, buf.String())
		}
	}
}

func healthPair(id string, offLoaded, onLoaded float64) pair {
	samples := func(n int, value float64) []*float64 {
		out := make([]*float64, n)
		for i := range out {
			out[i] = new(value)
		}
		return out
	}
	return pair{ID: id, Comparable: new(true),
		Off: run{new(uint64(100)), 1000, samples(100, 10), samples(20, offLoaded)},
		On:  run{new(uint64(100)), 1000, samples(100, 10), samples(20, onLoaded)}}
}

func TestQuickGrade(t *testing.T) {
	for _, tc := range []struct {
		state                     string
		bytes                     uint64
		loaded                    float64
		controlled, safe, timeout bool
		want                      string
	}{
		{"verified", 98, 80, true, true, false, "excellent"},
		{"verified", 95, 95, true, true, false, "pass"},
		{"verified", 90, 80, true, true, false, "conditional"},
		{"verified", 94, 81, true, true, false, "failed"},
		{"verified", 89, 40, true, true, false, "failed"},
		{"verified", 98, 80, true, true, true, "failed"},
		{"verified", 98, 80, false, true, false, "insufficient"},
		{"short", 99, 30, true, true, false, "insufficient"},
		{"withdrawn", 99, 30, true, true, false, "failed"},
		{"no_trial", 99, 30, false, true, false, "observed"},
		{"no_trial", 99, 30, true, true, false, "insufficient"},
		{"no_trial", 99, 30, false, false, false, "failed"},
	} {
		p := healthPair("a", 110, tc.loaded)
		p.Quick = &evidence{tc.state, &tc.controlled, &tc.safe}
		p.On.Bytes = &tc.bytes
		window := uint32(90000)
		if tc.state == "no_trial" {
			window = 300000
		}
		p.On.Duration, p.Off.Duration = window, window
		for len(p.On.Loaded) < int(window/200) {
			p.On.Loaded = append(p.On.Loaded, &tc.loaded)
			p.Off.Loaded = append(p.Off.Loaded, new(110.0))
		}
		if tc.timeout {
			p.On.Loaded[0] = nil
		}
		r, err := analyze(experiment{200, 5000, window, []pair{p}})
		if err != nil || r.Pairs[0].QuickGrade != tc.want {
			t.Fatal(tc, r, err)
		}
	}
}

func TestShortAcceptance(t *testing.T) {
	for _, tc := range []struct {
		bytes uint64
		p95   float64
		want  string
	}{{90, 90, "pass"}, {89, 90, "failed"}, {100, 91, "failed"}} {
		p := healthPair("short", 110, tc.p95)
		p.Quick = &evidence{"verified", new(true), new(true)}
		p.On.Bytes = &tc.bytes
		p.On.Duration, p.Off.Duration = 60000, 60000
		for len(p.On.Loaded) < 300 {
			p.On.Loaded = append(p.On.Loaded, &tc.p95)
			p.Off.Loaded = append(p.Off.Loaded, new(110.0))
		}
		r, err := analyze(experiment{200, 5000, 60000, []pair{p}})
		if err != nil || r.Pairs[0].QuickGrade != tc.want {
			t.Fatal(tc, r, err)
		}
	}
}

func TestHealthMargin(t *testing.T) {
	for _, tc := range []struct{ off, on, margin float64 }{
		{50, 55, 0}, {100, 105, 0}, {200, 210, 0}, {200, 212, 2}, {200, 205, -5},
	} {
		p := healthPair("a", tc.off, tc.on)
		// Unequal idle baselines must be subtracted before differencing.
		for i := range p.On.Idle {
			p.On.Idle[i] = new(12.0)
		}
		r, err := p.compare(1000)
		if err != nil || r.HealthMargin == nil || *r.HealthMargin != tc.margin-2 {
			t.Fatalf("%+v: %+v, %v", tc, r, err)
		}
	}
	// With 5% timeouts, success-only P95 can differ from full-sample P95.
	p := healthPair("a", 50, 210)
	p.Off.Loaded = make([]*float64, 100)
	for i := range 94 {
		p.Off.Loaded[i] = new(50.0)
	}
	p.Off.Loaded[94] = new(200.0)
	r, err := p.compare(1000)
	if err != nil || *r.Off.Loaded.Success != 50 || *r.Off.Loaded.All != 200 || r.HealthMargin == nil || *r.HealthMargin != 0 {
		t.Fatal(r, err)
	}
}

func TestHealthPerPairThreshold(t *testing.T) {
	in := experiment{Interval: 500, Timeout: 1000, Window: 1000}
	for i, values := range [][2]float64{{20, 26}, {40, 46}, {60, 66}, {200, 211}, {400, 400}, {600, 600}} {
		in.Pairs = append(in.Pairs, healthPair(fmt.Sprint(i), values[0], values[1]))
	}
	out, err := analyze(in)
	// Median(diff) - median(threshold) would incorrectly give -1.5 ms.
	if err != nil || *out.AllDiff.Median != 6 || *out.HealthMargin.Median != 1 || *out.HealthMargin.CI95 != [2]float64{-30, 1} || out.HealthVerdict != "inconclusive" {
		t.Fatal(out, err)
	}
}

func TestHealthVerdict(t *testing.T) {
	for _, tc := range []struct {
		name    string
		margins []float64
		verdict string
	}{
		{"five", []float64{-1, -1, -1, -1, -1}, "inconclusive"},
		{"upper_zero", []float64{-5, -4, -3, -2, -1, 0}, "pass"},
		{"all_zero", []float64{0, 0, 0, 0, 0, 0}, "pass"},
		{"positive", []float64{1, 2, 3, 4, 5, 6}, "fail"},
		{"lower_zero", []float64{0, 1, 2, 3, 4, 5}, "inconclusive"},
		{"cross_zero", []float64{-1, -1, -1, 1, 1, 1}, "inconclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := experiment{Interval: 500, Timeout: 1000, Window: 1000}
			for i, margin := range tc.margins {
				in.Pairs = append(in.Pairs, healthPair(fmt.Sprint(i), 50, 55+margin))
			}
			data, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := execute(bytes.NewReader(data), &buf); err != nil {
				t.Fatal(err)
			}
			var out report
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.HealthVerdict != tc.verdict || out.HealthMargin.N != len(tc.margins) {
				t.Fatal(buf.String())
			}
		})
	}
}

func TestHealthIncomplete(t *testing.T) {
	for _, side := range []string{"off", "on"} {
		for _, phase := range []string{"idle", "loaded"} {
			for _, kind := range []string{"empty", "timeout", "five_percent", "short_idle"} {
				t.Run(side+"/"+phase+"/"+kind, func(t *testing.T) {
					in := experiment{Interval: 500, Timeout: 1000, Window: 1000}
					for i := range 7 {
						in.Pairs = append(in.Pairs, healthPair(fmt.Sprint(i), 50, 50))
					}
					r := &in.Pairs[6].Off
					if side == "on" {
						r = &in.Pairs[6].On
					}
					samples := &r.Idle
					if phase == "loaded" {
						samples = &r.Loaded
					}
					want, n := "inconclusive", 6
					switch kind {
					case "empty":
						*samples = []*float64{}
					case "timeout":
						for i := 0; i <= len(*samples)/20; i++ {
							(*samples)[i] = nil
						}
					case "five_percent":
						for i := range len(*samples) / 20 {
							(*samples)[i] = nil
						}
						want, n = "pass", 7 // Full-sample P95 remains finite.
					case "short_idle":
						if phase != "idle" {
							return
						}
						*samples = (*samples)[:99]
					}
					out, err := analyze(in)
					if err != nil || out.HealthVerdict != want || out.HealthMargin.N != n {
						t.Fatalf("%+v, %v", out, err)
					}
					if want == "inconclusive" && (out.HealthMargin.Status != "incomplete_pairs" || out.HealthMargin.CI95 == nil || out.Pairs[6].HealthMargin != nil) {
						t.Fatal(out)
					}
				})
			}
		}
	}
	// Demand-incomparable pairs are excluded, but zero throughput does not
	// prevent an otherwise valid latency-only health measurement.
	p := healthPair("a", 50, 50)
	p.Off.Bytes = new(uint64(0))
	r, err := p.compare(1000)
	if err != nil || r.HealthMargin == nil {
		t.Fatal(r, err)
	}
	p.Comparable = new(false)
	r, err = p.compare(1000)
	if err != nil || r.HealthMargin != nil {
		t.Fatal(r, err)
	}
}
