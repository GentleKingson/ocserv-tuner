package ocserv

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

// Sampler caches only systemd identity between sequential samples. Its zero
// value is ready to use. Socket and worker evidence never crosses rounds.
type Sampler struct {
	service, socket, group, pid, invocation string
	main                                    mainIdentity
	checked                                 time.Time
}

type mainIdentity struct {
	start, ns string
	groupID   uint64
}

func (s *Sampler) live(proc, groups string) mainIdentity {
	dir := filepath.Join(proc, s.pid)
	ns, err := os.Readlink(filepath.Join(dir, "ns/net"))
	self, e := os.Readlink(filepath.Join(proc, "self/ns/net"))
	if err != nil || e != nil || ns != self {
		return mainIdentity{}
	}
	group, err := system.Read(filepath.Join(dir, "cgroup"))
	var st syscall.Stat_t
	if err != nil || !slices.Contains(strings.Split(group, "\n"), "0::"+s.group) || syscall.Stat(filepath.Join(groups, s.group), &st) != nil || st.Ino == 0 {
		return mainIdentity{}
	}
	return mainIdentity{workerStart(dir), ns, uint64(st.Ino)}
}

func (s *Sampler) verify(ctx context.Context, run system.Command, service, socket, proc, groups string) bool {
	if s.service == service && s.socket == socket && time.Since(s.checked) < time.Minute && s.live(proc, groups) == s.main {
		return true
	}
	*s = Sampler{}
	raw, err := run(ctx, "systemctl", "show", "-p", "ControlGroup", "-p", "MainPID", "-p", "InvocationID", "--", service)
	if err != nil {
		return false
	}
	props := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok || val == "" || props[key] != "" {
			return false
		}
		props[key] = val
	}
	next := Sampler{service: service, socket: socket, group: props["ControlGroup"], pid: props["MainPID"], invocation: props["InvocationID"]}
	pid, err := strconv.Atoi(next.pid)
	id, e := hex.DecodeString(next.invocation)
	if err != nil || pid <= 0 || strconv.Itoa(pid) != next.pid || e != nil || len(id) != 16 || next.invocation == strings.Repeat("0", 32) ||
		!filepath.IsAbs(next.group) || filepath.Clean(next.group) != next.group || filepath.Base(next.group) != service {
		return false
	}
	next.main = next.live(proc, groups)
	if next.main.start == "" {
		return false
	}
	next.checked = time.Now()
	*s = next
	return true
}

func (s *Sampler) Sessions(ctx context.Context, service, socket string) ([]AutoSession, error) {
	if !validInstance(service, socket) || !s.verify(ctx, system.Exec, service, socket, "/proc", "/sys/fs/cgroup") {
		return nil, errors.New("cannot verify service instance")
	}
	rows, err := collectSessions(ctx, system.Exec, socket, "/proc", s.group, network.TunnelLink, func() (outerLookup, error) {
		return diagSnapshot(ctx, "/proc", s.main.groupID)
	})
	if s.live("/proc", "/sys/fs/cgroup") != s.main {
		*s = Sampler{}
		return nil, errors.New("service instance changed")
	}
	// Worker is the learning key; Identity must remain the TUN identity.
	instance := fmt.Sprintf("/%s/%s/%s/%s/%d", s.invocation, s.pid, s.main.start, s.main.ns, s.main.groupID)
	for i := range rows {
		rows[i].Worker += instance
	}
	return rows, err
}
