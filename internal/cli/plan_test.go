package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func TestPreviewParity(t *testing.T) {
	var digest string
	for _, args := range [][]string{{"plan"}, {"apply", "--dry-run"}} {
		var out, err bytes.Buffer
		code := Run(context.Background(), append(args, "--json", "--bandwidth", "500Mbps", "--upload", "100Mbps", "--exclude", "mtu", "--replay", "../system/testdata/limited.json"), nil, &out, &err)
		var env struct{ Data tuning.Plan }
		if code != 0 || json.Unmarshal(out.Bytes(), &env) != nil || env.Data.Intent.Upload != 100000000 || env.Data.Intent.Download != 500000000 || env.Data.Digest == "" || digest != "" && digest != env.Data.Digest || len(env.Data.Operations) != 0 {
			t.Fatal(code, out.String(), err.String())
		}
		digest = env.Data.Digest
	}
	var b bytes.Buffer
	if code := Run(context.Background(), []string{"plan", "--set", "auth=x"}, nil, &b, &b); code != 2 {
		t.Fatal(code)
	}
}

func TestCustomMenuPlan(t *testing.T) {
	var in, out bytes.Buffer
	in.WriteString("6\nocserv\ndpd=30\n")
	cmd, choice, e := menu(&in, &out, true)
	if e != nil || cmd != "plan" || choice != "ocserv:dpd=30" {
		t.Fatal(cmd, choice, e)
	}
}

func TestTrialReplay(t *testing.T) {
	p, e := Preview(t.Context(), []string{"--replay", "../system/testdata/tuning.json", "--mode", "stability", "--set", "dpd=30"})
	if e != nil || len(p.Operations) != 1 || p.Operations[0].Before != "90" || p.Operations[0].Target != "30" {
		t.Fatal(p.Operations, e)
	}
}

func TestFQAutoPreview(t *testing.T) {
	p, e := Preview(t.Context(), []string{"--replay", "../system/testdata/tuning.json", "--module", "queue", "--set", "qdisc=fq-auto", "--baseline", "bench-a", "--reports", t.TempDir()})
	if e != nil || len(p.Operations) != 0 {
		t.Fatal(p, e)
	}
}

func TestFQAutoTrustedReport(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tmp, "reports")
	c := benchmark.Comparison{ID: "bench-new", Before: benchmark.Summary{Tunnel: &benchmark.TunnelPath{Identity: "abc"}}}
	if e := SaveBenchmark(root, c); e != nil {
		t.Fatal(e)
	}
	s, e := readBaseline(root, c.ID)
	if e != nil || s.Tunnel == nil || s.Tunnel.Identity != "abc" {
		t.Fatal(s, e)
	}
	link := filepath.Join(root, "bench-link")
	if e = os.Symlink(filepath.Join(root, c.ID), link); e != nil {
		t.Fatal(e)
	}
	if _, e = readBaseline(root, "bench-link"); e == nil {
		t.Fatal("symlink allowed")
	}
	if e = os.Chmod(filepath.Join(root, c.ID, "comparison.json"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = readBaseline(root, c.ID); e == nil {
		t.Fatal("non-private file allowed")
	}
}

func TestFQAutoMatchedRound(t *testing.T) {
	one := uint64(1)
	q := network.QueueImage{Device: "vpns0", Index: 9, Identity: "boot/net/99", Tunnel: true}
	tunnel := &benchmark.TunnelPath{Device: q.Device, Index: q.Index, Identity: q.Identity, Source: "10.78.0.1", Peer: "10.78.0.2", Collected: time.Now()}
	first := benchmark.Sample{Status: "complete", Duration: 4 * time.Second, BPS: 36000000, RTT: benchmark.Latency{Count: 20, P50: 80}, Loaded: benchmark.Latency{Count: 14, P50: 140}, Round: benchmark.Round{Number: 1, Flows: 4, Direction: "download", Device: "tun0", Target: tunnel.Source, Duration: time.Minute, Path: "B", Outer: "DTLS"}, Client: benchmark.Resources{UDPOverflows: &one}}
	second := first
	second.Round.Number = 2
	second.Client.UDPOverflows = nil
	second.Server.Retrans = &one
	s := benchmark.Summary{Complete: true, Engine: "native", Tunnel: tunnel, Outer: "DTLS", Path: "B", Samples: []benchmark.Sample{first, second}}
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "ip" || strings.Join(args, " ") != "-j route get 10.78.0.2 from 10.78.0.1" {
			t.Fatal(name, args)
		}
		return []byte(`[{"dev":"vpns0"}]`), nil
	}
	if b := downloadEvidence(t.Context(), run, s, q, 4); b.Pressure || b.RTT != 80*time.Millisecond || !b.PersistentPressure() || b.LoadedMS != 60 {
		t.Fatal(b)
	}
	s.Samples[1].Client.UDPOverflows = &one
	if b := downloadEvidence(t.Context(), run, s, q, 4); !b.Pressure {
		t.Fatal(b)
	}
	if b := downloadEvidence(t.Context(), run, s, q, 1); b.Pressure {
		t.Fatal(b)
	}
	s.Samples[1].Server.Retrans = nil
	s.Samples[1].Loaded.P50 = 82
	s.Samples[0].Server.Retrans = &one
	if b := downloadEvidence(t.Context(), run, s, q, 4); b.Pressure || b.PersistentPressure() {
		t.Fatal("older round overrode clean final round")
	}
	out, retrans := uint64(1000), uint64(5)
	for i := range s.Samples {
		s.Samples[i].Sustained = true
		s.Samples[i].Client.UDPOverflows = nil
		s.Samples[i].Server = benchmark.Resources{TCPOut: &out, Retrans: &retrans}
	}
	if b := downloadEvidence(t.Context(), run, s, q, 4); b.RetransRounds != 2 || b.Pressure {
		t.Fatal(b)
	}
	clean := s.Samples[1]
	clean.Round.Number, clean.Server.Retrans = 3, &one
	s.Samples = append([]benchmark.Sample{clean}, s.Samples...)
	if b := downloadEvidence(t.Context(), run, s, q, 4); b.RetransRounds != 0 {
		t.Fatal("clean final round must supersede earlier retransmissions")
	}
	s.Tunnel = nil
	if b := downloadEvidence(t.Context(), run, s, q, 4); b.Pressure {
		t.Fatal(b)
	}
}
