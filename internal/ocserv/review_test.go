package ocserv

import "testing"

func TestExcludeRecovery(t *testing.T) {
	v, e := Discover(t.Context(), Options{Root: t.TempDir(), Units: []Unit{{Service: "ocserv-tuner-recovery.service"}, {Service: "ocserv.service"}, {Service: "ocserv-tuner-custom.service"}}})
	if e != nil || len(v) != 2 {
		t.Fatal(len(v), e)
	}
}
