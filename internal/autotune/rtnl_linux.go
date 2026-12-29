package autotune

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/jsontext"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func unsupportedRTNL(err error) bool {
	return errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EPROTONOSUPPORT) || errors.Is(err, syscall.EAFNOSUPPORT)
}

func readNetwork(ctx context.Context) (map[string]queue, map[string]linkStats, time.Time, time.Time, error) {
	qdiscs, err := network.NetlinkQuery(ctx, syscall.NETLINK_ROUTE, syscall.RTM_GETQDISC, syscall.RTM_NEWQDISC, true, make([]byte, 20))
	qt := time.Now()
	if unsupportedRTNL(err) {
		return legacyNetwork(ctx)
	}
	if err != nil {
		return nil, nil, qt, time.Time{}, err
	}
	links, err := network.NetlinkQuery(ctx, syscall.NETLINK_ROUTE, syscall.RTM_GETLINK, syscall.RTM_NEWLINK, true, make([]byte, syscall.SizeofIfInfomsg))
	lt := time.Now()
	if unsupportedRTNL(err) {
		return legacyNetwork(ctx)
	}
	if err != nil {
		return nil, nil, qt, lt, err
	}
	queues, stats, err := decodeNetwork(qdiscs, links)
	return queues, stats, qt, lt, err
}

// Only use the old readers for unsupported operations, never to override a
// malformed, interrupted or ambiguous snapshot.
func legacyNetwork(ctx context.Context) (map[string]queue, map[string]linkStats, time.Time, time.Time, error) {
	raw, err := system.Exec(ctx, "tc", "-j", "-s", "-d", "qdisc", "show")
	qt := time.Now()
	if err != nil {
		return nil, nil, qt, time.Time{}, err
	}
	queues, err := decodeQueues(raw)
	if err != nil {
		return nil, nil, qt, time.Time{}, err
	}
	devices, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil, nil, qt, time.Time{}, err
	}
	stats := map[string]linkStats{}
	for _, dev := range devices {
		if ctx.Err() != nil {
			return nil, nil, qt, time.Time{}, ctx.Err()
		}
		read := func(file string) (uint64, error) {
			v, err := system.Read("/sys/class/net/" + dev.Name() + "/" + file)
			if err != nil {
				return 0, err
			}
			return strconv.ParseUint(v, 10, 64)
		}
		index, a := read("ifindex")
		mtu, b := read("mtu")
		tx, c := read("statistics/tx_bytes")
		drops, d := read("statistics/tx_dropped")
		if a == nil && b == nil && c == nil && d == nil {
			stats[dev.Name()] = linkStats{index: int(index), mtu: mtu, tx: tx, drops: drops}
		}
	}
	return queues, stats, qt, time.Now(), nil
}

func rtnlString(b []byte) string {
	if len(b) < 2 || b[len(b)-1] != 0 || bytes.IndexByte(b[:len(b)-1], 0) >= 0 {
		return ""
	}
	return string(b[:len(b)-1])
}

func decodeNetwork(qdiscs, links [][]byte) (map[string]queue, map[string]linkStats, error) {
	o := binary.NativeEndian
	names := map[int]string{}
	stats := map[string]linkStats{}
	for _, row := range links {
		if len(row) < syscall.SizeofIfInfomsg {
			return nil, nil, errors.New("short link message")
		}
		index := int(int32(o.Uint32(row[4:])))
		a, err := network.NetlinkAttrs(row[syscall.SizeofIfInfomsg:])
		name := rtnlString(a[syscall.IFLA_IFNAME])
		if err != nil || index <= 0 || name == "" || names[index] != "" || stats[name].index != 0 {
			return nil, nil, errors.New("invalid or duplicate link")
		}
		names[index] = name
		// IFLA_STATS64: rtnl_link_stats64.tx_bytes and tx_dropped.
		mtu, s := a[syscall.IFLA_MTU], a[23]
		l := linkStats{index: index}
		if len(mtu) == 4 && len(s) >= 64 && len(s)%8 == 0 {
			l.mtu, l.tx, l.drops = uint64(o.Uint32(mtu)), o.Uint64(s[24:]), o.Uint64(s[56:])
		}
		stats[name] = l
	}
	queues := map[string]queue{}
	for _, row := range qdiscs {
		if len(row) < 20 {
			return nil, nil, errors.New("short qdisc message")
		}
		dev := names[int(o.Uint32(row[4:]))]
		if dev == "" {
			continue // link disappeared between dumps
		}
		parent := o.Uint32(row[12:])
		// Ingress / clsact hooks (TC_H_INGRESS = 0xfffffff1) do not affect the
		// egress root qdisc tree; ignore them instead of discarding the root.
		if parent == 0xfffffff1 {
			continue
		}
		q := queue{Dev: dev}
		// As in decodeQueues, count even non-root egress and unreadable rows.
		if _, dup := queues[dev]; !dup && parent == 0xffffffff {
			decodeRoot(row, &q)
		}
		queues[dev] = q
	}
	return queues, stats, nil
}

func procGone(err error) bool {
	return os.IsNotExist(err) || errors.Is(err, syscall.ESRCH)
}

func decodeRoot(row []byte, q *queue) {
	o := binary.NativeEndian
	handle := o.Uint32(row[8:])
	a, err := network.NetlinkAttrs(row[20:])
	if err != nil || handle&0xffff != 0 || rtnlString(a[1]) == "" {
		return
	}
	q.Root, q.Kind, q.Handle = true, rtnlString(a[1]), strconv.FormatUint(uint64(handle>>16), 16)+":"
	// TCA_STATS2 contains gnet_stats_basic (ABI-dependent padding),
	// gnet_stats_queue and optionally TCA_STATS_PKT64.
	s, err := network.NetlinkAttrs(a[7])
	basic, counts, pkt64 := s[1], s[3], s[8]
	if err != nil || len(basic) != 12 && len(basic) != 16 || len(counts) != 20 || pkt64 != nil && len(pkt64) != 8 {
		return
	}
	q.Bytes, q.Packets = new(o.Uint64(basic)), new(uint64(o.Uint32(basic[8:])))
	if pkt64 != nil {
		q.Packets = new(o.Uint64(pkt64))
	}
	q.Backlog, q.Drops, q.Overlimits = new(uint64(o.Uint32(counts[4:]))), new(uint64(o.Uint32(counts[8:]))), new(uint64(o.Uint32(counts[16:])))
	if q.Kind == "cake" {
		decodeCakeStats(s[4], q)
		if a[8] == nil { // TCA_STAB can change the accounted packet size.
			q.Options = cakeBudget(a[2])
			q.ProfileOK = q.Options != nil && cakeTunnelProfile(a[2])
		}
	}
}

// sch_cake emits RAW as a present u32 zero, not a boolean. Require explicit
// zeroes for ATM, overhead, autorate, RAW, MPU and ingress. BASE_RATE64 is
// bytes/s; neither the capacity estimate nor a tin threshold is a budget.
func cakeBudget(data []byte) map[string]jsontext.Value {
	a, err := network.NetlinkAttrs(data)
	if err != nil || len(a[2]) != 8 || len(a[1]) != 0 {
		return nil
	}
	for kind, v := range a {
		if kind == 0 || kind > 18 || kind > 2 && len(v) != 4 {
			return nil
		}
	}
	for _, kind := range []uint16{4, 6, 9, 12, 14, 15} {
		if len(a[kind]) != 4 || binary.NativeEndian.Uint32(a[kind]) != 0 {
			return nil
		}
	}
	return map[string]jsontext.Value{
		"raw": []byte("true"), "ingress": []byte("false"), "overhead": []byte("0"),
		"bandwidth": strconv.AppendUint(nil, binary.NativeEndian.Uint64(a[2]), 10),
	}
}

// cakeTunnelProfile checks all fixed non-rate TUN CAKE options against the
// whitelist in network.ReadQueueAt so steady-state RTNL verification catches
// external modifications to diffserv, flowmode, rtt, memlimit, nat, wash,
// ack-filter, split_gso, or fwmark.
func cakeTunnelProfile(data []byte) bool {
	a, err := network.NetlinkAttrs(data)
	if err != nil || len(a[2]) != 8 || len(a[1]) != 0 {
		return false
	}
	u32Attr := func(kind uint16) (uint32, bool) {
		v := a[kind]
		if len(v) != 4 {
			return 0, false
		}
		return binary.NativeEndian.Uint32(v), true
	}
	// Exact required options: diffserv=besteffort(3), flowmode=flows(4),
	// nat=0, wash=0, ack-filter=0, split_gso=1.
	for _, want := range [][2]uint32{{3, 3}, {5, 4}, {11, 0}, {13, 0}, {16, 0}, {17, 1}} {
		if v, ok := u32Attr(uint16(want[0])); !ok || v != want[1] {
			return false
		}
	}
	// Accept 200ms (current) or 100ms (pre-upgrade).
	rtt, ok := u32Attr(7)
	if !ok || (rtt != 200000 && rtt != 100000) {
		return false
	}
	// Target is normally omitted in cake_dump; if present, require rtt/20.
	if a[8] != nil {
		if target, ok := u32Attr(8); !ok || target != rtt/20 {
			return false
		}
	}
	// Memory limit: absent/0 (pre-upgrade default) or 8 MiB (current profile).
	if a[10] != nil {
		if mem, ok := u32Attr(10); !ok || (mem != 0 && mem != 8<<20) {
			return false
		}
	}
	// Fwmark: absent or 0.
	if a[18] != nil {
		if mark, ok := u32Attr(18); !ok || mark != 0 {
			return false
		}
	}
	return true
}

func decodeCakeStats(data []byte, q *queue) {
	a, err := network.NetlinkAttrs(data)
	if err != nil {
		return
	}
	// pkt_sched.h: MEMORY_LIMIT, MEMORY_USED, TIN_STATS. Tin IDs start at 1.
	q.MemoryLimit, q.MemoryPeak = cakeCounter(a[3]), cakeCounter(a[4])
	tins, err := network.NetlinkAttrs(a[10])
	if err != nil || len(tins) != 1 || tins[1] == nil {
		return
	}
	t, err := network.NetlinkAttrs(tins[1])
	if err != nil {
		return
	}
	q.Tins = slices.Grow(q.Tins, 1)[:1]
	tin := &q.Tins[0]
	if len(t[3]) == 8 { // TCA_CAKE_TIN_STATS_SENT_BYTES64
		tin.Bytes = new(binary.NativeEndian.Uint64(t[3]))
	}
	tin.ACKDrops, tin.ECNMarks = cakeCounter(t[6]), cakeCounter(t[8])
	if len(t[18]) == 4 && len(t[19]) == 4 {
		tin.Peak, tin.Average = new(binary.NativeEndian.Uint32(t[18])), new(binary.NativeEndian.Uint32(t[19]))
	}
}

func cakeCounter(v []byte) *uint64 {
	if len(v) != 4 {
		return nil
	}
	return new(uint64(binary.NativeEndian.Uint32(v)))
}

func routeRequest(key flow) []byte {
	src, dst := key.local.Addr(), key.peer.Addr()
	if !src.IsValid() || src.BitLen() != dst.BitLen() || src.Zone() != "" || dst.Zone() != "" || key.local.Port() == 0 || key.peer.Port() == 0 {
		return nil
	}
	proto := byte(syscall.IPPROTO_TCP)
	if key.proto == "udp" {
		proto = syscall.IPPROTO_UDP
	} else if key.proto != "tcp" {
		return nil
	}
	o := binary.NativeEndian
	msg := make([]byte, syscall.SizeofRtMsg)
	msg[0], msg[1], msg[2] = syscall.AF_INET, byte(dst.BitLen()), byte(src.BitLen())
	if dst.Is6() {
		msg[0] = syscall.AF_INET6
	}
	o.PutUint32(msg[8:], 0x2000) // RTM_F_FIB_MATCH
	attr := func(kind uint16, value []byte) {
		msg = o.AppendUint16(msg, uint16(4+len(value)))
		msg = o.AppendUint16(msg, kind)
		msg = append(msg, value...)
		for len(msg)%4 != 0 {
			msg = append(msg, 0)
		}
	}
	attr(syscall.RTA_DST, dst.AsSlice())
	attr(syscall.RTA_SRC, src.AsSlice())
	attr(27, []byte{proto}) // RTA_IP_PROTO, RTA_SPORT, RTA_DPORT
	attr(28, binary.BigEndian.AppendUint16(nil, key.local.Port()))
	attr(29, binary.BigEndian.AppendUint16(nil, key.peer.Port()))
	return msg
}

func lookupRoute(ctx context.Context, key flow, indexNames map[int]string) (string, string) {
	msg := routeRequest(key)
	if msg == nil {
		return "", ""
	}
	rows, err := network.NetlinkQuery(ctx, syscall.NETLINK_ROUTE, syscall.RTM_GETROUTE, syscall.RTM_NEWROUTE, false, msg)
	if unsupportedRTNL(err) {
		return route(ctx, system.Exec, key)
	}
	if err != nil || len(rows) != 1 {
		return "", ""
	}
	index, gateway := routeReply(rows[0], msg[0])
	if index <= 0 {
		return "", ""
	}
	if name := indexNames[int(index)]; name != "" {
		return name, gateway
	}
	// net.InterfaceByIndex would dump every link for each flow.
	link := make([]byte, syscall.SizeofIfInfomsg)
	binary.NativeEndian.PutUint32(link[4:], uint32(index))
	rows, err = network.NetlinkQuery(ctx, syscall.NETLINK_ROUTE, syscall.RTM_GETLINK, syscall.RTM_NEWLINK, false, link)
	if err != nil || len(rows) != 1 || len(rows[0]) < len(link) || binary.NativeEndian.Uint32(rows[0][4:]) != uint32(index) {
		return "", ""
	}
	a, err := network.NetlinkAttrs(rows[0][len(link):])
	name := rtnlString(a[syscall.IFLA_IFNAME])
	if err != nil || name == "" {
		return "", ""
	}
	return name, gateway
}

func routeReply(row []byte, family byte) (int32, string) {
	if len(row) < syscall.SizeofRtMsg || row[0] != family || row[7] != syscall.RTN_UNICAST && row[7] != syscall.RTN_LOCAL || binary.NativeEndian.Uint32(row[8:])&syscall.RTM_F_CLONED != 0 {
		return 0, ""
	}
	a, err := network.NetlinkAttrs(row[syscall.SizeofRtMsg:])
	// Reject multipath, nexthop objects (RTA_NH_ID) and cross-family RTA_VIA.
	if err != nil || a[syscall.RTA_MULTIPATH] != nil || a[30] != nil || a[18] != nil || len(a[syscall.RTA_OIF]) != 4 {
		return 0, ""
	}
	gateway := ""
	if data := a[syscall.RTA_GATEWAY]; data != nil {
		addr, ok := netip.AddrFromSlice(data)
		if !ok || addr.Is4() != (family == syscall.AF_INET) {
			return 0, ""
		}
		gateway = addr.String()
	}
	return int32(binary.NativeEndian.Uint32(a[syscall.RTA_OIF])), gateway
}
