package autotune

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"syscall"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func nla(kind uint16, parts ...[]byte) []byte {
	b := binary.NativeEndian.AppendUint16(make([]byte, 2), kind)
	for _, p := range parts {
		b = append(b, p...)
	}
	binary.NativeEndian.PutUint16(b, uint16(len(b)))
	return append(b, make([]byte, -len(b)&3)...)
}

func u32(n uint32) []byte { return binary.NativeEndian.AppendUint32(nil, n) }
func u64(n uint64) []byte { return binary.NativeEndian.AppendUint64(nil, n) }

func TestRTNLNetwork(t *testing.T) {
	link := bytes.Join([][]byte{u32(0), u32(7), u64(0), nla(3, []byte("tun7\x00")), nla(4, u32(1380)),
		nla(23, make([]byte, 24), u64(1<<41), make([]byte, 24), u64(12), make([]byte, 136))}, nil)
	tin := nla(1, nla(1), nla(12, u64(123)), nla(1), nla(3, u64(1<<40+321)), nla(6, u32(0)), nla(8, u32(42)), nla(18, u32(99)), nla(19, u32(77)))
	app := nla(4, nla(2, u64(789)), nla(3, u32(65536)), nla(4, u32(4096)), nla(10, tin))
	stats := nla(7|0x8000, app, nla(1, u64(1<<40), u32(9)), nla(8, u64(1<<32+9)), nla(3, u32(1), u32(2), u32(3), u32(4), u32(5)))
	opts := nla(2, nla(2, u64(375000)), nla(4, u32(0)), nla(6, u32(0)), nla(9, u32(0)), nla(12, u32(0)), nla(14, u32(0)), nla(15, u32(0)))
	root := bytes.Join([][]byte{u32(0), u32(7), u32(0x7f010000), u32(0xffffffff), u32(0), nla(1, []byte("cake\x00")), opts, stats}, nil)
	queues, links, err := decodeNetwork([][]byte{root}, [][]byte{link})
	if err != nil || links["tun7"] != (linkStats{index: 7, mtu: 1380, tx: 1 << 41, drops: 12}) {
		t.Fatal(links, err)
	}
	var s Sample
	queues["tun7"].metrics(&s)
	if !s.QueueValid || s.Queue != "cake/7f01:" || s.CakeBPS != 3000000 || s.TinBytes == nil || *s.TinBytes != 1<<40+321 || s.Dequeued != 1<<40 || s.Packets != 1<<32+9 || s.Backlog != 2 || s.Drops != 3 || *s.Overlimits != 5 ||
		*s.MemoryLimit != 65536 || *s.MemoryPeak != 4096 || *s.ACKDrops != 0 || *s.ECNMarks != 42 || !s.DelayValid || s.Delay != 77*time.Microsecond || s.Peak != 99*time.Microsecond {
		t.Fatal(s)
	}
	ingress := bytes.Clone(root)
	copy(ingress[12:16], u32(0xfffffff1))
	if q2, _, err := decodeNetwork([][]byte{root, ingress}, [][]byte{link}); err != nil || q2["tun7"].capacity() != 375000 {
		t.Fatalf("TC_H_INGRESS discarded root CAKE: %+v %v", q2["tun7"], err)
	}
	child := bytes.Clone(root)
	clear(child[12:16])
	for _, rows := range [][][]byte{{root, child}, {child, root}, {root, root, root}, {root[:len(root)-1]}, {append(bytes.Clone(root), opts...)}, {append(bytes.Clone(root), nla(8)...)}} {
		queues, _, _ := decodeNetwork(rows, [][]byte{link})
		if queues["tun7"].capacity() != 0 {
			t.Fatal("accepted ambiguous or malformed root")
		}
	}
	if _, _, err := decodeNetwork(nil, [][]byte{link, link}); err == nil {
		t.Fatal("accepted duplicate link")
	}
	for _, tins := range [][]byte{nla(10, tin, tin), nla(10, tin, nla(2, nla(6, u32(2)))), nla(10, nla(1, nla(8, u32(1)), nla(8, u32(2)))), nla(10, nla(2, nla(6, u32(1))))} {
		var q queue
		decodeCakeStats(tins, &q)
		if len(q.Tins) != 0 {
			t.Fatal("accepted ambiguous tin")
		}
	}
}

func TestRTNLCakeBudget(t *testing.T) {
	fields := [][]byte{nla(2, u64(375000)), nla(4, u32(0)), nla(6, u32(0)), nla(9, u32(0)), nla(12, u32(0)), nla(14, u32(0)), nla(15, u32(0))}
	for i, field := range fields {
		changed := bytes.Clone(field)
		if i == 0 {
			copy(changed[4:], u64(1<<61))
		} else {
			copy(changed[4:], u32(1))
		}
		for _, replacement := range [][]byte{nil, bytes.Repeat(field, 2), field[:4], changed} {
			fields[i] = replacement
			q := queue{Kind: "cake", Root: true, Handle: "1:", Bytes: new(uint64), Options: cakeBudget(bytes.Join(fields, nil))}
			if q.capacity() != 0 {
				t.Fatalf("accepted changed field %x as %x", field, replacement)
			}
			fields[i] = field
		}
	}
	if cakeBudget(append(bytes.Join(fields, nil), nla(99, u32(0))...)) != nil {
		t.Fatal("accepted unknown option")
	}
}

func TestRTNLCakeTunnelProfile(t *testing.T) {
	fullOpts := func(overrides map[uint16][]byte) []byte {
		base := map[uint16][]byte{
			2:  u64(375000),  // BASE_RATE64
			3:  u32(3),       // DIFFSERV_MODE = besteffort
			4:  u32(0),       // ATM = none
			5:  u32(4),       // FLOW_MODE = flows
			6:  u32(0),       // OVERHEAD = 0
			7:  u32(200000),  // RTT = 200ms
			9:  u32(0),       // AUTORATE = 0
			10: u32(8 << 20), // MEMORY = 8MiB
			11: u32(0),       // NAT = 0
			12: u32(0),       // RAW = 0
			13: u32(0),       // WASH = 0
			14: u32(0),       // MPU = 0
			15: u32(0),       // INGRESS = 0
			16: u32(0),       // ACK_FILTER = disabled
			17: u32(1),       // SPLIT_GSO = true
			18: u32(0),       // FWMARK = 0
		}
		for k, v := range overrides {
			if v == nil {
				delete(base, k)
			} else {
				base[k] = v
			}
		}
		var out []byte
		for k := uint16(1); k <= 20; k++ {
			if v, ok := base[k]; ok {
				out = append(out, nla(k, v)...)
			}
		}
		return out
	}
	if !cakeTunnelProfile(fullOpts(nil)) {
		t.Fatal("rejected valid 200ms/8MiB TUN CAKE profile")
	}
	if !cakeTunnelProfile(fullOpts(map[uint16][]byte{7: u32(100000), 10: nil, 18: nil})) {
		t.Fatal("rejected valid pre-upgrade 100ms TUN CAKE profile")
	}
	if !cakeTunnelProfile(fullOpts(map[uint16][]byte{8: u32(10000)})) {
		t.Fatal("rejected valid matching target=10ms")
	}
	for name, mod := range map[string]map[uint16][]byte{
		"diffserv4":        {3: u32(1)},
		"missing diffserv": {3: nil},
		"flowmode triple":  {5: u32(7)},
		"rtt 300ms":        {7: u32(300000)},
		"mismatched tgt":   {8: u32(5000)},
		"memlimit 16MiB":   {10: u32(16 << 20)},
		"nat enabled":      {11: u32(1)},
		"wash enabled":     {13: u32(1)},
		"ack-filter":       {16: u32(1)},
		"split_gso off":    {17: u32(0)},
		"fwmark nonzero":   {18: u32(1)},
	} {
		if cakeTunnelProfile(fullOpts(mod)) {
			t.Fatalf("accepted tampered profile %s", name)
		}
	}
	link := bytes.Join([][]byte{u32(0), u32(7), u64(0), nla(3, []byte("tun7\x00")), nla(4, u32(1380)),
		nla(23, make([]byte, 24), u64(1000), make([]byte, 24), u64(0), make([]byte, 136))}, nil)
	tin := nla(1, nla(3, u64(100)), nla(6, u32(0)), nla(8, u32(0)), nla(18, u32(10)), nla(19, u32(5)))
	app := nla(4, nla(3, u32(8<<20)), nla(4, u32(0)), nla(10, tin))
	stats := nla(7|0x8000, app, nla(1, u64(100), u32(1)), nla(3, u32(0), u32(0), u32(0), u32(0), u32(0)))
	validRoot := bytes.Join([][]byte{u32(0), u32(7), u32(0x7f010000), u32(0xffffffff), u32(0), nla(1, []byte("cake\x00")), nla(2, fullOpts(nil)), stats}, nil)
	qs, _, err := decodeNetwork([][]byte{validRoot}, [][]byte{link})
	if err != nil || !qs["tun7"].ProfileOK || qs["tun7"].capacity() != 375000 {
		t.Fatalf("expected ProfileOK=true for valid TUN CAKE root: %+v %v", qs["tun7"], err)
	}
	badRoot := bytes.Join([][]byte{u32(0), u32(7), u32(0x7f010000), u32(0xffffffff), u32(0), nla(1, []byte("cake\x00")), nla(2, fullOpts(map[uint16][]byte{3: u32(1)})), stats}, nil)
	qs, _, err = decodeNetwork([][]byte{badRoot}, [][]byte{link})
	if err != nil || qs["tun7"].ProfileOK || qs["tun7"].Options == nil {
		t.Fatalf("expected ProfileOK=false on diffserv4 drift: %+v %v", qs["tun7"], err)
	}
}

func TestRTNLRoute(t *testing.T) {
	for _, key := range []flow{
		{"tcp", netip.MustParseAddrPort("192.0.2.1:443"), netip.MustParseAddrPort("192.0.2.2:54321")},
		{"udp", netip.MustParseAddrPort("[2001:db8::1]:443"), netip.MustParseAddrPort("[2001:db8::2]:54321")},
	} {
		msg := routeRequest(key)
		a, err := network.NetlinkAttrs(msg[12:])
		proto := map[string]byte{"tcp": 6, "udp": 17}[key.proto]
		if err != nil || binary.NativeEndian.Uint32(msg[8:]) != 0x2000 || msg[1] != byte(key.peer.Addr().BitLen()) || msg[2] != msg[1] || !bytes.Equal(a[1], key.peer.Addr().AsSlice()) || !bytes.Equal(a[2], key.local.Addr().AsSlice()) || !bytes.Equal(a[27], []byte{proto}) || !bytes.Equal(a[28], []byte{1, 187}) || !bytes.Equal(a[29], []byte{212, 49}) {
			t.Fatalf("invalid lookup %x", msg)
		}
		row := make([]byte, 12)
		row[0], row[7] = msg[0], syscall.RTN_UNICAST
		row = append(row, nla(4, u32(7))...)
		if id, gw := routeReply(append(row, nla(5, key.peer.Addr().AsSlice())...), msg[0]); id != 7 || gw != key.peer.Addr().String() {
			t.Fatal(id, gw)
		}
		for _, extra := range [][]byte{nla(9), nla(30, u32(1)), nla(4, u32(7)), nla(5, []byte{1}), nla(18), {1}} {
			if id, gw := routeReply(append(row, extra...), msg[0]); id != 0 || gw != "" {
				t.Fatal("ambiguous route", extra)
			}
		}
	}
}

func TestRTNLKernel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, _, err := readNetwork(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	start := time.Now()
	q, l, qt, lt, err := readNetwork(t.Context())
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skip(err)
	}
	if err != nil || qt.Before(start) || lt.Before(qt) || lt.After(time.Now()) {
		t.Fatal(qt, lt, err)
	}
	t.Run("tc-sysfs", func(t *testing.T) {
		old, links, _, _, err := legacyNetwork(t.Context())
		if err != nil || links["lo"].index == 0 {
			t.Skip("tc/sysfs unavailable", err)
		}
		got, want := l["lo"], links["lo"]
		if got.index != want.index || got.mtu != want.mtu || got.tx > want.tx || got.drops > want.drops ||
			q["lo"].Kind != old["lo"].Kind || q["lo"].Handle != old["lo"].Handle || (q["lo"].Bytes == nil) != (old["lo"].Bytes == nil) {
			t.Fatal("loopback disagrees with tc/sysfs", got, want)
		}
	})
	for _, addr := range []string{"127.0.0.1", "::1"} {
		t.Run(addr, func(t *testing.T) {
			ip := netip.MustParseAddr(addr)
			key := flow{"tcp", netip.AddrPortFrom(ip, 443), netip.AddrPortFrom(ip, 54321)}
			dev, gateway := route(t.Context(), system.Exec, key)
			if dev == "" {
				t.Skip("ip route get fibmatch unavailable")
			}
			if got, gw := lookupRoute(t.Context(), key, nil); got != dev || gw != gateway {
				t.Fatal(addr, got, gw, dev, gateway)
			}
			indexNames := map[int]string{}
			for name, st := range l {
				indexNames[st.index] = name
			}
			if got, gw := lookupRoute(t.Context(), key, indexNames); got != dev || gw != gateway {
				t.Fatal(addr, got, gw, dev, gateway)
			}
		})
	}
}
