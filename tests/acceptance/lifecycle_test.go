package main

import "testing"

func TestLifecycleEvidence(t *testing.T) {
	e := Evidence{Status: "PASSED", Passed: []string{"INSTALL-STOPPED", "REPEAT", "RESUME", "MANAGE", "MIGRATE", "UPGRADE-CONFIG", "SHARED-BLOCK", "UNINSTALL-ACCOUNT"}}
	if err := CheckLifecycle(e); err != nil {
		t.Fatal(err)
	}
	for i := range e.Passed {
		old := e.Passed[i]
		e.Passed[i] = ""
		if CheckLifecycle(e) == nil {
			t.Fatal(old)
		}
		e.Passed[i] = old
	}
	e.Status = "INFRA_ERROR"
	if CheckLifecycle(e) == nil {
		t.Fatal("infra")
	}
}
