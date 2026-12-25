package system

import (
	"context"
	"os"
	"strconv"
	"strings"
)

func observePath(ctx context.Context, p *Path) {
	dnsCount(p)
	for _, key := range []string{"rx_bytes", "tx_bytes"} {
		if v, e := Read("/sys/class/net/" + p.Device + "/statistics/" + key); e == nil {
			if n, e := strconv.ParseUint(v, 10, 64); e == nil {
				p.Metrics[key] = Valid("sysfs", n)
			}
		}
	}
	if _, e := os.Stat("/sys/class/net/" + p.Device + "/wireless"); e == nil {
		p.Metrics["wireless"] = Valid("sysfs", uint64(1))
	}
	if raw, e := Read("/proc/stat"); e == nil {
		values := strings.Fields(strings.SplitN(raw, "\n", 2)[0])
		if len(values) >= 9 {
			var busy, total uint64
			for i, v := range values[1:9] {
				n, e := strconv.ParseUint(v, 10, 64)
				if e != nil {
					return
				}
				total += n
				if i != 3 && i != 4 {
					busy += n
				}
			}
			p.Metrics["cpu"] = Valid("busy ticks", busy)
			p.Metrics["total"] = Valid("CPU ticks", total)
		}
	}
}
