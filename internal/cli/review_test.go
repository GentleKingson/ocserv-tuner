package cli

import (
	"bytes"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewRedact(t *testing.T) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	var out, err bytes.Buffer
	addr := l.Addr().String()
	rc := Run(t.Context(), []string{"diagnose", "--quick", "--deep", "--target", addr, "--yes", "--redact", "--json"}, nil, &out, &err)
	if rc != 0 {
		t.Fatal(rc, err.String())
	}
	if strings.Contains(out.String(), addr) {
		t.Fatal("unredacted target")
	}
}
func TestDFBudget(t *testing.T) {
	if dfSize(1400, false) != 1372 || dfSize(1400, true) != 1352 || dfSize(1500, true) != 1452 || dfSize(0, true) != 0 {
		t.Fatal("payload exceeds link MTU")
	}
}
func TestReviewRate(t *testing.T) {
	d := t.TempDir()
	log := filepath.Join(d, "args")
	tool := "#!/bin/sh\nif [ \"$1\" = --help ]; then echo '--bytes --json --reverse --length --bitrate'; exit; fi\necho \"$@\" > " + log + "\necho '{\"end\":{\"sum_received\":{\"bytes\":1024,\"seconds\":1}}}'\n"
	if e := os.WriteFile(filepath.Join(d, "iperf3"), []byte(tool), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))
	env, e := Benchmark(t.Context(), []string{"--target", "127.0.0.1:55555", "--rate", "1000000", "--engine", "iperf3", "--direction", "upload", "--yes"})
	if e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(log)
	if e != nil {
		t.Fatal(e, env)
	}
	if !strings.Contains(string(b), "1000000") {
		t.Fatal(string(b))
	}
}
func TestDeepPathRules(t *testing.T) {
	var out, errs bytes.Buffer
	code := Run(t.Context(), []string{"diagnose", "--quick", "--deep", "--target", "127.0.0.1:443", "--interface", "absent", "--yes", "--module", "client", "--fail-on", "high", "--json"}, nil, &out, &errs)
	if code != Unhealthy || !strings.Contains(out.String(), "CLI-001") {
		t.Fatal(code, errs.String())
	}
}
func TestBenchmarkShowRedacted(t *testing.T) {
	dir := t.TempDir()
	c := benchmark.Comparison{ID: "bench-example", Before: benchmark.Summary{Target: "private-host", Samples: []benchmark.Sample{{Round: benchmark.Round{Target: "private-host"}}}}}
	if e := SaveBenchmark(dir, c); e != nil {
		t.Fatal(e)
	}
	for _, f := range []string{"text", "json"} {
		var out, errs bytes.Buffer
		code := Run(t.Context(), []string{"benchmark", "show", "--reports", dir, "--redact", "--format", f, c.ID}, nil, &out, &errs)
		if code != OK || strings.Contains(out.String(), "private-host") {
			t.Fatal(code, errs.String())
		}
	}
}

func TestDownloadEvidenceMarkdown(t *testing.T) {
	sample := benchmark.Sample{Round: benchmark.Round{Direction: "download", Number: 2, Flows: 4}, Status: "complete", Client: benchmark.Resources{UDPOverflows: new(uint64(3))}, Server: benchmark.Resources{Timeouts: new(uint64(1))}}
	output := markdown(benchmark.Comparison{Before: benchmark.Summary{Samples: []benchmark.Sample{sample}}})
	for _, part := range []string{"network namespace", "RcvbufErrors", "TCPTimeouts", "| Before | 2 | 4 | 3 | unknown | 1 | yes |"} {
		if !strings.Contains(output, part) {
			t.Fatal(output)
		}
	}
}

func TestShortAndSustainedMarkdown(t *testing.T) {
	r := benchmark.Round{Direction: "download", Flows: 4, Number: 1}
	c := benchmark.Comparison{Before: benchmark.Summary{Samples: []benchmark.Sample{{Round: r, Short: true, Bytes: 500}}}, After: benchmark.Summary{Samples: []benchmark.Sample{{Round: r, Sustained: true, WindowBytes: 400, Bytes: 700}}}}
	output := markdown(c)
	for _, want := range []string{"short", "sustained", "400", "700"} {
		if !strings.Contains(output, want) {
			t.Fatal(output)
		}
	}
}
