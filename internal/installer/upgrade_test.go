package installer

import (
	"testing"
)

func TestPackageRecovery(t *testing.T) {
	inv := Inventory{Installed: "1", Affected: []Instance{{Service: "ocserv.service"}, {Service: "ocserv@oidc.service"}}}
	if _, e := PlanUpgrade(t.Context(), Request{}, inv); e == nil {
		t.Fatal("shared package")
	}
	if RecoverPackage(t.Context(), UpgradePlan{ConfigurationRecoverable: true}) == nil {
		t.Fatal("untrusted downgrade")
	}
	if e := compatible([]byte("auth = oidc[config=/etc/oidc]\n"), "deb12"); e == nil {
		t.Fatal("oidc loss")
	}
}

func TestRecoveryBeforeMutation(t *testing.T) {
	if recoveryCheck(t.Context(), Record{}, "/nowhere") == nil {
		t.Fatal("unchecked package")
	}
	if !restartPending(Inventory{Running: "1.6.0", Installed: "1.6.0-2~deb13", Affected: []Instance{{Active: true}}}, false) {
		t.Fatal("old executable mapped")
	}
}
