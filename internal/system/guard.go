package system

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

const Binary = "/usr/local/sbin/ocserv-tuner"
const RecoveryUnit = "ocserv-tuner-recovery.service"

type Command func(context.Context, string, ...string) ([]byte, error)

func StablePath(path string) bool { return path == Binary }
func CheckOrder(unit, after string) error {
	if unit != "" && slices.Contains(strings.Fields(after), unit) {
		return fmt.Errorf("recovery depends on %s", unit)
	}
	return nil
}
func CheckGuard(ctx context.Context, unit string) error {
	path, e := os.Executable()
	if e != nil || !StablePath(path) {
		return fmt.Errorf("recovery requires %s", Binary)
	}
	if _, e = Exec(ctx, "systemctl", "is-enabled", "--quiet", RecoveryUnit); e != nil {
		return e
	}
	raw, e := Exec(ctx, "systemctl", "show", "-p", "After", "--value", RecoveryUnit)
	if e != nil {
		return e
	}
	return CheckOrder(unit, string(raw))
}
func timer(id string, g uint64) (string, error) {
	if !strings.HasPrefix(id, "tx-") || len(id) > 100 || strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || g == 0 {
		return "", fmt.Errorf("invalid timer identity")
	}
	return fmt.Sprintf("ocserv-tuner-rollback-%s-%d", id, g), nil
}
func Arm(ctx context.Context, id string, g uint64, delay time.Duration) error {
	return arm(ctx, Exec, id, g, delay)
}
func arm(ctx context.Context, run Command, id string, g uint64, delay time.Duration) error {
	name, e := timer(id, g)
	if e != nil {
		return e
	}
	if delay <= 0 {
		return fmt.Errorf("invalid delay")
	}
	_, e = run(ctx, "systemd-run", "--unit="+name, "--on-active="+strconv.FormatInt(delay.Microseconds(), 10)+"us", "--timer-property=AccuracySec=1s", "--timer-property=RandomizedDelaySec=0", "--property=Type=oneshot", "--property=Restart=on-failure", "--property=RestartSec=5s", Binary, "recover", "--timer", id, "--generation", strconv.FormatUint(g, 10))
	if e != nil {
		return e
	}
	b, e := run(ctx, "systemctl", "is-active", name+".timer")
	if e != nil {
		return e
	}
	if strings.TrimSpace(string(b)) != "active" {
		return fmt.Errorf("inactive rollback timer")
	}
	return nil
}
func Disarm(ctx context.Context, id string, g uint64) error {
	name, e := timer(id, g)
	if e != nil {
		return e
	}
	unit := name + ".timer"
	_, e = Exec(ctx, "systemctl", "stop", unit)
	var exit *exec.ExitError
	if !errors.As(e, &exit) || exit.ExitCode() != 5 {
		return e
	}
	// A fired transient timer may already have been collected by systemd.
	raw, err := Exec(ctx, "systemctl", "show", "-p", "LoadState", "-p", "ActiveState", unit)
	if err != nil {
		return errors.Join(e, err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 2 && slices.Contains(fields, "LoadState=not-found") && slices.Contains(fields, "ActiveState=inactive") {
		return nil
	}
	return e
}

func StartupGuard(unit, pre string) error {
	if !Unit(unit) || !strings.Contains(pre, "argv[]="+Binary+" recover --startup-check "+unit+" ; ignore_errors=no") {
		return fmt.Errorf("missing enforced ExecStartPre guard for %s", unit)
	}
	return nil
}
