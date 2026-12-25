package system

import (
	"context"
	"strconv"
	"strings"
)

func observePath(ctx context.Context, p *Path) {
	dnsCount(p)
	if raw, e := Exec(ctx, "netstat", "-ibn", "-I", p.Device); e == nil {
		lines := strings.Split(string(raw), "\n")
		columns := strings.Fields(lines[0])
		for _, line := range lines[1:] {
			v := strings.Fields(line)
			if len(v) < len(columns) || v[0] != p.Device {
				continue
			}
			for i, k := range columns {
				key := map[string]string{"Ibytes": "rx_bytes", "Obytes": "tx_bytes"}[k]
				if key != "" {
					if n, e := strconv.ParseUint(v[i], 10, 64); e == nil {
						p.Metrics[key] = Valid("netstat", n)
					}
				}
			}
			break
		}
	}
}
