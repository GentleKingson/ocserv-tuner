package network

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

// TunnelLink binds a benchmark to a link lifetime without requiring a writable qdisc.
// Planning separately verifies the TUN type and recoverable tc options.
func TunnelLink(device string) (int, string, error) {
	link, err := net.InterfaceByName(device)
	if err != nil {
		return 0, "", err
	}
	identity, err := tunnelIdentity("/", link.Name, link.Index)
	return link.Index, identity, err
}

// TunnelIdentityAt checks the link lifetime without spawning ip or tc.
func TunnelIdentityAt(root, dev string, index int) (string, error) {
	if filepath.Base(dev) != dev || dev == "." || dev == ".." || dev == "/" || index <= 0 {
		return "", fmt.Errorf("invalid tunnel")
	}
	return tunnelIdentity(root, dev, index)
}

func tunnelIdentity(root, dev string, index int) (string, error) {
	ns, err := os.Readlink(filepath.Join(root, "proc/self/ns/net"))
	if err != nil {
		return "", err
	}
	boot, err := system.Read(filepath.Join(root, "proc/sys/kernel/random/boot_id"))
	if err != nil {
		return "", err
	}
	path := filepath.Join(root, "sys/class/net", dev)
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	actual, err := system.Read(filepath.Join(path, "ifindex"))
	if err != nil {
		return "", err
	}
	ino := info.Sys().(*syscall.Stat_t).Ino
	if actual != strconv.Itoa(index) || ino == 0 || boot == "" || ns == "" {
		return "", fmt.Errorf("unknown tunnel identity")
	}
	return fmt.Sprintf("%s/%s/%d", boot, ns, ino), nil
}

// These tc -d fields are implicit kernel defaults. Refuse custom values
// that the restore command cannot reproduce.
var fqDefaults = map[string]string{
	"buckets": "1024", "orphan_mask": "1023", "bands": "3",
	"priomap ":           "[1,2,2,2,1,2,0,0,1,1,1,1,1,1,1,1]",
	"weights ":           "[589824,196608,65536]",
	"low_rate_threshold": "68750", "refill_delay": "40000",
	"timer_slack": "10000", "horizon": "10000000",
	"horizon_drop": "null", "offload_horizon": "0",
}

func defaultCodel(mtu uint64) map[string]uint64 {
	return map[string]uint64{
		"limit": 10240, "flows": 1024, "quantum": mtu, "target": 4999,
		"interval": 99999, "memory_limit": 33554432, "ecn": 1, "drop_batch": 64,
	}
}

func RouteMatches(ctx context.Context, run system.Command, device, source, peer string) bool {
	if _, err := netip.ParseAddr(peer); err != nil {
		return false
	}
	if _, err := netip.ParseAddr(source); err != nil {
		return false
	}
	raw, err := run(ctx, "ip", "-j", "route", "get", peer, "from", source)
	var routes []struct{ Dev string }
	return err == nil && json.Unmarshal(raw, &routes) == nil && len(routes) == 1 && routes[0].Dev == device
}
