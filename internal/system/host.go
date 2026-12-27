package system

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const SupportedServer = runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")

func field(raw, key string) string {
	for line := range strings.SplitSeq(raw, "\n") {
		if v, ok := strings.CutPrefix(line, key); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func number(src, s string, err error) Measurement[uint64] {
	if err != nil {
		return Missing[uint64](src, err)
	}
	v, e := strconv.ParseUint(s, 10, 64)
	if e != nil {
		return Missing[uint64](src, e)
	}
	return Valid(src, v)
}

func countCPU(spec string) (float64, error) {
	var total int
	for part := range strings.SplitSeq(spec, ",") {
		a, b, ranged := strings.Cut(part, "-")
		first, err := strconv.Atoi(a)
		if err != nil || first < 0 {
			return 0, fmt.Errorf("invalid CPU list")
		}
		last := first
		if ranged {
			last, err = strconv.Atoi(b)
		}
		if err != nil || last < first || last > math.MaxInt32 {
			return 0, fmt.Errorf("invalid CPU range")
		}
		total += last - first + 1
	}
	return float64(total), nil
}

func Host(ctx context.Context, root string) (HostInfo, error) {
	h := HostInfo{Arch: runtime.GOARCH, Gauges: map[string]Measurement[uint64]{}}
	read := func(path string) (string, error) { return Read(filepath.Join(root, path)) }
	osInfo, err := read("etc/os-release")
	if err == nil {
		h.OS = strings.Trim(field(osInfo, "PRETTY_NAME="), "\"")
	}
	kernel, err := read("proc/sys/kernel/osrelease")
	if err == nil {
		h.Kernel = kernel
	}
	h.Virtualization = Missing[string]("systemd-detect-virt", nil)
	if root == "/" && runtime.GOOS == "linux" {
		b, e := Exec(ctx, "systemd-detect-virt")
		if e == nil {
			h.Virtualization = Valid("systemd-detect-virt", strings.TrimSpace(string(b)))
		} else {
			h.Virtualization = Missing[string]("systemd-detect-virt", e)
		}
	}
	mem, err := read("proc/meminfo")
	for _, key := range []string{"MemAvailable", "MemTotal", "SwapTotal", "SwapFree"} {
		s := strings.TrimSpace(strings.TrimSuffix(field(mem, key+":"), "kB"))
		h.Gauges[key+"_kib"] = number("meminfo", s, err)
	}
	h.Headroom = h.Gauges["MemAvailable_kib"]
	if h.Headroom.Value > math.MaxUint64/1024 {
		h.Headroom = Missing[uint64]("meminfo", fmt.Errorf("memory overflow"))
	} else {
		h.Headroom.Value *= 1024
	}
	status, err := read("proc/self/status")
	cpus, e := countCPU(field(status, "Cpus_allowed_list:"))
	if err != nil || e != nil {
		h.CPUQuota = Missing[float64]("affinity", errors.Join(err, e))
	} else {
		h.CPUQuota = Valid("affinity", cpus)
	}
	for _, k := range []string{"cpu", "memory", "io"} {
		raw, err := read("proc/pressure/" + k)
		fields := strings.Fields(field(raw, "some "))
		value := ""
		for _, v := range fields {
			if strings.HasPrefix(v, "total=") {
				value = v[6:]
			}
		}
		h.Gauges[k+"_pressure_us"] = number("psi", value, err)
	}
	groups, err := read("proc/self/cgroup")
	path := field(groups, "0::")
	if err != nil || !strings.HasPrefix(path, "/") || strings.Contains(path, "/../") {
		h.Headroom = Missing[uint64]("cgroup", err)
		h.CPUQuota = Missing[float64]("cgroup", err)
		return h, ctx.Err()
	}
	for group := filepath.Clean(path); ; group = filepath.Dir(group) {
		if err := ctx.Err(); err != nil {
			return h, err
		}
		dir := filepath.Join("sys/fs/cgroup", group)
		current, err := read(dir + "/memory.current")
		used := number(dir, current, err)
		for _, key := range []string{"memory.max", "memory.high"} {
			raw, err := read(dir + "/" + key)
			// The real cgroup root omits controller limits, a delegated root can have them.
			if group == "/" && errors.Is(err, os.ErrNotExist) {
				continue
			}
			if raw == "max" && err == nil {
				continue
			}
			limit := number(dir+"/"+key, raw, err)
			switch {
			case used.Status != "valid":
				h.Headroom = used
			case limit.Status != "valid":
				h.Headroom = limit
			case h.Headroom.Status == "valid":
				remaining := limit.Value - min(limit.Value, used.Value)
				if remaining < h.Headroom.Value {
					h.Headroom = Valid(dir+"/"+key, remaining)
				}
			}
		}
		if group == filepath.Clean(path) {
			raw, e := read(dir + "/cpu.stat")
			for _, key := range []string{"throttled_usec", "nr_throttled"} {
				h.Gauges[key] = number(dir, field(raw, key+" "), e)
			}
		}
		raw, err := read(dir + "/cpu.max")
		if errors.Is(err, os.ErrNotExist) {
			if group == "/" {
				break
			}
			// A parent can enforce a quota without delegating CPU to its children.
			controllers, e := read(dir + "/cgroup.controllers")
			if e == nil && !slices.Contains(strings.Fields(controllers), "cpu") {
				continue
			}
		}
		parts := strings.Fields(raw)
		if err != nil || len(parts) != 2 {
			h.CPUQuota = Missing[float64](dir+"/cpu.max", err)
		} else if parts[0] != "max" {
			quota, qerr := strconv.ParseUint(parts[0], 10, 64)
			period, perr := strconv.ParseUint(parts[1], 10, 64)
			if qerr != nil || perr != nil || period == 0 {
				h.CPUQuota = Missing[float64](dir, fmt.Errorf("invalid CPU quota"))
			} else if h.CPUQuota.Status == "valid" {
				h.CPUQuota.Value = min(h.CPUQuota.Value, float64(quota)/float64(period))
			}
		}
		if group == "/" {
			break
		}
	}
	return h, ctx.Err()
}
