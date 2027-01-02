package cli

import (
	"bytes"
	"context"
	"encoding/json"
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
