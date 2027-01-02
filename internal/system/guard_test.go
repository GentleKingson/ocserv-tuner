package system

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDisarm(t *testing.T) {
	const missing = "LoadState=not-found\nActiveState=inactive"
	for _, tc := range []struct {
		name       string
		stop, show int
		state      string
		ok         bool
	}{
		{"stopped", 0, 1, "", true},
		{"unloaded", 5, 0, missing, true},
		{"denied", 1, 0, missing, false},
		{"bus failure", 5, 1, missing, false},
		{"active", 5, 0, "LoadState=not-found\nActiveState=active", false},
		{"loaded", 5, 0, "LoadState=loaded\nActiveState=inactive", false},
		{"incomplete", 5, 0, "LoadState=not-found", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  'stop ocserv-tuner-rollback-tx-new-3.timer') exit %d ;;
  'show -p LoadState -p ActiveState ocserv-tuner-rollback-tx-new-3.timer') echo '%s'; exit %d ;;
  *) exit 99 ;;
esac
`, tc.stop, tc.state, tc.show)
			if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			err := Disarm(t.Context(), "tx-new", 3)
			var exit *exec.ExitError
			if (err == nil) != tc.ok || err != nil && (!errors.As(err, &exit) || exit.ExitCode() != tc.stop) {
				t.Fatal(err)
			}
			if tc.show != 0 && tc.stop != 0 && !strings.Contains(err.Error(), "systemctl show") {
				t.Fatal("lost manager query failure", err)
			}
		})
	}
}

func TestTimerReplacement(t *testing.T) {
	var calls []string
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name == "systemd-run" {
			return nil, errors.New("failed")
		}
		return []byte("active"), nil
	}
	if arm(t.Context(), run, "tx-new", 2, time.Minute) == nil || strings.Contains(strings.Join(calls, " "), "stop") {
		t.Fatal(calls)
	}
	if StablePath("/tmp/tuner") || CheckOrder("ocserv.service", "local-fs.target ocserv.service") == nil {
		t.Fatal("unsafe")
	}
	n := len(calls)
	if arm(t.Context(), run, "../unsafe", 1, time.Minute) == nil || len(calls) != n {
		t.Fatal(calls)
	}
}
func TestStartupGuard(t *testing.T) {
	if StartupGuard("ocserv.service", "After=ocserv-tuner-recovery.service") == nil {
		t.Fatal("After alone is not protection")
	}
	if StartupGuard("ocserv.service", "argv[]=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service ; ignore_errors=no") != nil {
		t.Fatal("guard")
	}
}
