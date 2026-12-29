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
	observeResources(p)
}

func ResourceSnapshot() Path {
	p := Path{Metrics: make(map[string]Measurement[uint64])}
	observeResources(&p)
	return p
}

// CPUSnapshot returns aggregate busy and total jiffies from /proc/stat without
// reading /proc/net/snmp or /proc/net/netstat.
func CPUSnapshot() (busy, total uint64, ok bool) {
	raw, err := Read("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	line, _, _ := strings.Cut(raw, "\n")
	values := strings.Fields(line)
	if len(values) < 9 {
		return 0, 0, false
	}
	for i, v := range values[1:9] {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		total += n
		if i != 3 && i != 4 {
			busy += n
		}
	}
	return busy, total, true
}

func observeResources(p *Path) {
	if raw, err := Read("/proc/net/snmp"); err == nil {
		if n, ok := procCounter(raw, "Tcp:", "OutSegs"); ok {
			p.Metrics["tcp_out"] = Valid("Tcp.OutSegs", n)
		}
		if n, ok := procCounter(raw, "Udp:", "InDatagrams"); ok {
			p.Metrics["udp_in"] = Valid("Udp.InDatagrams", n)
		}
		if n, ok := procCounter(raw, "Udp:", "RcvbufErrors"); ok {
			p.Metrics["udp_overflows"] = Valid("Udp.RcvbufErrors", n)
		}
		if n, ok := tcpRetrans(raw); ok {
			p.Metrics["retrans"] = Valid("TCP RetransSegs", n)
		}
	}
	if raw, err := Read("/proc/net/netstat"); err == nil {
		if n, ok := procCounter(raw, "TcpExt:", "TCPTimeouts"); ok {
			p.Metrics["timeouts"] = Valid("TcpExt.TCPTimeouts", n)
		}
	}
	if busy, total, ok := CPUSnapshot(); ok {
		p.Metrics["cpu"] = Valid("busy ticks", busy)
		p.Metrics["total"] = Valid("CPU ticks", total)
	}
}

func tcpRetrans(raw string) (uint64, bool) {
	return procCounter(raw, "Tcp:", "RetransSegs")
}

func procCounter(raw, section, name string) (uint64, bool) {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, section) || i+1 >= len(lines) {
			continue
		}
		keys, values := strings.Fields(line), strings.Fields(lines[i+1])
		if len(values) != len(keys) || values[0] != section {
			return 0, false
		}
		for j, key := range keys {
			if key == name {
				n, err := strconv.ParseUint(values[j], 10, 64)
				return n, err == nil
			}
		}
	}
	return 0, false
}
