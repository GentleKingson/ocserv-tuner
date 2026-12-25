package system

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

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
