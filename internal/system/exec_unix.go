//go:build !windows

package system

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

func Exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	limit := 3 * time.Second
	label := name
	if name == "systemctl" && len(args) > 0 {
		label += " " + args[0]
		// Unit changes can wait for a manager reload or a service job.
		switch args[0] {
		case "mask", "unmask", "enable", "disable", "daemon-reload", "start", "stop", "reload", "restart":
			limit = 90 * time.Second
		}
	}
	if name == "iperf3" {
		if until, ok := ctx.Deadline(); ok {
			limit = min(time.Until(until), 30*time.Minute)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "SYSTEMD_PAGER=cat"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	// A grandchild can inherit stdout even after the command exits.
	done := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(killErr, syscall.ESRCH) {
			killErr = nil
		}
		done <- errors.Join(killErr, pipe.Close())
	})
	b, readErr := bounded(pipe, 4<<20)
	if readErr != nil {
		cancel()
	}
	var cleanupErr error
	if !stop() {
		cleanupErr = <-done
	}
	err = cmd.Wait()
	if readErr != nil || ctx.Err() != nil || cleanupErr != nil {
		return nil, fmt.Errorf("%s: %w", label, errors.Join(ctx.Err(), readErr, cleanupErr))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return b, nil
}
