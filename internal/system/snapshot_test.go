package system

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAncestorLimit(t *testing.T) {
	root := t.TempDir()
	put := func(path, s string) {
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("proc/meminfo", "MemAvailable: 2097152 kB\n")
	put("proc/self/cgroup", "0::/parent/child\n")
	put("proc/self/status", "Cpus_allowed_list: 0-2,5\n")
	for _, g := range []string{"parent", "parent/child"} {
		for k, v := range map[string]string{"memory.high": "max", "memory.max": "max", "memory.current": "805306368", "cpu.max": "max 100000"} {
			put("sys/fs/cgroup/"+g+"/"+k, v)
		}
	}
	put("sys/fs/cgroup/parent/cpu.max", "150000 100000")
	for high, status := range map[string]string{"1073741824": "valid", "123": "valid", "": "failed"} {
		put("sys/fs/cgroup/parent/memory.high", high)
		h, err := Host(t.Context(), root)
		if err != nil || h.Headroom.Status != status || high == "1073741824" && h.Headroom.Value != 256<<20 || high == "123" && h.Headroom.Value != 0 || h.CPUQuota.Value != 1.5 {
			t.Fatal(h, err)
		}
	}
	child := "sys/fs/cgroup/parent/child/"
	put("proc/pressure/memory", "some avg10=1.10 avg60=0.09 total=451\nfull avg10=0.00 total=3")
	put(child+"memory.pressure", "some avg10=0.00 total=23")
	put(child+"memory.events.local", "high 0\nmax 0\noom 0\noom_kill 0")
	put("sys/fs/cgroup/parent/memory.events", "high 8\nmax 2\noom 1\noom_kill 1")
	put("sys/fs/cgroup/parent/memory.events.local", "high 4\nmax 1\noom 0\noom_kill 0")
	put("sys/fs/cgroup/parent/memory.high", "123")
	put(child+"memory.max", "805306369")
	live, err := HostResources(t.Context(), root)
	if err != nil || live.Headroom.Value != 0 || live.Gauges["hard_headroom_bytes"].Value != 1 || live.Gauges["memory_pressure_us"].Value != 451 || live.Gauges["service_pressure_us"].Value != 23 {
		t.Fatal(live, err)
	}
	if v := live.Gauges["events/sys/fs/cgroup/parent/oom"]; v.Status != "valid" || v.Value != 0 {
		t.Fatal(v)
	}
	put(child+"memory.max", "max")
	if err := os.Remove(filepath.Join(root, child, "cpu.max")); err != nil {
		t.Fatal(err)
	}
	put(child+"cpu.stat", "nr_throttled 7\n")
	put(child+"cgroup.controllers", "memory pids\n")
	h, err := Host(t.Context(), root)
	if err != nil || h.CPUQuota.Status != "valid" || h.CPUQuota.Value != 1.5 || h.Gauges["nr_throttled"].Value != 7 {
		t.Fatal(h.CPUQuota, h.Gauges["nr_throttled"], err)
	}
	put(child+"cgroup.controllers", "cpu memory pids\n")
	if h, err := Host(t.Context(), root); err != nil || h.CPUQuota.Status != "unsupported" {
		t.Fatal(h.CPUQuota, err)
	}
	put("sys/fs/cgroup/parent/memory.high", "1073741824")
	for _, name := range []string{"memory.high", "memory.max", "memory.current"} {
		if err := os.Remove(filepath.Join(root, child, name)); err != nil {
			t.Fatal(err)
		}
	}
	if h, err := Host(t.Context(), root); err != nil || h.Headroom.Status == "valid" {
		t.Fatal(h.Headroom, err)
	}
	put(child+"cgroup.controllers", "pids\n")
	if h, err := Host(t.Context(), root); err != nil || h.Headroom.Status != "valid" || h.Headroom.Value != 256<<20 {
		t.Fatal(h.Headroom, err)
	}
	if Missing[uint64]("file", os.ErrPermission).Status != "unavailable" {
		t.Fatal("denied")
	}
}

func TestPSIFallback(t *testing.T) {
	for _, err := range []error{syscall.EOPNOTSUPP, os.ErrNotExist} {
		if pressure("", err).Status != "unsupported" {
			t.Fatal(err)
		}
	}
	for _, err := range []error{os.ErrPermission, nil} {
		if v := pressure("some total=-1", err); v.Status == "unsupported" || v.Status == "valid" {
			t.Fatal(v)
		}
	}
}

func TestCommand(t *testing.T) {
	if _, err := Exec(t.Context(), "false"); err == nil {
		t.Fatal("missing exit error")
	}
	if _, err := Exec(t.Context(), "no-such-tuner-command"); err == nil {
		t.Fatal("missing not found")
	}
	if _, err := Read(t.TempDir()); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := bounded(strings.NewReader("abc"), 2); err == nil {
		t.Fatal("truncation")
	}
}

func TestNamespaceRoot(t *testing.T) {
	r := t.TempDir()
	for path, v := range map[string]string{"proc/self/cgroup": "0::/", "proc/self/status": "Cpus_allowed_list: 0-3", "proc/meminfo": "MemAvailable: 1048576 kB", "sys/fs/cgroup/cpu.max": "50000 100000", "sys/fs/cgroup/memory.current": "123", "sys/fs/cgroup/memory.high": "max", "sys/fs/cgroup/memory.max": "423"} {
		p := filepath.Join(r, path)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h, e := Host(t.Context(), r)
	if e != nil || h.Headroom.Value != 300 || h.CPUQuota.Value != 0.5 {
		t.Fatal(h.Headroom, h.CPUQuota, e)
	}
}

func TestSystemctlDeadline(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\nsleep 3.2\necho done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if out, err := Exec(t.Context(), "systemctl", "mask", "ocserv.service"); err != nil || string(out) != "done\n" {
		t.Fatal(string(out), err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := Exec(ctx, "systemctl", "unmask", "ocserv.service"); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "systemctl unmask") {
		t.Fatal(err)
	}
}

func TestCommandDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Exec(ctx, "sh", "-c", "sleep 1 & exit 0")
	if err == nil || time.Since(start) > 700*time.Millisecond {
		t.Fatal(err, time.Since(start))
	}
}

func TestCommandCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Exec(ctx, "true"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDecodeLegacySnapshotWithPaths(t *testing.T) {
	raw := `{"schema_version":1,"boot_id":"b","start":"2026-12-26T10:00:00Z","end":"2026-12-26T10:00:20Z","host":{"os":"Debian 13","kernel":"6.12","arch":"amd64","virtualization":{"status":"unknown"},"headroom_bytes":{"status":"unknown"},"effective_cpus":{"status":"unknown"},"gauges":{}},"interfaces":[],"routes":[],"namespace":"net","counters":{},"gauges":{},"capabilities":{},"instances":[],"paths":[{"name":"B","metrics":{}}],"deltas":{}}`
	if _, err := Decode(strings.NewReader(raw)); err != nil {
		t.Fatalf("legacy snapshot with paths rejected: %v", err)
	}
}
