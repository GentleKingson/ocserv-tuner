package ocserv

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

// AutoSession is an in-memory sample, not a report. Protocol is a candidate:
// the caller must confirm data activity and handle transitions across samples.
type AutoSession struct {
	Device, Identity                                               string
	Account, Worker, Peer, Local                                   string `json:"-"`
	LocalPort, PeerPort                                            uint16 `json:"-"`
	Protocol                                                       string
	Index                                                          int
	NativeKnown, BBR, AppLimited                                   bool
	NativeBPS, Acked, Unsent, Retrans, Segments, RwndLimited, Sent uint64
	DataSegments                                                   uint64
	RTT                                                            time.Duration
	TCPAt                                                          time.Time `json:"-"`
	TCP                                                            *TCPInfo
}

// TCPInfo is one immutable TCP_INFO snapshot. Older kernels may end the
// structure before the advertised window or the cumulative timeout count.
type TCPInfo struct {
	BusyUS, RwndUS, SndbufUS       uint64
	Unacked, Cwnd                  uint32
	CAState                        uint8
	SendWindow                     *uint32
	TotalRTO                       *uint16
	MinRTTUS                       uint32 `json:",omitzero"`
	DeliveryRateBPS, PacingRateBPS uint64 `json:",omitzero"`
	BBRBwBPS                       uint64 `json:",omitzero"`
}

func (s AutoSession) String() string   { return s.Protocol }
func (s AutoSession) GoString() string { return s.Protocol }

type autoUser struct {
	ID                      int
	Username, State, Device string
	Vhost                   string                    `json:"vhost"`
	Peer                    string                    `json:"Remote IP"`
	Local                   string                    `json:"Local Device IP"`
	TLS                     string                    `json:"TLS ciphersuite"`
	Connected               int64                     `json:"raw_connected_at"`
	Other                   map[string]jsontext.Value `json:",embed"`
}

// In ocserv 1.3.0 and 1.6.0 the control reply contains the worker's
// effective integer kB/s multiplied by 1000. common_info_cmd omits zero;
// bytes2human rounds MB/s and GB/s to tenths, losing the original limit.
func (u autoUser) nativeTX() (uint64, bool) {
	for key := range u.Other {
		if strings.Contains(strings.ToLower(key), "limit") && key != "Limit TX" && key != "Limit RX" {
			return 0, false
		}
	}
	raw, ok := u.Other["Limit TX"]
	if !ok {
		// Only interpret omission in a complete connected common_info reply.
		return 0, u.Connected > 0 && u.Other["DPD"].Kind() == '"' && u.Other["KeepAlive"].Kind() == '"' && u.Other["Restricted to routes"].Kind() == '"'
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return 0, false
	}
	if value == "1000 bytes/s" {
		return 8000, true
	}
	n, ok := strings.CutSuffix(value, ".0 kB/s")
	kb, err := strconv.ParseUint(n, 10, 16)
	if !ok || err != nil || kb < 2 || kb > 999 {
		return 0, false
	}
	return kb * 8000, true
}

// AutoSessions batches all control and socket queries for one local service.
// An unverified worker is omitted; failed queries invalidate the snapshot.
func AutoSessions(ctx context.Context, run system.Command, service, socket string) ([]AutoSession, error) {
	return autoSessions(ctx, run, service, socket, "/proc", network.TunnelLink)
}

// occtl 1.6.1 emits Routes twice during login (array then string). Only
// discard that row if its state and all other fields are unambiguous.
func pendingLogin(row jsontext.Value) bool {
	d := jsontext.NewDecoder(bytes.NewReader(row), jsontext.AllowDuplicateNames(true))
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return false
	}
	seen := make(map[string]jsontext.Kind)
	var state string
	for d.PeekKind() != '}' {
		key, err := d.ReadToken()
		if err != nil {
			return false
		}
		name := key.String()
		value, err := d.ReadValue()
		if err != nil || !value.IsValid() {
			return false
		}
		if prev, ok := seen[name]; ok && !(name == "Routes" && prev == '[' && value.Kind() == '"') {
			return false
		}
		seen[name] = value.Kind()
		if name == "State" && json.Unmarshal(value, &state) != nil {
			return false
		}
	}
	return state == "pre-auth"
}

func validInstance(service, socket string) bool {
	return strings.HasSuffix(service, ".service") && filepath.Base(service) == service && (socket == "" || filepath.IsAbs(socket))
}

func autoSessions(ctx context.Context, run system.Command, service, socket, proc string, link func(string) (int, string, error)) ([]AutoSession, error) {
	if !validInstance(service, socket) {
		return nil, errors.New("invalid local instance")
	}
	group, err := run(ctx, "systemctl", "show", "-p", "ControlGroup", "--value", "--", service)
	cgroup := strings.TrimSpace(string(group))
	if err != nil || !filepath.IsAbs(cgroup) || filepath.Base(cgroup) != service {
		return nil, errors.New("cannot verify service cgroup")
	}
	return collectSessions(ctx, run, socket, proc, cgroup, link, func() (outerLookup, error) {
		tcp, err := run(ctx, "ss", "-HtinpeO", "state", "established")
		at := time.Now()
		if err != nil {
			return nil, errors.New("cannot read TCP sockets")
		}
		udp, err := run(ctx, "ss", "-HunapeO")
		if err != nil {
			return nil, errors.New("cannot read UDP sockets")
		}
		tcps, udps := workerSockets(tcp), workerSockets(udp)
		return func(s *AutoSession, u autoUser, dir string, row []string) bool {
			s.TCPAt = at
			return s.outer(u, dir, cgroup, tcps[u.ID], udps[u.ID], row)
		}, nil
	})
}

type outerLookup func(*AutoSession, autoUser, string, []string) bool

func collectSessions(ctx context.Context, run system.Command, socket, proc, cgroup string, link func(string) (int, string, error), snapshot func() (outerLookup, error)) ([]AutoSession, error) {
	args := []string{"show", "users"}
	if socket != "" {
		args = append([]string{"--socket-file", socket}, args...)
	}
	raw, err := run(ctx, "occtl", append([]string{"--json"}, args...)...)
	var rows []jsontext.Value
	if err != nil || len(raw) > 4<<20 || json.Unmarshal(raw, &rows, jsontext.AllowDuplicateNames(true)) != nil || rows == nil {
		return nil, errors.New("cannot verify occtl users")
	}
	var users []autoUser
	for _, row := range rows {
		var u autoUser
		if err := json.Unmarshal(row, &u); err != nil {
			if errors.Is(err, jsontext.ErrDuplicateName) && pendingLogin(row) {
				continue
			}
			return nil, errors.New("cannot verify occtl users")
		}
		users = append(users, u)
	}
	if len(users) == 0 {
		return nil, nil
	}
	starts := make(map[int]string)
	devices := make(map[string]int)
	for _, u := range users {
		devices[u.Device]++
		if _, found := starts[u.ID]; found || u.ID <= 0 {
			starts[u.ID] = ""
			continue
		}
		starts[u.ID] = workerStart(filepath.Join(proc, strconv.Itoa(u.ID)))
	}
	table, err := run(ctx, "occtl", args...)
	if err != nil {
		return nil, errors.New("cannot verify occtl protocols")
	}
	text := make(map[int][]string)
	for line := range strings.SplitSeq(string(table), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		id, e := strconv.Atoi(f[0])
		if e != nil {
			continue
		}
		if _, found := text[id]; found || len(f) != 9 || f[8] != "connected" {
			f = nil
		}
		text[id] = f
	}
	outer, err := snapshot()
	if err != nil {
		return nil, err
	}
	var sessions []AutoSession
	for _, u := range users {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		start := starts[u.ID]
		if start == "" || u.State != "connected" || u.TLS == "" || devices[u.Device] != 1 || u.Device == "" ||
			u.Username == "" || u.Username == "(none)" || u.Vhost == "" || u.Vhost == "unknown" || strings.ContainsAny(u.Vhost+u.Username, "\x00\r\n") {
			continue
		}
		pid := strconv.Itoa(u.ID)
		dir := filepath.Join(proc, pid)
		s := AutoSession{Device: u.Device, Account: u.Vhost + "\x00" + u.Username, Protocol: "unknown"}
		s.Index, s.Identity, err = link(u.Device)
		if err != nil || s.Index <= 0 || s.Identity == "" || !workerTunnel(proc, dir, cgroup, u.Device) {
			continue
		}
		if !outer(&s, u, dir, text[u.ID]) || workerStart(dir) != start {
			continue
		}
		s.Worker = pid + "/" + start + "/" + s.Worker
		s.NativeBPS, s.NativeKnown = u.nativeTX()
		sessions = append(sessions, s)
	}
	return sessions, nil
}

func workerStart(dir string) string {
	stat, err := system.Read(filepath.Join(dir, "stat"))
	// comm may contain spaces and parentheses; starttime is field 22.
	end := strings.LastIndexByte(stat, ')')
	f := strings.Fields(stat[end+1:])
	if err != nil || end < 0 || len(f) < 20 {
		return ""
	}
	if n, err := strconv.ParseUint(f[19], 10, 64); err != nil || n == 0 {
		return ""
	}
	return f[19]
}

func workerTunnel(proc, dir, group, device string) bool {
	ns, err := os.Readlink(filepath.Join(proc, "self/ns/net"))
	workerNS, e := os.Readlink(filepath.Join(dir, "ns/net"))
	if err != nil || e != nil || ns != workerNS {
		return false
	}
	groups, err := system.Read(filepath.Join(dir, "cgroup"))
	if err != nil || !slices.Contains(strings.Split(groups, "\n"), "0::"+group) {
		return false
	}
	dir = filepath.Join(dir, "fdinfo")
	fds, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	found := false
	for _, fd := range fds {
		info, err := system.Read(filepath.Join(dir, fd.Name()))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false
		}
		for line := range strings.SplitSeq(info, "\n") {
			if strings.HasPrefix(line, "iff:") {
				if found || line != "iff:\t"+device {
					return false
				}
				found = true
			}
		}
	}
	return found
}
