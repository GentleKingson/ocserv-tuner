package autotune

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

type flow struct {
	proto       string
	local, peer netip.AddrPort
}

func nextField(s string) (field, rest string) {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i == len(s) {
		return "", ""
	}
	j := i
	for j < len(s) && s[j] != ' ' && s[j] != '\t' {
		j++
	}
	return s[i:j], s[j:]
}

// Only accept an unambiguous reply tuple with accounting already enabled.
// Never turn on conntrack, load modules or generate packets to populate it.
func counters(raw string) map[flow]uint64 {
	return countersFor(raw, nil)
}

func countersFor(raw string, wantIPs map[string]struct{}) map[flow]uint64 {
	values := map[flow]uint64{}
	for line := range strings.SplitSeq(raw, "\n") {
		if line == "" {
			continue
		}
		_, rest := nextField(line) // l3proto
		_, rest = nextField(rest)  // l3num
		proto, rest := nextField(rest)
		if proto != "tcp" && proto != "udp" {
			continue
		}
		var tuples [4]netip.AddrPort
		nt := 0
		var count uint64
		for rest != "" {
			tok, r := nextField(rest)
			rest = r
			if !strings.HasPrefix(tok, "src=") {
				continue
			}
			dstTok, r := nextField(rest)
			sportTok, r := nextField(r)
			dportTok, r := nextField(r)
			_, r = nextField(r) // packets=
			bytesTok, r := nextField(r)
			if bytesTok == "" || !strings.HasPrefix(bytesTok, "bytes=") {
				break
			}
			srcStr := tok[4:]
			dstStr, okDst := strings.CutPrefix(dstTok, "dst=")
			if !okDst {
				break
			}
			if wantIPs != nil && nt == 0 {
				if _, ok := wantIPs[srcStr]; !ok {
					if _, ok2 := wantIPs[dstStr]; !ok2 {
						nt = -1
						break
					}
				}
			}
			src, a := netip.ParseAddr(srcStr)
			dst, b := netip.ParseAddr(dstStr)
			sportStr, okS := strings.CutPrefix(sportTok, "sport=")
			dportStr, okD := strings.CutPrefix(dportTok, "dport=")
			if a != nil || b != nil || !okS || !okD {
				break
			}
			sport, c := strconv.ParseUint(sportStr, 10, 16)
			dport, d := strconv.ParseUint(dportStr, 10, 16)
			n, e := strconv.ParseUint(bytesTok[6:], 10, 64)
			if c != nil || d != nil || e != nil {
				break
			}
			if nt+2 > len(tuples) {
				nt = -1
				break
			}
			tuples[nt] = netip.AddrPortFrom(src, uint16(sport))
			tuples[nt+1] = netip.AddrPortFrom(dst, uint16(dport))
			nt += 2
			count = n
			rest = r
		}
		if nt != 4 || tuples[0] != tuples[3] || tuples[1] != tuples[2] {
			continue
		}
		k := flow{proto, tuples[2], tuples[3]}
		if _, dup := values[k]; dup {
			count = 0
		}
		values[k] = count
	}
	return values
}

type queue struct {
	Dev, Kind, Handle              string
	Root                           bool
	ProfileOK                      bool `json:"-"`
	Bytes, Packets, Drops, Backlog *uint64
	Overlimits                     *uint64
	MemoryPeak                     *uint64 `json:"memory_used"` // sch_cake exports buffer_max_used
	MemoryLimit                    *uint64 `json:"memory_limit"`
	Options                        map[string]jsontext.Value
	Tins                           []struct {
		Bytes    *uint64 `json:"sent_bytes"` // CAKE accounts a tin on enqueue, the root on dequeue.
		ECNMarks *uint64 `json:"ecn_mark"`
		ACKDrops *uint64 `json:"ack_drops"`
		Average  *uint32 `json:"avg_delay_us"`
		Peak     *uint32 `json:"peak_delay_us"`
	}
}

func (q queue) capacity() uint64 {
	var rate uint64
	o := q.Options
	if q.Kind != "cake" || !q.Root || q.Bytes == nil || q.Handle == "" || string(o["raw"]) != "true" || string(o["ingress"]) != "false" ||
		string(o["overhead"]) != "0" || o["autorate"] != nil || o["mpu"] != nil && string(o["mpu"]) != "0" ||
		json.Unmarshal(o["bandwidth"], &rate) != nil || rate >= 1<<61 {
		return 0
	}
	return rate
}

func (q queue) metrics(s *Sample) {
	if !q.Root || q.Bytes == nil || q.Packets == nil || q.Drops == nil || q.Backlog == nil {
		return
	}
	s.QueueValid = true
	s.Queue = q.Kind + "/" + q.Handle
	s.CakeBPS = q.capacity() * 8
	s.Dequeued = *q.Bytes
	s.Packets, s.Drops, s.Backlog = *q.Packets, *q.Drops, *q.Backlog
	s.Overlimits, s.MemoryPeak, s.MemoryLimit = q.Overlimits, q.MemoryPeak, q.MemoryLimit
	if len(q.Tins) == 1 {
		s.TinBytes = q.Tins[0].Bytes
		s.ECNMarks, s.ACKDrops = q.Tins[0].ECNMarks, q.Tins[0].ACKDrops
	}
	if len(q.Tins) == 1 && q.Tins[0].Average != nil && q.Tins[0].Peak != nil {
		s.DelayValid = true
		s.Delay = time.Duration(*q.Tins[0].Average) * time.Microsecond
		s.Peak = time.Duration(*q.Tins[0].Peak) * time.Microsecond
	}
}

func route(ctx context.Context, run system.Command, key flow) (string, string) {
	// fibmatch exposes ECMP rather than the single nexthop chosen for a lookup.
	raw, err := run(ctx, "ip", "-j", "route", "get", "fibmatch", key.peer.Addr().String(), "from", key.local.Addr().String(), "ipproto", key.proto, "sport", strconv.Itoa(int(key.local.Port())), "dport", strconv.Itoa(int(key.peer.Port())))
	var rows []struct {
		Dev, Gateway   string
		Nexthops, Nhid jsontext.Value
	}
	if err != nil || json.Unmarshal(raw, &rows, json.MatchCaseInsensitiveNames(true)) != nil || len(rows) != 1 || rows[0].Nexthops != nil || rows[0].Nhid != nil {
		return "", ""
	}
	return rows[0].Dev, rows[0].Gateway
}

type linkStats struct {
	index          int
	mtu, tx, drops uint64
}

type reading struct {
	session          ocserv.AutoSession
	sample           Sample
	outer            uint64
	udpActive        bool
	udpState         string
	udpStart, udpEnd time.Time
	root             outlet
	skip             string
}

// Without PSI require two complete snapshots with no direct reclaim,
// swap-out or OOM kills. A missing or reset counter cannot imply quiet.
func (e *engine) quietVM(raw string) bool {
	previous := e.memory
	e.memory = nil
	var current [3]uint64
	for i, key := range []string{"pgscan_direct ", "pswpout ", "oom_kill "} {
		_, rest, ok := strings.Cut("\n"+raw, "\n"+key)
		value, _, _ := strings.Cut(rest, "\n")
		n, err := strconv.ParseUint(value, 10, 64)
		if !ok || err != nil {
			return false
		}
		current[i] = n
	}
	e.memory = &current
	return previous != nil && current == *previous
}

// iproute2 reports both the current and cumulative fq throttling counts
// as "throttled". Neither feeds the controller. Re-decode strictly after
// removing only the second top-level counter, including its leading comma.
func decodeFQ(row jsontext.Value, q *queue) error {
	d := jsontext.NewDecoder(bytes.NewReader(row), jsontext.AllowDuplicateNames(true))
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	seen := false
	for d.PeekKind() == '"' {
		start := d.InputOffset()
		name, err := d.ReadToken()
		if err != nil {
			return err
		}
		throttled := name.String() == "throttled"
		value, err := d.ReadValue()
		if err != nil {
			return err
		}
		if !throttled {
			continue
		}
		if _, err := strconv.ParseUint(string(value), 10, 64); err != nil {
			return err
		}
		if seen {
			clean := append(row[:start:start], row[d.InputOffset():]...)
			return json.Unmarshal(clean, q, json.MatchCaseInsensitiveNames(true))
		}
		seen = true
	}
	return jsontext.ErrDuplicateName
}

func decodeQueues(raw []byte) (map[string]queue, error) {
	var rows []jsontext.Value
	if json.Unmarshal(raw, &rows, jsontext.AllowDuplicateNames(true)) != nil || rows == nil {
		return nil, errors.New("cannot read queue statistics")
	}
	queues := map[string]queue{}
	for _, row := range rows {
		var q queue
		err := json.Unmarshal(row, &q, json.MatchCaseInsensitiveNames(true))
		if errors.Is(err, jsontext.ErrDuplicateName) {
			q = queue{}
			if decodeFQ(row, &q) == nil && q.Kind == "fq" {
				err = nil
			}
		}
		if err != nil {
			return nil, err
		}
		if !q.Root && (q.Kind == "ingress" || q.Kind == "clsact") {
			continue
		}
		if _, dup := queues[q.Dev]; dup {
			q = queue{Dev: q.Dev}
		}
		queues[q.Dev] = q
	}
	return queues, nil
}

func (e *engine) collect(ctx context.Context, service, socket string) ([]reading, error) {
	e.started = time.Now()
	e.live = nil
	e.sampleResources(ctx)
	sessions, err := e.sampler.Sessions(ctx, service, socket)
	if err != nil || len(sessions) == 0 {
		e.udp.stop()
		return nil, err
	}
	queues, links, queueAt, tunAt, err := readNetwork(ctx)
	if err != nil {
		return nil, err
	}
	indexNames := make(map[int]string, len(links))
	for name, l := range links {
		if l.index > 0 {
			indexNames[l.index] = name
		}
	}
	// Keep the link and conntrack snapshots adjacent, before route lookups.
	result := make([]reading, len(sessions))
	live := make(map[string]transaction.AutoLive, len(sessions))
	sessionDevs := make(map[string]struct{}, len(sessions))
	hasDTLS := false
	for i, s := range sessions {
		sessionDevs[s.Device] = struct{}{}
		if s.Protocol == "dtls" {
			hasDTLS = true
		}
		r := &result[i]
		r.session = s
		r.sample = Sample{At: s.TCPAt, TUNAt: tunAt, QueueAt: queueAt, Native: s.NativeBPS, RTT: s.RTT, Acked: s.Acked, Sent: s.Sent, Segments: s.DataSegments, Unsent: s.Unsent, Retrans: s.Retrans}
		q := queues[s.Device]
		q.metrics(&r.sample)
		link := links[s.Device]
		r.sample.MTU, r.sample.TX, r.sample.DeviceDrops = link.mtu, link.tx, link.drops
		if link.index != s.Index || link.mtu == 0 || link.mtu > 65535 {
			r.sample.QueueValid = false
		}
		if r.sample.QueueValid && q.Root && q.Kind == "cake" && q.Handle == "7f01:" && q.ProfileOK {
			live[s.Device] = transaction.AutoLive{
				Index:  link.index,
				Kind:   q.Kind,
				Handle: q.Handle,
				Rate:   q.capacity() * 8,
				Valid:  true,
			}
		}
	}
	e.live = live
	hasRoot := false
	for dev, q := range queues {
		if _, isSession := sessionDevs[dev]; isSession {
			continue
		}
		if q.capacity() > 0 {
			hasRoot = true
			break
		}
	}
	var counts map[flow]uint64
	if hasRoot || hasDTLS {
		if raw, err := system.Read("/proc/net/nf_conntrack"); err == nil {
			if time.Since(queueAt) <= maxSkew {
				wantIPs := make(map[string]struct{}, len(sessions)*2)
				for _, s := range sessions {
					if s.Local != "" {
						wantIPs[s.Local] = struct{}{}
					}
					if s.Peer != "" {
						wantIPs[s.Peer] = struct{}{}
					}
				}
				counts = countersFor(raw, wantIPs)
			}
		}
	}
	_, cakeErr := os.Stat("/sys/module/sch_cake")
	missingUDP := map[flow]*reading{}
	for i, s := range sessions {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r := &result[i]
		q := queues[s.Device]
		proto := "tcp"
		if s.Protocol == "dtls" {
			proto = "udp"
		}
		local, lerr := netip.ParseAddr(s.Local)
		peer, perr := netip.ParseAddr(s.Peer)
		if lerr == nil && perr == nil {
			key := flow{proto, netip.AddrPortFrom(local, s.LocalPort), netip.AddrPortFrom(peer, s.PeerPort)}
			r.outer = counts[key]
			if _, counted := counts[key]; !counted && proto == "udp" {
				if _, duplicate := missingUDP[key]; duplicate {
					missingUDP[key] = nil
				} else {
					missingUDP[key] = r
				}
			}
			if hasRoot && r.outer > 0 || proto == "tcp" && s.BBR {
				dev, gateway := lookupRoute(ctx, key, indexNames)
				root := queues[dev]
				if dev != "" && dev != s.Device {
					if id, err := network.TunnelIdentityAt("/", dev, links[dev].index); err == nil {
						r.sample.exit = id + "/" + gateway + "/" + root.Kind + "/" + root.Handle + "/" + strconv.FormatUint(root.capacity(), 10)
						if rate := root.capacity(); rate > 0 && r.outer > 0 {
							r.root = outlet{id + "/" + root.Handle, rate, *root.Bytes}
						}
					}
				}
			}
		}
		old := e.tracks[s.Device]
		t, prepared := e.prepared[s.Device]
		owned := prepared && t.Index == s.Index && t.Identity == s.Identity && q.Kind == "cake" && q.Handle == "7f01:"
		switch {
		case !s.NativeKnown:
			r.skip = "unknown native TX policy"
		case !r.sample.QueueValid:
			r.skip = "missing queue or TX counters"
		case proto == "tcp" && s.BBR && r.sample.exit == "":
			r.skip = "unverified route"
		case !owned && (q.Handle != "0:" || (q.Kind != "fq_codel" && q.Kind != "fq")):
			r.skip = "unsupported or custom queue"
		case e.prepared != nil && !owned:
			r.skip = "not prepared at connect"
		case cakeErr != nil:
			r.skip = "CAKE unavailable"
		case e.resources.Stop:
			r.skip = e.resources.Reason
		case !owned && (old == nil || old.skip != "" || old.session.Identity != s.Identity):
			image, err := network.ReadImplicitTunnelForPrepareAt(ctx, system.Exec, s.Device, "/")
			if err != nil || !image.Tunnel || image.Identity != s.Identity || image.Handle != "0:" || (image.Kind != "fq_codel" && image.Kind != "fq") {
				r.skip = "cannot restore queue or dependent filters"
			}
		}
	}
	e.udp.sample(ctx, missingUDP, e.tracks)
	return result, nil
}
