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
