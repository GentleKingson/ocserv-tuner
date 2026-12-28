package ocserv

import (
	"encoding/binary"
	"encoding/json/v2"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

var socketOwner = regexp.MustCompile(`,pid=([0-9]+),fd=([0-9]+)`)

func workerSockets(raw []byte) map[int][][]string {
	byPID := make(map[int][][]string)
	for line := range strings.SplitSeq(string(raw), "\n") {
		if !strings.Contains(line, "pid=") {
			continue
		}
		fields := strings.Fields(line)
		for _, owner := range socketOwner.FindAllStringSubmatch(line, -1) {
			pid, _ := strconv.Atoi(owner[1])
			byPID[pid] = append(byPID[pid], fields)
		}
	}
	return byPID
}

// Without UDP_DIAG, ss reads /proc and omits extended attributes. Match
// both endpoints to the live worker fd in its already verified namespace.
func procUDP(dir, fd string, local, peer netip.AddrPort) string {
	file := "udp"
	if local.Addr().Is6() {
		file = "udp6"
	}
	raw, err := system.Read(filepath.Join(dir, "net", file))
	if err != nil {
		return ""
	}
	endpoint := func(addr netip.AddrPort) string {
		var out strings.Builder
		for data := addr.Addr().AsSlice(); len(data) > 0; data = data[4:] {
			fmt.Fprintf(&out, "%08X", binary.NativeEndian.Uint32(data))
		}
		return fmt.Sprintf("%s:%04X", out.String(), addr.Port())
	}
	src, dst := endpoint(local), endpoint(peer)
	for line := range strings.SplitSeq(raw, "\n") {
		f := strings.Fields(line)
		if len(f) > 9 && f[1] == src && f[2] == dst && f[3] == "01" && f[9] != "0" && fd == "socket:["+f[9]+"]" {
			return "udp:" + f[9]
		}
	}
	return ""
}

// ss -H ... state established omits the state column. Check the socket
// inode via the live fd as well as its pid, cgroup, and both numeric IPs.
func (s *AutoSession) socket(u autoUser, dir, group string, f []string, udp bool) bool {
	if len(f) < 5 || len(f) == 5 && !udp || len(f) > 5 && !slices.Contains(f[5:], "cgroup:"+group) {
		return false
	}
	owner := socketOwner.FindStringSubmatch(f[4])
	if owner == nil || f[4] != `users:(("ocserv-worker",pid=`+strconv.Itoa(u.ID)+`,fd=`+owner[2]+`))` {
		return false
	}
	local, err := netip.ParseAddrPort(f[2])
	peer, e := netip.ParseAddrPort(f[3])
	if err != nil || e != nil || local.Port() == 0 || peer.Port() == 0 {
		return false
	}
	if !matchesEndpoint(local, u.Local) || !matchesEndpoint(peer, u.Peer) {
		return false
	}
	fd, err := os.Readlink(filepath.Join(dir, "fd", owner[2]))
	if err != nil {
		return false
	}
	var ino, cookie string
	for _, field := range f[5:] {
		key, value, _ := strings.Cut(field, ":")
		switch key {
		case "ino":
			ino = value
		case "sk":
			cookie = value
		}
	}
	n, err := strconv.ParseUint(cookie, 16, 64)
	if len(f) == 5 {
		cookie = procUDP(dir, fd, local, peer)
		if cookie == "" {
			return false
		}
	} else if err != nil || n == 0 || ino == "" || fd != "socket:["+ino+"]" {
		return false
	}
	s.Worker = cookie
	s.Peer, s.Local = peer.Addr().Unmap().String(), local.Addr().Unmap().String()
	s.PeerPort, s.LocalPort = peer.Port(), local.Port()
	return true
}

func matchesEndpoint(ep netip.AddrPort, raw string) bool {
	addr, err := netip.ParseAddr(raw)
	addr = addr.Unmap()
	return err == nil && ep.Port() != 0 && addr == ep.Addr().Unmap() && !addr.IsUnspecified() && !addr.IsMulticast() && addr.Zone() == ""
}

func (s *AutoSession) outer(u autoUser, dir, group string, tcp, udp [][]string, row []string) bool {
	if len(tcp) != 1 || !s.socket(u, dir, group, tcp[0], false) || !s.tcpInfo(tcp[0][5:]) {
		return false
	}
	var data *AutoSession
	if len(udp) == 1 && udp[0][0] == "ESTAB" {
		data = new(AutoSession)
		data.socket(u, dir, group, udp[0][1:], true)
	}
	s.classify(u, row, len(udp), data)
	return true
}

func (s *AutoSession) classify(u autoUser, row []string, udp int, data *AutoSession) {
	if row == nil || row[1] != u.Username || row[2] != u.Vhost || row[3] != u.Peer || row[5] != u.Device {
		return
	}
	// occtl's text fix_ciphersuite can also print (no-dtls) for an
	// unrecognized suite. Never let that override a populated JSON field.
	for key := range u.Other {
		if strings.Contains(strings.ToLower(key), "dtls") && key != "DTLS cipher" && key != "DTLS compression" {
			return
		}
	}
	raw, present := u.Other["DTLS cipher"]
	var cipher string
	noDTLS := row[7] == "(no-dtls)" && !present
	negotiated := present && json.Unmarshal(raw, &cipher) == nil && strings.HasPrefix(cipher, "(DTLS") && row[7] != "(no-dtls)" && strings.HasSuffix(cipher, row[7])
	switch {
	case noDTLS && udp == 0:
		s.Protocol = "tls"
	case negotiated && udp == 0:
		s.Protocol = "fallback"
	case negotiated && udp == 1 && data != nil:
		if data.Worker != "" {
			s.Worker += "/" + data.Worker
			s.PeerPort, s.LocalPort = data.PeerPort, data.LocalPort
			s.Protocol = "dtls"
		}
	case noDTLS || negotiated:
		s.Protocol = "switching"
	}
}

// iproute2 omits zero notsent, retrans and rwnd_limited counters. The
// latter is displayed in cumulative milliseconds followed by a percentage.
func (s *AutoSession) tcpInfo(fields []string) bool {
	seen := make(map[string]bool)
	var retransmitted uint64
	for _, field := range fields {
		key, value, _ := strings.Cut(field, ":")
		var dst *uint64
		switch key {
		case "bbr":
			// The optional bbr:(bw:...) detail is not the algorithm token.
			if field != "bbr" {
				continue
			}
			s.BBR = true
		case "app_limited":
			s.AppLimited = true
		case "bytes_acked":
			dst = &s.Acked
		case "bytes_sent":
			dst = &s.Sent
		case "bytes_retrans":
			dst = &retransmitted
		case "notsent":
			dst = &s.Unsent
		case "segs_out":
			dst = &s.Segments
		case "data_segs_out":
			dst = &s.DataSegments
		case "retrans":
			_, value, _ = strings.Cut(value, "/")
			dst = &s.Retrans
		case "rwnd_limited":
			var ok bool
			value, _, ok = strings.Cut(value, "ms")
			if !ok {
				return false
			}
			dst = &s.RwndLimited
		case "rtt":
			ms, _, ok := strings.Cut(value, "/")
			d, err := time.ParseDuration(ms + "ms")
			if !ok || err != nil || d <= 0 {
				return false
			}
			s.RTT = d
		default:
			continue
		}
		if seen[key] {
			return false
		}
		seen[key] = true
		if dst != nil {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				return false
			}
			*dst = n
		}
	}
	// Linux bytes_sent includes retransmits. Match only new TCP payload to TUN.
	if retransmitted >= s.Sent {
		return false
	}
	s.Sent -= retransmitted
	return s.Acked > 0 && s.Segments > 0 && s.RTT > 0
}
