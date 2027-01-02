package network

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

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
