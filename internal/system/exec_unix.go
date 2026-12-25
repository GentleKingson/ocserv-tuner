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
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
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
		return nil, fmt.Errorf("%s: %w", name, errors.Join(ctx.Err(), readErr, cleanupErr))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return b, nil
}
