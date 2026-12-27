package installer

import (
	"runtime"
	"slices"
	"testing"
)

func TestOfflineNoFetch(t *testing.T) {
	r := Request{Offline: true, File: "/cache/pkg.deb", Artifact: Artifact{Version: "1.2.3"}}
	for _, sim := range []bool{true, false} {
		args := aptArgs(r, sim)
		if !slices.Contains(args, "--no-download") || !slices.Contains(args, "--no-remove") {
			t.Fatal(args)
		}
	}
	if _, e := parsePlan(r, "Remv libc6 [1]"); e == nil {
		t.Fatal("removal")
	}
	p, e := parsePlan(r, "Inst libabc (1 Debian:stable [amd64])\nInst ocserv (1.2.3 local [amd64])")
	if e == nil || len(p.Missing) != 1 || p.Missing[0] != "libabc" {
		t.Fatal(p, e)
	}
	r.Offline = false
	if _, e = parsePlan(r, "Inst ocserv:"+runtime.GOARCH+" (1.2.3 local ["+runtime.GOARCH+"])"); e != nil {
		t.Fatal(e)
	}
	if _, e = parsePlan(r, "Inst ocserv (1.2.4 local [amd64])"); e == nil {
		t.Fatal("wrong version")
	}
}
