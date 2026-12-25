package main

import (
	"fmt"
	"slices"
)

type Evidence struct {
	Status string
	Passed []string
}

func CheckLifecycle(e Evidence) error {
	if e.Status != "PASSED" {
		return fmt.Errorf("lifecycle status: %s", e.Status)
	}
	for _, k := range []string{"INSTALL-STOPPED", "REPEAT", "RESUME", "MANAGE", "MIGRATE", "UPGRADE-CONFIG", "SHARED-BLOCK", "UNINSTALL-ACCOUNT"} {
		if !slices.Contains(e.Passed, k) {
			return fmt.Errorf("missing lifecycle result: %s", k)
		}
	}
	return nil
}
