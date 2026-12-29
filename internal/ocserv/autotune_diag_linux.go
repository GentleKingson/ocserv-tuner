package ocserv

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type diagSocket struct {
	local, peer                netip.AddrPort
	cookie                     string
	group                      uint64
	udp, established, fromProc bool
	info, cong, bbr            []byte
	at                         time.Time
}

// Keep even unusable sockets in the index: dropping an ambiguous UDP socket
// would turn it into evidence for TLS, or make another socket look unique.
type diagTable map[string]diagSocket

var errDiag = errors.New("cannot verify socket snapshot")

func (table diagTable) add(inode string, d diagSocket) error {
	key := "socket:[" + inode + "]"
	if _, exists := table[key]; exists {
		return errDiag
	}
	table[key] = d
	return nil
}

func (table diagTable) dump(ctx context.Context, proc string, family, proto byte) error {
	const sockDiagByFamily = 20
	var req [56]byte // inet_diag_req_v2
	req[0], req[1] = family, proto
	order := binary.NativeEndian
	if proto == syscall.IPPROTO_TCP {
		req[2] = 1<<1 | 1<<2 | 1<<3    // INET_DIAG_INFO, INET_DIAG_VEGASINFO/BBRINFO, INET_DIAG_CONG
		order.PutUint32(req[4:], 1<<1) // TCP_ESTABLISHED
	} else {
		order.PutUint32(req[4:], ^uint32(0))
	}
	rows, err := network.NetlinkQuery(ctx, syscall.NETLINK_INET_DIAG, sockDiagByFamily, sockDiagByFamily, true, req[:])
	at := time.Now() // This family's dump, not the later UDP/proc/occtl work.
	if proto == syscall.IPPROTO_UDP && (errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EPROTONOSUPPORT)) {
		return table.procDatagrams(proc, family)
	}
	if err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) < 72 || r[0] != family { // inet_diag_msg
			return errDiag
		}
		inode := order.Uint32(r[68:])
		if inode == 0 { // no file descriptor
			continue
		}
		attrs, err := network.NetlinkAttrs(r[72:])
		if err != nil {
			return errDiag
		}
		endpoint := func(ip, port int) netip.AddrPort {
			addr := netip.AddrFrom16([16]byte(r[ip:]))
			if family == syscall.AF_INET {
				addr = netip.AddrFrom4([4]byte(r[ip:]))
			}
			return netip.AddrPortFrom(addr, binary.BigEndian.Uint16(r[port:]))
		}
		d := diagSocket{local: endpoint(8, 4), peer: endpoint(24, 6), established: r[1] == 1, udp: proto == syscall.IPPROTO_UDP, info: attrs[2], cong: attrs[4], bbr: attrs[16], at: at}
		cookie := uint64(order.Uint32(r[44:])) | uint64(order.Uint32(r[48:]))<<32
		if cookie != 0 && cookie != ^uint64(0) {
			d.cookie = strconv.FormatUint(cookie, 16)
		}
		if cg := attrs[21]; len(cg) == 8 { // INET_DIAG_CGROUP_ID
			d.group = order.Uint64(cg)
		}
		if err := table.add(strconv.FormatUint(uint64(inode), 10), d); err != nil {
			return err
		}
	}
	return nil
}

func (d diagSocket) tcp(s *AutoSession) bool {
	// linux/tcp.h struct tcp_info through tcpi_bytes_retrans. Shorter
	// kernels cannot distinguish missing counters from actual zeroes.
	b, c := d.info, d.cong
	if len(b) < 216 || b[0] != 1 || len(c) < 2 || bytes.IndexByte(c, 0) != len(c)-1 {
		return false
	}
	order := binary.NativeEndian
	s.BBR = string(c) == "bbr\x00"
	mask := byte(1)
	if order.Uint16([]byte{0, 1}) == 1 { // big-endian bitfield
		mask = 0x80
	}
	s.AppLimited = b[7]&mask != 0
	s.RTT = time.Duration(order.Uint32(b[68:])) * time.Microsecond
	s.Retrans = uint64(order.Uint32(b[100:]))
	s.Acked = order.Uint64(b[120:])
	s.Segments = uint64(order.Uint32(b[136:]))
	s.Unsent = uint64(order.Uint32(b[144:]))
	s.DataSegments = uint64(order.Uint32(b[156:]))
	s.TCP = &TCPInfo{
		CAState: b[1], Unacked: order.Uint32(b[24:]), Cwnd: order.Uint32(b[80:]),
		BusyUS: order.Uint64(b[168:]), RwndUS: order.Uint64(b[176:]), SndbufUS: order.Uint64(b[184:]),
	}
	if minRTT := order.Uint32(b[148:]); minRTT > 0 && minRTT < ^uint32(0) {
		s.TCP.MinRTTUS = minRTT
	}
	if pr := order.Uint64(b[104:]); pr > 0 && pr <= ^uint64(0)/8 {
		s.TCP.PacingRateBPS = pr * 8
	}
	if dr := order.Uint64(b[160:]); dr > 0 && dr <= ^uint64(0)/8 {
		s.TCP.DeliveryRateBPS = dr * 8
	}
	if len(d.bbr) >= 12 {
		bw := uint64(order.Uint32(d.bbr[0:])) | uint64(order.Uint32(d.bbr[4:]))<<32
		if bw > 0 && bw <= ^uint64(0)/8 {
			s.TCP.BBRBwBPS = bw * 8
		}
		if s.TCP.MinRTTUS == 0 {
			if minRTT := order.Uint32(d.bbr[8:]); minRTT > 0 && minRTT < ^uint32(0) {
				s.TCP.MinRTTUS = minRTT
			}
		}
	}
	if len(b) >= 232 {
		s.TCP.SendWindow = new(order.Uint32(b[228:]))
	}
	if len(b) >= 242 {
		s.TCP.TotalRTO = new(order.Uint16(b[240:]))
	}
	s.RwndLimited = s.TCP.RwndUS / 1000 // legacy ss milliseconds
	sent, retrans := order.Uint64(b[200:]), order.Uint64(b[208:])
	if sent <= retrans || s.Acked == 0 || s.RTT == 0 || s.Segments == 0 {
		return false
	}
	s.Sent, s.TCPAt = sent-retrans, d.at
	return true
}

// Without UDP_DIAG, /proc/net/udp{,6} exposes addresses as native u32
// words, but no cookie or cgroup. Keep the old inode-based fallback.
func (table diagTable) procDatagrams(proc string, family byte) error {
	name, size := "udp", 4
	if family == syscall.AF_INET6 {
		name, size = "udp6", 16
	}
	raw, err := system.Read(filepath.Join(proc, "net", name))
	if err != nil {
		if size == 16 && os.IsNotExist(err) {
			// Only an IPv4-only kernel can safely omit this table.
			if _, e := os.Stat(filepath.Join(proc, "net/if_inet6")); os.IsNotExist(e) {
				return nil
			}
		}
		return errDiag
	}
	header, body, _ := strings.Cut(raw, "\n")
	if !strings.Contains(header, "local_address") || !strings.Contains(header, "inode") {
		return errDiag
	}
	if body == "" {
		return nil
	}
	endpoint := func(raw string) netip.AddrPort {
		host, port, _ := strings.Cut(raw, ":")
		b, err := hex.DecodeString(host)
		p, e := strconv.ParseUint(port, 16, 16)
		if err != nil || len(b) != size || e != nil {
			return netip.AddrPort{}
		}
		for i := 0; i < len(b); i += 4 {
			binary.NativeEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:]))
		}
		addr, _ := netip.AddrFromSlice(b)
		return netip.AddrPortFrom(addr, uint16(p))
	}
	for line := range strings.SplitSeq(body, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			return errDiag
		}
		ino, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil || strconv.FormatUint(ino, 10) != f[9] {
			return errDiag
		}
		if ino == 0 {
			continue
		}
		d := diagSocket{local: endpoint(f[1]), peer: endpoint(f[2]), established: f[3] == "01", udp: true, fromProc: true, cookie: "udp:" + f[9]}
		if !d.local.IsValid() || !d.peer.IsValid() || table.add(f[9], d) != nil {
			return errDiag
		}
	}
	return nil
}
