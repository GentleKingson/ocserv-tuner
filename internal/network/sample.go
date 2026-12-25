// Package network samples local counters without sending probes.
package network

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func parsePairs(s string, put func(string, uint64)) error {
	lines := strings.Split(s, "\n")
	if len(lines)%2 != 0 {
		return fmt.Errorf("truncated counters")
	}
	for i := 0; i < len(lines); i += 2 {
		names, values := strings.Fields(lines[i]), strings.Fields(lines[i+1])
		if len(names) < 2 || len(names) != len(values) || names[0] != values[0] {
			return fmt.Errorf("misaligned counters")
		}
		for j, name := range names[1:] {
			if name == "MaxConn" && values[j+1] == "-1" {
				continue
			}
			value, e := strconv.ParseUint(values[j+1], 10, 64)
			if e != nil {
				return e
			}
			put(strings.TrimSuffix(names[0], ":")+"."+name, value)
		}
	}
	return nil
}

type sock struct{ used, limit, drops uint64 }

var socketRE = regexp.MustCompile(`"ocserv[^"]*",pid=([0-9]+).*ino:([0-9]+).*skmem:\(r([0-9]+),rb([0-9]+),[^)]*,d([0-9]+)\)`)

func socketStats(raw string) map[string]sock {
	out := map[string]sock{}
	for line := range strings.SplitSeq(raw, "\n") {
		m := socketRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		a, e1 := strconv.ParseUint(m[3], 10, 64)
		b, e2 := strconv.ParseUint(m[4], 10, 64)
		d, e3 := strconv.ParseUint(m[5], 10, 64)
		if e1 == nil && e2 == nil && e3 == nil {
			out[m[1]+":"+m[2]] = sock{a, b, d}
		}
	}
	return out
}

func totals(raw string, offset, count, base int) ([]uint64, error) {
	sums := make([]uint64, count)
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < offset+count {
			return nil, fmt.Errorf("short counter row")
		}
		for i := range sums {
			v, e := strconv.ParseUint(fields[offset+i], base, 64)
			if e != nil || v > math.MaxUint64-sums[i] {
				return nil, fmt.Errorf("bad counter column %d", i)
			}
			sums[i] += v
		}
	}
	return sums, nil
}

func Sample(ctx context.Context, root string) (system.NetworkSample, error) {
	s := system.NetworkSample{Counters: map[string]system.Counter{}, Gauges: map[string]system.Measurement[uint64]{}, Capabilities: map[string]system.Measurement[bool]{}}
	read := func(p string) (string, error) { return system.Read(filepath.Join(root, "proc", p)) }
	check := func(key string, e error) {
		if e != nil {
			s.Capabilities[key] = system.Missing[bool](key, e)
		} else {
			s.Capabilities[key] = system.Valid(key, true)
		}
	}
	boot, e := read("sys/kernel/random/boot_id")
	check("boot", e)
	s.Namespace, e = os.Readlink(filepath.Join(root, "proc/self/ns/net"))
	check("netns", e)
	put := func(key string, v uint64) {
		s.Counters[key] = system.Counter{BootID: boot, Identity: s.Namespace, Measurement: system.Valid(key, v)}
	}
	for _, key := range []string{"net/snmp", "net/netstat"} {
		raw, err := read(key)
		if err == nil {
			err = parsePairs(raw, put)
		}
		check(key, err)
	}
	raw, e := read("net/softnet_stat")
	if e == nil {
		var a []uint64
		a, e = totals(raw, 0, 3, 16)
		if e == nil {
			put("softnet.dropped", a[1])
			put("softnet.squeeze", a[2])
		}
	}
	check("softnet", e)
	for _, file := range []string{"softirqs", "stat", "vmstat"} {
		raw, err := read(file)
		if err == nil {
			err = cpuStats(raw, put)
		}
		check(file, err)
	}
	for _, key := range []string{"nf_conntrack_max", "nf_conntrack_count"} {
		v, e := read("sys/net/netfilter/" + key)
		if e == nil {
			var n uint64
			n, e = strconv.ParseUint(v, 10, 64)
			if e == nil {
				s.Gauges[key] = system.Valid(key, n)
			}
		}
		check(key, e)
	}
	if root != "/" {
		return s, ctx.Err()
	}
	command := func(key, name string, args ...string) []byte {
		b, err := system.Exec(ctx, name, args...)
		check(key, err)
		return b
	}
	var links []struct {
		Name  string `json:"ifname"`
		Index int    `json:"ifindex"`
		MTU   int
		Qdisc string
		Stats struct {
			RX struct{ Dropped, Missed, Errors *uint64 }
			TX struct{ Dropped, Errors *uint64 }
		} `json:"stats64"`
	}
	if b := command("link", "ip", "-j", "-s", "link", "show"); b != nil {
		err := json.Unmarshal(b, &links)
		check("link", err)
		if err == nil {
			for _, l := range links {
				if l.Index <= 0 || filepath.Base(l.Name) != l.Name || l.Name == ".." || l.Name == "." {
					continue
				}
				speed, err := system.Read(filepath.Join("/sys/class/net", l.Name, "speed"))
				var rate uint64
				if err == nil {
					rate, err = strconv.ParseUint(speed, 10, 64)
				}
				m := system.Valid("speed", rate)
				if err != nil {
					m = system.Missing[uint64]("speed", err)
				}
				s.Interfaces = append(s.Interfaces, system.Interface{Name: l.Name, Index: l.Index, MTU: l.MTU, Speed: m, Qdisc: l.Qdisc})
				for name, v := range map[string]*uint64{"rx_dropped": l.Stats.RX.Dropped, "rx_missed": l.Stats.RX.Missed, "rx_errors": l.Stats.RX.Errors, "tx_dropped": l.Stats.TX.Dropped, "tx_errors": l.Stats.TX.Errors} {
					key := l.Name + "." + name
					if v == nil {
						continue
					}
					put(key, *v)
					c := s.Counters[key]
					if s.Namespace != "" {
						c.Identity += fmt.Sprintf(":%d", l.Index)
					}
					s.Counters[key] = c
				}
				if l.Name != "lo" {
					features := command("ethtool."+l.Name, "ethtool", "-k", l.Name)
					for line := range strings.SplitSeq(string(features), "\n") {
						k, v, ok := strings.Cut(line, ": ")
						if ok {
							s.Capabilities[l.Name+"."+strings.TrimSpace(k)] = system.Valid("ethtool", strings.HasPrefix(v, "on"))
						}
					}
				}
			}
		}
	}
	for _, family := range []string{"-4", "-6"} {
		key := "route" + family
		if b := command(key, "ip", family, "-j", "route", "show"); b != nil {
			var routes []struct{ Dst, Dev, Gateway string }
			if err := json.Unmarshal(b, &routes); err != nil {
				check(key, err)
			} else {
				for _, r := range routes {
					s.Routes = append(s.Routes, strings.TrimSpace(r.Dst+" "+r.Dev+" "+r.Gateway))
				}
			}
		}
	}
	if b := command("tc", "tc", "-j", "-d", "-s", "qdisc", "show"); b != nil {
		var queues []struct {
			Dev, Kind, Handle        string
			Drops, Requeues, Backlog *uint64
		}
		if err := json.Unmarshal(b, &queues); err != nil {
			check("tc", err)
		} else {
			for _, q := range queues {
				prefix := "queue." + q.Dev + "." + q.Kind + "." + q.Handle
				if q.Backlog != nil {
					s.Gauges[prefix+".backlog"] = system.Valid("tc", *q.Backlog)
				}
				if q.Drops != nil {
					put(prefix+".drops", *q.Drops)
				}
				if q.Requeues != nil {
					put(prefix+".requeues", *q.Requeues)
				}
			}
		}
	}
	sockets := command("udp", "ss", "-Huapnemo", "-O")
	for id, m := range socketStats(string(sockets)) {
		prefix := "socket." + id
		put(prefix+".drops", m.drops)
		pid, _, _ := strings.Cut(id, ":")
		raw, err := read(pid + "/stat")
		// The comm field can contain spaces and closing parentheses.
		if end := strings.LastIndexByte(raw, ')'); err == nil && end >= 0 {
			fields := strings.Fields(raw[end+1:])
			if len(fields) > 19 {
				u, ue := strconv.ParseUint(fields[11], 10, 64)
				k, ke := strconv.ParseUint(fields[12], 10, 64)
				if ue == nil && ke == nil && k <= math.MaxUint64-u {
					key := "worker." + pid + ".ticks"
					put(key, u+k)
					c := s.Counters[key]
					if c.Identity != "" {
						c.Identity += ":" + fields[19]
					}
					s.Counters[key] = c
				}
			}
		}
		s.Gauges[prefix+".used"] = system.Valid("ss", m.used)
		s.Gauges[prefix+".limit"] = system.Valid("ss", m.limit)
	}
	return s, ctx.Err()
}

func cpuStats(raw string, put func(string, uint64)) error {
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		switch {
		case strings.HasPrefix(key, "cpu"):
			if len(fields) < 9 {
				return fmt.Errorf("truncated cpu stats")
			}
			var total uint64
			for i, v := range fields[1:9] {
				n, e := strconv.ParseUint(v, 10, 64)
				if e != nil || n > math.MaxUint64-total {
					return fmt.Errorf("invalid cpu stats")
				}
				total += n
				if i == 3 {
					put(key+".idle", n)
				}
				if i == 7 {
					put(key+".steal", n)
				}
			}
			put(key+".total", total)
		case key == "pswpin" || key == "pswpout" || key == "NET_RX" || key == "NET_TX":
			var total uint64
			for _, v := range fields[1:] {
				n, e := strconv.ParseUint(v, 10, 64)
				if e != nil || n > math.MaxUint64-total {
					return fmt.Errorf("invalid %s", key)
				}
				total += n
			}
			put(key, total)
		}
	}
	return nil
}
