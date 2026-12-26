package installer

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestPreviousIdentity(t *testing.T) {
	inv := Inventory{Installed: "B", Channel: "local"}
	rec := Record{"A", "local", "hash", "cache"}
	if rec.matches(inv) {
		t.Fatal("stale cache")
	}
	rec.Version = "B"
	history := previousInstall{Inventory: inv, UpgradedTo: "C"}
	if history.canRestore(rec, "D") || !history.canRestore(rec, "C") {
		t.Fatal("restore across external upgrade")
	}
	if !rec.matches(inv) {
		t.Fatal("matching cache rejected")
	}
}
func TestUpgradeHealth(t *testing.T) {
	if !restartPending(Inventory{Affected: []Instance{{}}}, false) {
		t.Fatal("inactive")
	}
	run := func(context.Context, string, ...string) ([]byte, error) { return []byte("inactive"), nil }
	if _, e := listeners(t.Context(), run); e == nil {
		t.Fatal("stopped service")
	}
	failure := errors.New("invalid config")
	if e := precheck(t.Context(), PackagePlan{}, func(context.Context, string, ...string) ([]byte, error) { return nil, failure }); !errors.Is(e, failure) {
		t.Fatal(e)
	}
}
func TestInterruptedActivation(t *testing.T) {
	root := t.TempDir()
	path := root + "/draft.json"
	config := root + "/config"
	d := Draft{Config: config, Version: "1", Schema: 1, Step: 8, Digest: checksum([]byte("before")), Candidate: checksum([]byte("after")), NeedStart: true}
	if e := writeJSON(path, d); e != nil {
		t.Fatal(e)
	}
	for _, v := range []string{"before", "after", "edited"} {
		if e := os.WriteFile(config, []byte(v), 0600); e != nil {
			t.Fatal(e)
		}
		got, e := Resume(t.Context(), path)
		if (e != nil) != (v == "edited") || got.Applied != (v == "after") {
			t.Fatal(v, e, got)
		}
	}
}
func TestGuardAndRestart(t *testing.T) {
	guard := "[Unit]\nAfter=ocserv-tuner-recovery.service\n\n[Service]\nExecStartPre=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service\n"
	if !ownedGuard(guard) || ownedGuard(guard+"Environment=custom") {
		t.Fatal("guard ownership")
	}
	for _, allow := range []bool{false, true} {
		a, o := restoreOptions(allow)
		if a.AllowRestart != allow || o.AllowRestart != allow {
			t.Fatal(allow)
		}
	}
}
func TestSeparateCA(t *testing.T) {
	d := Draft{CA: "/private", ServerCA: "/server", Auth: "certificate", Pool: "10.1.0.0/24", MTU: 1400, Routes: "default", DNS: "1.1.1.1"}
	b, e := render(nil, d)
	if e != nil || !strings.Contains(string(b), "ca-cert = /private") || d.serverRoots() != "/server" {
		t.Fatal(string(b), e)
	}
	d.ServerCA = ""
	if d.serverRoots() != "" {
		t.Fatal("use system roots")
	}
}
func TestStageDependencies(t *testing.T) {
	p := PackagePlan{Request: Request{File: "/cache/target.deb"}, Changes: []string{"Inst libcjose0 (1 local)", "Inst ocserv (2 local)"}}
	var calls int
	e := stageDependencies(t.Context(), p, t.TempDir(), func(_ context.Context, r Request, dir string) error {
		calls++
		if !r.DownloadOnly || r.File != p.Request.File || dir == "" {
			t.Fatal(r, dir)
		}
		return os.WriteFile(dir+"/libcjose0.deb", nil, 0600)
	}, func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls++
		if name != "dpkg-deb" || args[0] != "-x" || !strings.HasSuffix(args[1], "libcjose0.deb") {
			t.Fatal(name, args)
		}
		return nil, nil
	})
	if e != nil || calls != 2 {
		t.Fatal(e, calls)
	}
}
