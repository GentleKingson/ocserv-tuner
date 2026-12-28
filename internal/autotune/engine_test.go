package autotune

import (
	"encoding/json/v2"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
)

func TestDeepSocketQueue(t *testing.T) {
	for _, limited := range []bool{false, true} {
		var e engine
		r := reading{session: ocserv.AutoSession{Device: "tun0", Protocol: "tls", BBR: true, NativeKnown: true}, sample: controlStart()}
		r.sample.RTT = 191 * time.Millisecond
		for i := 0; i <= 17; i++ {
			tickControl(&r.sample, 375000)
			r.sample.Unsent = 2000000
			// A worker burst crosses a one-second sampling boundary.
			if i == 15 {
				r.sample.Sent -= 150000
				r.sample.Unsent += 150000
			}
			if i == 16 {
				r.sample.Sent += 150000
			}
			if i == 8 {
				r.sample.TX += 120000
			}
			if i == 9 {
				r.sample.TX -= 120000
			}
			r.session.Sent, r.session.Unsent = r.sample.Sent, r.sample.Unsent
			if limited && i == 13 {
				r.session.RwndLimited++
			}
			views, targets := e.step(r.sample.At, []reading{r}, false)
			if i == 10 && (views[0].Candidate10BPS != 0 || views[0].ReferenceBPS != 3_000_000) {
				t.Fatal(views)
			}
			if i >= 2 && views[0].Protocol != "tls" || (i < 10 || limited && i >= 13) && len(targets) != 0 {
				t.Fatal(i, views, targets)
			}
			if (i >= 10 && (i < 13 || !limited)) && targets["tun0"].Rate != 2940000 {
				t.Fatal(views, targets)
			}
		}
	}
}

func TestIdleRestoresOwnedRoot(t *testing.T) {
	var e engine
	r := reading{session: ocserv.AutoSession{Device: "tun0", Protocol: "tls", BBR: true, NativeKnown: true}, sample: controlStart()}
	r.sample.Queue = "fq_codel/0:"
	r.sample.Unsent = 2_000_000
	for i := 0; i <= 13; i++ {
		tickControl(&r.sample, 375000)
		r.session.Sent, r.session.Unsent = r.sample.Sent, r.sample.Unsent
		_, targets := e.step(r.sample.At, []reading{r}, false)
		if i == 10 {
			if targets["tun0"].Rate != 2_940_000 {
				t.Fatal(targets)
			}
			r.sample.Queue = "cake/7f01:"
		}
	}
	r.sample.Unsent, r.session.Unsent = 0, 0
	for i := 1; i <= 5; i++ {
		r.sample.At = r.sample.At.Add(time.Second)
		views, targets := e.step(r.sample.At, []reading{r}, false)
		if i < 5 && (!targets["tun0"].Unlimited || !views[0].Unlimited) || i == 5 && len(targets) != 0 {
			t.Fatal(i, views, targets)
		}
	}
}

func TestPassiveUDPWithoutBudget(t *testing.T) {
	var e engine
	r := reading{session: ocserv.AutoSession{Device: "tun0", Protocol: "dtls", NativeKnown: true, BBR: true}, udpActive: true}
	for i, want := range []string{"unknown", "unknown", "dtls", "unknown", "fallback"} {
		r.sample.TX += 50000
		r.udpActive = i < 3
		if i == 4 {
			r.session.Sent += 51000
		}
		views, targets := e.step(time.Unix(int64(i), 0), []reading{r}, false)
		if views[0].Protocol != want || len(targets) != 0 || views[0].BudgetBPS != 0 {
			t.Fatal(i, views, targets)
		}
	}
}

func TestMissingPSI(t *testing.T) {
	const quiet = "pgscan_direct 34\npswpout 0\noom_kill 2"
	for _, change := range []string{"", "pgscan_direct 34\npswpout 0", strings.Replace(quiet, "34", "35", 1), strings.Replace(quiet, "0", "1", 1), strings.Replace(quiet, "2", "3", 1)} {
		var e engine
		if e.quietVM(quiet) || !e.quietVM(quiet) || e.quietVM(change) || e.quietVM(quiet) {
			t.Fatal(change)
		}
	}
}

func TestFQStatisticsAlongsideManagedTunnel(t *testing.T) {
	const fq = `{"kind":"fq","dev":"eth0","throttled":2,"highprio":0,"throttled":81}`
	const tunnel = `{"kind":"cake","dev":"vpns0","options":{"bandwidth":64000},"bytes":42}`
	queues, err := decodeQueues([]byte(`[` + fq + `,` + tunnel + `]`))
	if err != nil || queues["eth0"].Kind != "fq" || queues["vpns0"].Bytes == nil || *queues["vpns0"].Bytes != 42 {
		t.Fatal(queues, err)
	}
	for _, invalid := range []string{
		strings.Replace(fq, `"fq"`, `"cake"`, 1),
		strings.Replace(fq, `"highprio":0`, `"dev":"vpns0"`, 1),
		strings.Replace(fq, `"highprio":0`, `"throttled":5`, 1),
		strings.Replace(fq, `"throttled":81`, `"throttled":null`, 1),
		`{"kind":"fq","options":{"throttled":2,"throttled":81}}`,
		fq + `,` + strings.Replace(tunnel, `"bandwidth":`, `"bandwidth":1,"bandwidth":`, 1),
		fq + `,` + strings.Replace(tunnel, `"bytes":`, `"bytes":2,"bytes":`, 1),
	} {
		if _, err := decodeQueues([]byte(`[` + invalid + `]`)); err == nil {
			t.Fatal(invalid)
		}
	}
}

func TestReplyCountersAndRoot(t *testing.T) {
	const line = "ipv4 2 udp 17 110 src=192.0.2.3 dst=192.0.2.1 sport=3155 dport=443 packets=2 bytes=500 src=192.0.2.1 dst=192.0.2.3 sport=443 dport=3155 packets=6 bytes=6150 [ASSURED] mark=0 use=1"
	key := flow{"udp", netip.MustParseAddrPort("192.0.2.1:443"), netip.MustParseAddrPort("192.0.2.3:3155")}
	if counters(line)[key] != 6150 {
		t.Fatal("wrong direction")
	}
	for _, raw := range []string{line + "\n" + line, strings.Replace(line, "dst=192.0.2.1", "dst=192.0.2.5", 1), strings.Replace(line, "bytes=6150", "", 1)} {
		if counters(raw)[key] != 0 {
			t.Fatal("ambiguous or missing accounting")
		}
	}
	const fixed = `{"kind":"cake","handle":"1:","dev":"eth0","root":true,"options":{"raw":true,"ingress":false,"overhead":0,"bandwidth":375000},"bytes":42,"packets":4,"drops":1,"backlog":8,"overlimits":73,"memory_used":4096,"memory_limit":65536,"tins":[{"sent_bytes":114,"ecn_mark":3,"ack_drops":0,"avg_delay_us":12,"peak_delay_us":19}]}`
	for i, raw := range []string{fixed, strings.Replace(fixed, `"raw":true`, `"raw":false`, 1), strings.Replace(fixed, `"ingress":false`, `"autorate":"autorate-ingress","ingress":false`, 1), strings.Replace(fixed, "375000", `"unlimited"`, 1)} {
		var q queue
		if err := json.Unmarshal([]byte(raw), &q, json.MatchCaseInsensitiveNames(true)); err != nil {
			t.Fatal(err)
		}
		var s Sample
		q.metrics(&s)
		if i == 0 && s.CakeBPS != 3_000_000 || i != 0 && s.CakeBPS != 0 {
			t.Fatal(i, s.CakeBPS)
		}
		if s.TinBytes == nil || *s.TinBytes != 114 || s.Dequeued != 42 {
			t.Fatal(s.QueueStats, s.Dequeued)
		}
		if *s.ECNMarks != 3 || *s.ACKDrops != 0 || *s.Overlimits != 73 || *s.MemoryPeak != 4096 || *s.MemoryLimit != 65536 {
			t.Fatal(s.QueueStats)
		}
		if !s.DelayValid || s.Peak != 19*time.Microsecond || s.Delay != 12*time.Microsecond || s.Drops != 1 || (i == 0) != (q.capacity() == 375000) {
			t.Fatal(i, s, q.capacity())
		}
	}
}

func TestAccountWaterFilling(t *testing.T) {
	// 135 Mbps physical minus 10 Mbps unrelated, 4:5 encapsulation => 100 Mbps.
	start := time.Unix(30, 0)
	for _, trial := range []uint64{8_000_000, 0} {
		root := outlet{"wan", 16_875_000, 0}
		g := group{start: start, base: root}
		var list []*track
		for _, account := range []string{"A", "B", "B"} {
			m := &track{since: start, inner: 8_000_000, outer: 10_000_000, bound: true}
			m.session.Account = account
			list = append(list, m)
		}
		list[0].control.path = trial
		root.bytes = 36_250_000
		g.allocate(start.Add(5*time.Second), root, list, false)
		want := uint64(50_000_000)
		if trial != 0 {
			want = trial
		}
		if g.budget != 100_000_000 || list[0].fair != want || list[1].fair != (100_000_000-want)/2 || list[2].fair != list[1].fair {
			t.Fatal(g.budget, list[0].fair, list[1].fair, list[2].fair)
		}
		for _, m := range list {
			m.since = g.start
		}
		root.bytes *= 2
		g.allocate(start.Add(10*time.Second), root, list, true)
		if g.budget != 0 || list[0].fair != 0 || list[1].fair != 0 || list[2].fair != 0 {
			t.Fatal("pressure renewed fair caps")
		}
	}
}

func TestNativeShapingAfterTUN(t *testing.T) {
	for _, proto := range []string{"tls", "dtls"} {
		var e engine
		r := reading{session: ocserv.AutoSession{Protocol: proto, Device: "tun0", Identity: "tun", Worker: "worker", NativeKnown: true, NativeBPS: 320000, BBR: true}, sample: Sample{QueueValid: true, Queue: "fq_codel/0:", Native: 320000, RTT: time.Millisecond}}
		for i := 0; i < 40; i++ {
			r.sample.TX += 61680
			if proto == "tls" {
				r.session.Sent += 44730
				r.sample.Sent = r.session.Sent
				r.sample.Acked += 44730
				r.sample.Segments += 42
			} else {
				r.outer += 45948
			}
			r.sample.Packets += 60
			views, targets := e.step(time.Unix(int64(i), 0), []reading{r}, false)
			if len(targets) != 0 || views[0].EffectiveBPS != 320000 || views[0].BaselineUS != 0 || i >= 2 && views[0].Protocol != proto {
				t.Fatal(i, views, targets)
			}
		}
	}
}

func TestIndependentPaths(t *testing.T) {
	for _, addresses := range [][2]string{{"192.0.2.1", "198.51.100.5"}, {"198.51.100.5", "192.0.2.1"}, {}} {
		var e engine
		rows := make([]reading, 2)
		for i, dev := range []string{"slow", "fast"} {
			rows[i] = reading{session: ocserv.AutoSession{Device: dev, Identity: dev, Worker: dev, Protocol: "tls", BBR: true, NativeKnown: true, Peer: addresses[i]}, sample: controlStart()}
		}
		rows[0].sample.Unsent = 2_000_000
		for i := 0; i <= 12; i++ {
			for j := range rows {
				r := &rows[j]
				tickControl(&r.sample, []uint64{375000, 10000000}[j])
				r.session.Sent, r.session.Unsent = r.sample.Sent, r.sample.Unsent
				r.session.RTT = r.sample.RTT
			}
			views, targets := e.step(rows[0].sample.At, rows, false)
			if views[0].RTTDeltaUS != nil || views[1].FairBPS != 0 || targets["fast"].Rate != 0 {
				t.Fatal(i, views, targets)
			}
			if i == 12 && (len(targets) != 1 || targets["slow"].Rate != 2940000 || views[1].RTTDeltaUS == nil || *views[1].RTTDeltaUS != 0) {
				t.Fatal(views, targets)
			}
		}
	}
}

func TestMixedSessions(t *testing.T) {
	var live, preview engine
	start := time.Unix(100, 0)
	var rows []reading
	for i, device := range []string{"tun0", "tun1", "tun2"} {
		s := ocserv.AutoSession{Device: device, Index: i + 1, Identity: device, Worker: "worker", Account: "private-" + device, NativeKnown: true, Protocol: "tls", Peer: "192.0.2.5"}
		if i == 1 {
			s.Protocol = "dtls"
		}
		rows = append(rows, reading{session: s, root: outlet{identity: "wan", capacity: 125000}, sample: Sample{QueueValid: true, Queue: "fq_codel/0:", RTT: 100 * time.Millisecond}})
	}
	rows[2].root = outlet{}
	for i := 0; i <= 7; i++ {
		for j := range rows {
			r := &rows[j]
			r.sample.TX += 50000
			r.outer += 62500
			r.sample.Backlog = 100
			if j != 1 {
				r.session.Sent += 52000
			}
			if j != 2 {
				r.root.bytes += 125000
			}
		}
		at := start.Add(time.Duration(i) * time.Second)
		views, targets := live.step(at, rows, false)
		for j := range rows {
			rows[j].session.Peer = ""
		}
		readOnly, writes := preview.step(at, rows, true)
		if len(writes) != 0 || readOnly[0].EffectiveBPS != 0 || readOnly[0].FairBPS != views[0].FairBPS {
			t.Fatal("preview or address affected policy")
		}
		if i < 7 && len(targets) > 0 {
			t.Fatal("early write")
		}
		if i == 7 {
			if len(targets) != 2 || targets["tun0"].Rate != 400000 || targets["tun1"].Rate != 400000 || views[1].RTTUS != 0 || views[1].Protocol != "dtls" || views[2].FairBPS != 0 {
				t.Fatal(views, targets)
			}
			raw, err := json.Marshal(views)
			if err != nil || strings.Contains(string(raw), "private-") || strings.Contains(string(raw), "worker") {
				t.Fatal("identity exposed")
			}
		}
	}
	rows[0].session.Worker = "new"
	rows[1].sample.TX += 50000
	rows[1].session.Sent += 52000
	views, targets := live.step(start.Add(8*time.Second), rows, false)
	if len(targets) != 0 || views[1].Protocol != "fallback" || views[0].Protocol != "switching" {
		t.Fatal(views, targets)
	}
}
