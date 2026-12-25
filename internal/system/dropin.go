package system

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

func Unit(unit string) bool {
	return strings.HasSuffix(unit, ".service") && strings.HasPrefix(unit, "ocserv") && strings.Trim(unit, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.@-") == ""
}
func DropIn(root, unit string) (string, error) {
	if !Unit(unit) {
		return "", fmt.Errorf("invalid ocserv unit")
	}
	return filepath.Join(root, "etc/systemd/system", unit+".d", "90-ocserv-tuner.conf"), nil
}
func Limit(ctx context.Context, run Command, unit string) (string, error) {
	pid, e := run(ctx, "systemctl", "show", "--value", "-p", "MainPID", unit)
	if e != nil {
		return "", e
	}
	n, e := strconv.Atoi(strings.TrimSpace(string(pid)))
	if e != nil || n <= 0 {
		return "", fmt.Errorf("no main process")
	}
	raw, e := Read(fmt.Sprintf("/proc/%d/limits", n))
	if e != nil {
		return "", e
	}
	limit, e := run(ctx, "systemctl", "show", "--value", "-p", "LimitNOFILE", unit)
	if e != nil {
		return "", e
	}
	for line := range strings.SplitSeq(raw, "\n") {
		if strings.HasPrefix(line, "Max open files") {
			p := strings.Fields(line)
			if len(p) >= 5 && p[3] == p[4] && p[4] == strings.TrimSpace(string(limit)) {
				return p[4], nil
			}
		}
	}
	return "", fmt.Errorf("process and unit limits differ")
}
