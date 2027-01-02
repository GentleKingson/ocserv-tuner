package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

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

func TestRecommendedReplay(t *testing.T) {
	p, e := Preview(t.Context(), []string{"--replay", "../system/testdata/tuning.json", "--mode", "stability", "--recommended"})
	if e != nil {
		t.Fatal(e)
	}
	ops := map[string]string{}
	for _, op := range p.Operations {
		ops[op.Key] = op.Target
	}
	if ops["dpd"] != "30" || ops["mobile-dpd"] != "300" || ops["try-mtu-discovery"] != "true" {
		t.Fatalf("expected server ocserv recommendations to promote, got %v", ops)
	}
}

func TestDedicatedHostFlag(t *testing.T) {
	replay := filepath.Join(t.TempDir(), "host.json")
	raw := `{
  "schema_version": 1,
  "boot_id": "lab",
  "start": "2026-12-26T10:00:00Z",
  "end": "2026-12-26T10:00:20Z",
  "host": {
    "os": "Debian 13",
    "arch": "amd64",
    "headroom_bytes": {"status":"valid","source":"fixture","value":268435456,"observed_at":"2026-12-26T10:00:20Z","samples":1},
    "virtualization": {"status":"unknown"},
    "effective_cpus": {"status":"valid","source":"fixture","value":2,"observed_at":"2026-12-26T10:00:20Z","samples":1}
  },
  "instances": [{
    "service": "ocserv.service",
    "config": "/etc/ocserv/ocserv.conf",
    "active": true,
    "settings": {"dpd": "90", "mobile-dpd": "1800", "switch-to-tcp-timeout": "25", "try-mtu-discovery": "true"}
  }],
  "parameters": {
    "net.ipv4.tcp_congestion_control": {"status":"valid","source":"fixture","value":"cubic","observed_at":"2026-12-26T10:00:20Z","samples":1}
  },
  "gauges": {
    "cpu_safe": {"status":"valid","source":"fixture","value":1,"observed_at":"2026-12-26T10:00:20Z","samples":1},
    "memory_safe": {"status":"valid","source":"fixture","value":1,"observed_at":"2026-12-26T10:00:20Z","samples":1},
    "bbr_supported": {"status":"valid","source":"fixture","value":1,"observed_at":"2026-12-26T10:00:20Z","samples":1}
  }
}`
	if err := os.WriteFile(replay, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	without, err := Preview(t.Context(), []string{"--replay", replay, "--mode", "balanced", "--recommended"})
	if err != nil {
		t.Fatal(err)
	}
	if len(without.Operations) != 0 {
		t.Fatalf("expected no sysctl operations without --dedicated-host, got %+v", without.Operations)
	}
	var blockedReason string
	for _, d := range without.Decisions {
		if d.Key == "net.ipv4.tcp_congestion_control" {
			blockedReason = d.Reason
		}
	}
	if blockedReason != "requires --dedicated-host or dedicated_host policy" {
		t.Fatalf("unexpected non-dedicated reason %q", blockedReason)
	}

	withFlag, err := Preview(t.Context(), []string{"--replay", replay, "--mode", "balanced", "--dedicated-host", "--recommended"})
	if err != nil {
		t.Fatal(err)
	}
	if !withFlag.Intent.Dedicated || len(withFlag.Operations) != 1 || withFlag.Operations[0].Key != "net.ipv4.tcp_congestion_control" || withFlag.Operations[0].Target != "bbr" {
		t.Fatalf("expected --dedicated-host to promote BBR, got dedicated=%v ops=%+v", withFlag.Intent.Dedicated, withFlag.Operations)
	}
}

func TestMaintenanceCLI(t *testing.T) {
	code, out, err := invoke(t, "uninstall", "--dry-run", "--json")
	if code != OK || !json.Valid([]byte(out)) || err != "" {
		t.Fatalf("uninstall dry-run failed: code=%d out=%q err=%q", code, out, err)
	}
	// Leading common flags must be preserved when dispatching to maintenance commands.
	code, out, err = invoke(t, "--json", "uninstall", "--dry-run")
	if code != OK || !json.Valid([]byte(out)) || err != "" {
		t.Fatalf("leading --json uninstall failed: code=%d out=%q err=%q", code, out, err)
	}
	if code, out, _ := invoke(t, "--lang", "zh-CN", "update", "--help"); code != OK || !bytes.Contains([]byte(out), []byte("用法")) {
		t.Fatalf("leading --lang update help failed: code=%d out=%q", code, out)
	}
	if code, out, _ := invoke(t, "update", "--help", "--lang", "zh-CN"); code != OK || out == "" {
		t.Fatalf("update help failed: code=%d out=%q", code, out)
	}
	if code, _, _ := invoke(t, "benchmark"); code != Invalid {
		t.Fatalf("removed command benchmark returned %d", code)
	}
	if code, _, _ := invoke(t, "autotune"); code != Invalid {
		t.Fatalf("removed command autotune returned %d", code)
	}
	if code, _, _ := invoke(t, "install"); code != Invalid {
		t.Fatalf("removed command install returned %d", code)
	}
}
