package installer

import (
	"context"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"os"
	"runtime"
	"strconv"
	"strings"
)

func Preflight(ctx context.Context, target string) error {
	if !system.SupportedServer || os.Geteuid() != 0 {
		return fmt.Errorf("requires root on Linux amd64 or arm64")
	}
	for _, p := range []string{"/run/systemd/system", "/dev/net/tun"} {
		if _, e := os.Stat(p); e != nil {
			return e
		}
	}
	arch, e := system.Exec(ctx, "dpkg", "--print-architecture")
	if e != nil {
		return e
	}
	if strings.TrimSpace(string(arch)) != runtime.GOARCH {
		return fmt.Errorf("dpkg %s required", runtime.GOARCH)
	}
	space, e := system.Exec(ctx, "df", "-Pk", "/var", "/usr")
	if e != nil {
		return e
	}
	for _, line := range strings.Split(strings.TrimSpace(string(space)), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 6 {
			return fmt.Errorf("invalid df")
		}
		n, e := strconv.Atoi(f[len(f)-3])
		if e != nil || n < 65536 {
			return fmt.Errorf("less than 64 MiB free")
		}
	}
	if b, e := system.Exec(ctx, "lslocks", "-nr", "-o", "PATH"); e != nil || strings.Contains(string(b), "/var/lib/dpkg/lock") || strings.Contains(string(b), "/var/cache/apt/archives/lock") {
		return fmt.Errorf("check APT/dpkg locks")
	}
	if strings.HasPrefix(target, "ubuntu") {
		b, e := system.Exec(ctx, "apt-cache", "policy")
		if e != nil || !strings.Contains(string(b), "universe") {
			return fmt.Errorf("check Ubuntu universe availability")
		}
	}
	return nil
}
func freePort(ctx context.Context, port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid port")
	}
	b, e := system.Exec(ctx, "ss", "-H", "-lntu", "sport", "=", ":"+strconv.Itoa(port))
	if e != nil {
		return e
	}
	if len(b) > 0 {
		return fmt.Errorf("TCP or UDP port %d busy", port)
	}
	return nil
}
