package transaction

import (
	"context"
	"errors"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
	"os"
	"path/filepath"
	"testing"
)

func TestReviewJournal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "value")
	fixtureFile(t, path, "90")
	s, e := Open(filepath.Join(dir, "store"))
	if e != nil {
		t.Fatal(e)
	}
	s.Runtime = fakeRuntime(path)
	id, e := s.Apply(t.Context(), trialPlan(), Options{Authorized: true, AlternateAccess: true})
	if e != nil {
		t.Fatal(e)
	}
	rows, e := s.Entries(id)
	if e != nil {
		t.Fatal(e)
	}
	if e = save(filepath.Join(s.dir(id), "required.json"), len(rows)+1); e != nil {
		t.Fatal(e)
	}
	e = s.Recover(t.Context(), id)
	got, _ := os.ReadFile(path)
	if !errors.Is(e, ErrIntegrity) || string(got) != "90" {
		t.Fatalf("recover=%v got=%s want=90", e, got)
	}
}
func TestReviewRemoval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unit.conf")
	fixtureFile(t, path, "[Service]\nLimitNOFILE=2048\n")
	img, e := Capture(path)
	if e != nil {
		t.Fatal(e)
	}
	var calls []string
	a := Adapter{Run: func(_ context.Context, n string, args ...string) ([]byte, error) {
		calls = append(calls, n+" "+args[0])
		return nil, nil
	}}
	entry := Entry{Path: path, Remove: true, Image: &img, Operation: tuning.Operation{Kind: "systemd", Key: "LimitNOFILE", Target: "1024"}}
	if e = a.Execute(t.Context(), entry, Trial); e != nil {
		t.Fatal(e)
	}
	if e = a.Execute(t.Context(), entry, Verify); e == nil || len(calls) != 3 || calls[0] != "systemctl daemon-reload" || calls[1] != "systemctl restart" || calls[2] != "systemctl show" {
		t.Fatal("success without reload, restart or readback")
	}
}

func TestReviewUndoHealth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "value")
	fixtureFile(t, path, "90")
	s, e := Open(filepath.Join(dir, "store"))
	if e != nil {
		t.Fatal(e)
	}
	s.Runtime = fakeRuntime(path)
	id, e := s.Apply(t.Context(), trialPlan(), Options{Authorized: true, AlternateAccess: true})
	if e != nil {
		t.Fatal(e)
	}
	s.Runtime.Check = func(context.Context, tuning.Plan) (Health, error) {
		return Health{Checks: map[string]bool{"service": false}}, nil
	}
	if e = s.Recover(t.Context(), id); e == nil {
		r, _ := s.Status(id)
		t.Fatal("unhealthy service after undo", r.State)
	}
}
func TestReviewDPDZero(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "value")
	fixtureFile(t, path, "dpd = 0\n")
	s, e := Open(filepath.Join(dir, "store"))
	if e != nil {
		t.Fatal(e)
	}
	s.Runtime = fakeRuntime(path)
	a := Adapter{Run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil }}
	s.Runtime.Prepare = a.Prepare
	s.Runtime.Execute = a.Execute
	s.Runtime.Check = func(context.Context, tuning.Plan) (Health, error) {
		return Health{Checks: map[string]bool{"service": true, "listeners": true, "routes": true, "readback": true}}, nil
	}
	p := trialPlan()
	p.Operations[0].Scope.Service = "ocserv.service"
	p.Operations[0].Before = "0"
	p.Operations[0].Scope.Config = path
	p.Operations[0].Scope.Host = boot()
	p.Digest = p.Hash()
	opts := Options{Authorized: true, AlternateAccess: true}
	id, e := s.Apply(t.Context(), p, opts)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Confirm(t.Context(), id); e != nil {
		t.Fatal(e)
	}

	plan, e := s.RestorePlan(t.Context(), id, false)
	if e != nil {
		t.Fatal(e)
	}
	id, e = s.Apply(t.Context(), plan, opts)
	if e == nil {
		e = s.Confirm(t.Context(), id)
	}
	if e != nil {
		t.Fatal("restore rejected", e)
	}
	if v, e := Current(t.Context(), plan.Operations[0]); e != nil || v != "0" {
		t.Fatal(v, e)
	}
}
func TestReviewPersistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sysctl.conf")
	op := tuning.Operation{Key: "net.core.rmem_max", Kind: "sysctl", Target: "16777216", Before: "4194304"}
	fixtureFile(t, path, op.Key+" = 8388608\n")
	img, e := Capture(path)
	if e != nil {
		t.Fatal(e)
	}
	fixtureFile(t, path, op.Key+" = 16777216\n")
	if same, e := persistentMatch(img, op, true); same || e != nil {
		t.Fatal(same, e)
	}
	img.Data = nil
	img.Exists = false
	fixtureFile(t, path, op.Key+" = 16777216\n"+op.Key+" = 8388608\n")
	if same, e := persistentMatch(img, op, false); same || !errors.Is(e, ErrDrift) {
		t.Fatal(same, e)
	}
}
