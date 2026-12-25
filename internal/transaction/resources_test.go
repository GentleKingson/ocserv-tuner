package transaction

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func fixtureFile(t *testing.T, p, v string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(v), 0600); e != nil {
		t.Fatal(e)
	}
}

func TestSeparateRuntime(t *testing.T) {
	root := t.TempDir()
	kernel := filepath.Join(root, "proc/sys/net/core/rmem_max")
	conf := filepath.Join(root, "etc/sysctl.d/90-ocserv-tuner.conf")
	old := "# managed by ocserv-tuner\nnet.core.rmem_max = 8388608\n"
	fixtureFile(t, kernel, "4194304")
	fixtureFile(t, conf, old)
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4194304", Target: "16777216"}
	a := Adapter{Root: root}
	ctx := t.Context()
	trial, e := a.Prepare(ctx, op, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Execute(ctx, trial, Trial); e != nil {
		t.Fatal(e)
	}
	if b, e := os.ReadFile(conf); e != nil || string(b) != old {
		t.Fatal(string(b), e)
	}
	commit, e := a.Prepare(ctx, op, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Execute(ctx, commit, Persist); e != nil {
		t.Fatal(e)
	}
	if b, e := os.ReadFile(conf); e != nil || !strings.Contains(string(b), op.Target) {
		t.Fatal(string(b), e)
	}
	for _, en := range []Entry{commit, trial} {
		if e = a.Execute(ctx, en, Undo); e != nil {
			t.Fatal(e)
		}
	}
	for p, want := range map[string]string{kernel: "4194304", conf: old} {
		b, e := os.ReadFile(p)
		if e != nil || strings.TrimSpace(string(b)) != strings.TrimSpace(want) {
			t.Fatal(string(b), e)
		}
	}
	fixtureFile(t, filepath.Join(root, "etc/sysctl.d/99-custom.conf"), "net.core.rmem_max=1")
	if _, e = network.ResolveSysctl(root, op.Key); e == nil {
		t.Fatal("shadowed")
	}
	restarted := false
	a.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		restarted = true
		return nil, nil
	}
	if _, e = a.Prepare(ctx, tuning.Operation{Kind: "systemd", Key: "LimitNOFILE", Target: "1024"}, false); e == nil || restarted {
		t.Fatal("restart")
	}
}

func TestMultiFieldVerify(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "etc/ocserv.conf")
	fixtureFile(t, path, "dpd = 90\nmobile-dpd = 600\n")
	a := Adapter{Root: root, Run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil }}
	var all []Entry
	for _, op := range []tuning.Operation{{Kind: "ocserv", Key: "dpd", Before: "90", Target: "30"}, {Kind: "ocserv", Key: "mobile-dpd", Before: "600", Target: "300"}} {
		op.Scope = tuning.ScopeKey{Service: "ocserv.service", Config: "/etc/ocserv.conf"}
		en, e := a.Prepare(t.Context(), op, false)
		if e != nil {
			t.Fatal(e)
		}
		if e = a.Execute(t.Context(), en, Trial); e != nil {
			t.Fatal(e)
		}
		all = append(all, en)
	}
	for _, en := range all {
		if e := a.Execute(t.Context(), en, Verify); e != nil {
			t.Fatal(e)
		}
	}
}

func TestHistoricalDefinition(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "etc/sysctl.d/90-ocserv-tuner.conf")
	fixtureFile(t, path, "# managed by ocserv-tuner\nnet.core.rmem_max = 16777216\n")
	fixtureFile(t, filepath.Join(root, "proc/sys/net/core/rmem_max"), "4194304")
	s := testStore(t)
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4194304", Target: "16777216"}
	a := Adapter{Root: root}
	if e := s.SaveSnapshot(Snapshot{ID: "snap-old", Operations: []tuning.Operation{op}, Images: map[string]FileImage{op.Identity(): {Exists: true, Data: []byte("# managed by ocserv-tuner\nnet.core.rmem_max = 8388608\n")}}}); e != nil {
		t.Fatal(e)
	}
	op.Before, op.Target = op.Target, op.Before
	op.Restore = "snap-old"
	en, e := a.Prepare(t.Context(), op, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.historical(&en); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(en.Next), "8388608") {
		t.Fatal(string(en.Next))
	}
}

func TestQueueExternalEdit(t *testing.T) {
	writes := 0
	a := Adapter{Run: func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
		if cmd == "ip" {
			return []byte(`[{"ifname":"eth0","ifindex":2,"address":"aa"}]`), nil
		}
		if args[0] == "qdisc" {
			writes++
			return nil, nil
		}
		if args[1] == "-d" {
			return []byte(`[{"root":true,"kind":"fq","options":{"limit":42}}]`), nil
		}
		return []byte("[]"), nil
	}}
	q := network.QueueImage{Index: 2, Device: "eth0", Identity: "aa", Kind: "fq_codel", Options: map[string]uint64{"limit": 100}, Classes: []byte("[]"), Filters: []byte("[]"), Ingress: []byte("[]")}
	target := q
	target.Kind = "fq"
	target.Options = map[string]uint64{}
	en := Entry{Queue: &q, Desired: &target, Operation: tuning.Operation{Kind: "qdisc"}}
	if e := a.Execute(t.Context(), en, Undo); e == nil || writes != 0 {
		t.Fatal(e, writes)
	}
}

func TestTrialPersistentDrift(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "etc/sysctl.d/90-ocserv-tuner.conf")
	fixtureFile(t, path, "# managed by ocserv-tuner\nnet.core.rmem_max = 8388608\n")
	fixtureFile(t, filepath.Join(root, "proc/sys/net/core/rmem_max"), "4194304")
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4194304", Target: "16777216"}
	a := Adapter{Root: root}
	en, e := a.Prepare(t.Context(), op, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Execute(t.Context(), en, Trial); e != nil {
		t.Fatal(e)
	}
	fixtureFile(t, path, "# managed by ocserv-tuner\nnet.core.rmem_max = 123456\n")
	if e = a.Execute(t.Context(), en, Verify); e == nil {
		t.Fatal("external edit hidden")
	}
}

func TestHistoricalLinkSwitch(t *testing.T) {
	s := testStore(t)
	op := tuning.Operation{Kind: "ocserv", Key: "dpd", Restore: "snap-old"}
	if e := s.SaveSnapshot(Snapshot{ID: "snap-old", Images: map[string]FileImage{op.Identity(): {Path: "/old"}}}); e != nil {
		t.Fatal(e)
	}
	if e := s.historical(&Entry{Operation: op, Image: &FileImage{Path: "/new"}}); e == nil {
		t.Fatal("link drift")
	}
}

func TestDiskTransactionRestore(t *testing.T) {
	root := t.TempDir()
	conf := filepath.Join(root, "etc/sysctl.d/90-ocserv-tuner.conf")
	kernel := filepath.Join(root, "proc/sys/net/core/rmem_max")
	header := "# managed by ocserv-tuner\nnet.core.rmem_max = "
	fixtureFile(t, conf, header+"8388608\n")
	fixtureFile(t, kernel, "4194304")
	s := testStore(t)
	a := Adapter{Root: root}
	s.Runtime = fakeRuntime(kernel)
	s.Runtime.Prepare = a.Prepare
	s.Runtime.Execute = a.Execute
	p := trialPlan()
	op := tuning.Operation{Kind: "sysctl", Key: "net.core.rmem_max", Before: "4194304", Target: "16777216", Activation: "runtime", Risk: "high"}
	p.Operations = []tuning.Operation{op}
	p.Digest = p.Hash()
	opts := Options{Authorized: true, AlternateAccess: true}
	id, e := s.Apply(t.Context(), p, opts)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Confirm(t.Context(), id); e != nil {
		t.Fatal(e)
	}
	op.Restore = string(id)
	op.Before, op.Target = op.Target, op.Before
	p.Operations = []tuning.Operation{op}
	p.Digest = p.Hash()
	id, e = s.Apply(t.Context(), p, opts)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Confirm(t.Context(), id); e != nil {
		t.Fatal(e)
	}
	for path, want := range map[string]string{conf: header + "8388608\n", kernel: "4194304\n"} {
		b, e := os.ReadFile(path)
		if e != nil || string(b) != want {
			t.Fatal(string(b), e)
		}
	}
}
