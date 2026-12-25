package installer

import (
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"testing"
)

func TestRunningVersion(t *testing.T) {
	x := system.Instance{Installed: "1.6.1-1~deb13", Running: "1.6.0", Active: true, Service: "ocserv.service"}
	inv, e := Inspect(t.Context(), []system.Instance{x, {Service: "ocserv@work.service"}, {Service: "ocserv-tuner-recovery.service"}})
	if e != nil || inv.Running != "1.6.0" || inv.Source == "verified" || len(inv.Affected) != 2 {
		t.Fatal(inv, e)
	}
	inv, e = Inspect(t.Context(), []system.Instance{{Config: "/opt/ocserv.conf"}})
	if e != nil || inv.Source != "unknown" || inv.Mode != "observe" {
		t.Fatal(inv)
	}
}

func TestUnloadedDefault(t *testing.T) {
	i, e := Inspect(t.Context(), []system.Instance{{Service: "ocserv-other.service", Installed: "1.3", Active: true, Config: Config}})
	if e != nil || len(i.Affected) != 2 {
		t.Fatal(i, e)
	}
}
