package network

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

const unlimitedRate = (1<<32 - 1) * 8 // tc exposes ~0U bytes/s as unlimited.

type QueueImage struct {
	Device                    string
	Index                     int
	Identity                  string
	MTU                       uint64 `json:",omitempty"`
	Tunnel                    bool   `json:",omitempty"`
	Kind                      string
	Handle                    string
	Options                   map[string]uint64
	External, Children        bool
	Classes, Filters, Ingress json.RawMessage
}

func (q QueueImage) Value() string {
	if q.Kind == "fq" && q.Options["maxrate"] > 0 {
		return fmt.Sprintf("fq maxrate %d", q.Options["maxrate"])
	}
	if q.Kind == "cake" {
		if rate, ok := q.Options["bandwidth"]; ok && rate == 0 {
			return "cake unlimited"
		}
		return fmt.Sprintf("cake %d", q.Options["bandwidth"])
	}
	return q.Kind
}

func (q QueueImage) SameDevice(o QueueImage) bool {
	return q.Index == o.Index && q.Device == o.Device && q.Identity == o.Identity && q.Tunnel == o.Tunnel && q.MTU == o.MTU
}

func (q QueueImage) Equal(o QueueImage) bool {
	return q.SameDevice(o) && q.Kind == o.Kind && q.Handle == o.Handle && reflect.DeepEqual(q.Options, o.Options)
}

func Rebuild(q QueueImage) ([][]string, error) {
	if q.Index <= 0 || q.Device == "" || q.Identity == "" || strings.HasPrefix(q.Device, "ifb") || strings.ContainsAny(q.Device, "/ \t\n") || q.External || q.Children {
		return nil, fmt.Errorf("unsupported queue ownership or hierarchy")
	}
	for _, raw := range []json.RawMessage{q.Classes, q.Filters, q.Ingress} {
		if len(raw) == 0 {
			return nil, fmt.Errorf("missing queue evidence")
		} else {
			var items []json.RawMessage
			if json.Unmarshal(raw, &items) != nil || items == nil || len(items) > 0 {
				return nil, fmt.Errorf("queue has dependent objects")
			}
		}
	}
	if q.Tunnel {
		if q.Handle == "0:" && q.Kind == "fq_codel" {
			// A TUN can acquire its implicit root at the initial 1500-byte
			// MTU before ocserv negotiates the session MTU.
			quantum := q.Options["quantum"]
			if q.MTU == 0 || q.MTU > 65535 || quantum != q.MTU && quantum != 1500 {
				return nil, fmt.Errorf("%s: cannot restore default fq_codel quantum %d with current MTU %d", q.Device, quantum, q.MTU)
			}
			if !maps.Equal(q.Options, defaultCodel(quantum)) {
				return nil, fmt.Errorf("unsupported default fq_codel options")
			}
			// Deleting the trial root restores the kernel default, including its zero handle.
			return [][]string{{"qdisc", "del", "dev", q.Device, "root"}}, nil
		}
		if q.Kind == "cake" {
			if q.Handle != "7f01:" || q.Options["bandwidth"]%8 != 0 {
				return nil, fmt.Errorf("unsupported tunnel CAKE handle or rate")
			}
		} else if q.Kind != "fq" || q.Handle == "" || q.Handle == "0:" {
			return nil, fmt.Errorf("unsupported tunnel root")
		}
	}
	args := []string{"qdisc", "replace", "dev", q.Device, "root"}
	if q.Handle != "" && q.Handle != "0:" {
		if !strings.HasSuffix(q.Handle, ":") || strings.Trim(strings.TrimSuffix(q.Handle, ":"), "0123456789abcdef") != "" {
			return nil, fmt.Errorf("unsupported handle")
		}
		args = append(args, "handle", q.Handle)
	}
	args = append(args, q.Kind)
	allowed := map[string][]string{"fq": {"limit", "flow_limit", "quantum", "initial_quantum"}, "fq_codel": {"limit", "flows", "quantum", "target", "interval", "memory_limit", "ecn"}, "cake": {"bandwidth"}}
	if q.Tunnel && q.Kind == "fq" {
		allowed["fq"] = append(allowed["fq"], "maxrate")
	}
	keys, ok := allowed[q.Kind]
	_, hasRate := q.Options["bandwidth"]
	if !ok || q.Kind == "cake" && !hasRate {
		return nil, fmt.Errorf("unsupported queue")
	}
	for k := range q.Options {
		if !slices.Contains(keys, k) {
			return nil, fmt.Errorf("unsupported option %s", k)
		}
	}
	for _, k := range keys {
		n, ok := q.Options[k]
		if !ok {
			continue
		}
		if q.Tunnel && k == "bandwidth" && n == 0 {
			args[1] = "change"
			return [][]string{append(args, "unlimited")}, nil
		}
		if k == "ecn" && n <= 1 {
			args = append(args, []string{"noecn", "ecn"}[n])
			continue
		}
		if n == 0 || k == "ecn" || k == "maxrate" && (n%8 != 0 || n >= unlimitedRate) {
			return nil, fmt.Errorf("invalid option %s", k)
		}
		unit := map[string]string{"target": "us", "interval": "us", "bandwidth": "bit", "maxrate": "bit"}[k]
		args = append(args, k, strconv.FormatUint(n, 10)+unit)
	}
	if q.Tunnel && q.Kind == "cake" {
		args = append(args, "besteffort", "flows", "rtt", "200ms", "memlimit", "8388608")
	}
	if q.Tunnel && q.Kind == "fq" && q.Options["maxrate"] == 0 {
		// fq retains the previous limit when maxrate is omitted.
		args = append(args, "maxrate", strconv.FormatUint(unlimitedRate, 10)+"bit")
	}
	return [][]string{args}, nil
}

func ReadQueue(ctx context.Context, run system.Command, dev string) (QueueImage, error) {
	return ReadQueueAt(ctx, run, dev, "/")
}

func ReadQueueAt(ctx context.Context, run system.Command, dev, root string) (QueueImage, error) {
	return ReadQueueForUndoAt(ctx, run, dev, root, 0, 0)
}

// ReadImplicitTunnelForPrepareAt reads an unused TUN root for connect-time CAKE
// preparation, accepting either implicit fq_codel 0: or implicit fq 0: when it
// matches /proc/sys/net/core/default_qdisc.
func ReadImplicitTunnelForPrepareAt(ctx context.Context, run system.Command, dev, root string) (QueueImage, error) {
	return readQueueForUndoAt(ctx, run, dev, root, 0, 0, true)
}

// ReadQueueForUndoAt also recognizes an implicit root at a journaled quantum
// after another MTU negotiation. Keep the actual link MTU in the result.
func ReadQueueForUndoAt(ctx context.Context, run system.Command, dev, root string, original, undoMTU uint64) (QueueImage, error) {
	return readQueueForUndoAt(ctx, run, dev, root, original, undoMTU, false)
}

func readQueueForUndoAt(ctx context.Context, run system.Command, dev, root string, original, undoMTU uint64, allowImplicitFQ bool) (QueueImage, error) {
	var q QueueImage
	if dev == "" || dev == "." || dev == ".." || strings.Contains(dev, "/") {
		return q, fmt.Errorf("invalid device")
	}
	raw, e := run(ctx, "ip", "-j", "-d", "link", "show", "dev", dev)
	if e != nil {
		return q, e
	}
	var links []struct {
		Ifindex         int
		Ifname, Address string
		MTU             uint64
		LinkType        string `json:"link_type"`
		Info            struct {
			Kind string          `json:"info_kind"`
			Data json.RawMessage `json:"info_data"`
		} `json:"linkinfo"`
	}
	if json.Unmarshal(raw, &links) != nil || len(links) != 1 || links[0].Ifname != dev {
		return q, fmt.Errorf("unknown device")
	}
	q.Device = dev
	q.Index = links[0].Ifindex
	q.Identity = links[0].Address
	link := links[0]
	if link.Info.Kind == "tun" {
		var data struct{ Type string }
		if json.Unmarshal(link.Info.Data, &data) != nil || data.Type != "tun" || link.LinkType != "none" || link.MTU == 0 || link.MTU > 65535 {
			return q, fmt.Errorf("unsupported tunnel")
		}
		q.Tunnel = true
		q.MTU = link.MTU
		q.Identity, e = tunnelIdentity(root, dev, q.Index)
		if e != nil {
			return q, e
		}
	}
	var legacyClasses string
	for _, probe := range []struct {
		kind, scope string
		out         *json.RawMessage
	}{{"class", "", &q.Classes}, {"filter", "root", &q.Filters}, {"filter", "ingress", &q.Ingress}} {
		args := []string{"-j", probe.kind, "show", "dev", dev}
		if probe.scope != "" {
			args = append(args, probe.scope)
		}
		data, e := run(ctx, "tc", args...)
		if e != nil {
			return q, e
		}
		// Older iproute2 (<= 6.6, including Ubuntu 24.04 / Debian 12) lacks JSON
		// output for class dumps: it emits nothing when empty or plain-text
		// "class ..." lines directly even when -j is passed.
		if probe.kind == "class" {
			trimmed := bytes.TrimSpace(data)
			if len(trimmed) == 0 {
				plain, err := run(ctx, "tc", args[1:]...)
				if err != nil {
					return q, err
				}
				legacyClasses = strings.TrimSpace(string(plain))
				data = []byte("[]")
			} else if bytes.HasPrefix(trimmed, []byte("class ")) {
				legacyClasses = string(trimmed)
				data = []byte("[]")
			}
		}
		*probe.out = data
	}
	raw, e = run(ctx, "tc", "-j", "-d", "qdisc", "show", "dev", dev)
	if e != nil {
		return q, e
	}
	var rows []struct {
		Root         bool
		Kind, Handle string
		Options      map[string]json.RawMessage
	}
	if json.Unmarshal(raw, &rows) != nil || len(rows) != 1 || !rows[0].Root || rows[0].Options == nil {
		return q, fmt.Errorf("unknown queue tree")
	}
	q.Kind = rows[0].Kind
	q.Handle = rows[0].Handle
	q.Options = map[string]uint64{}
	if q.Tunnel && q.Kind == "cake" {
		// CAKE exports active flow buckets as read-only pseudo-classes.
		// They appear only after traffic and cannot be restored as policy.
		var flows []map[string]string
		if json.Unmarshal(q.Classes, &flows) != nil || flows == nil {
			return q, fmt.Errorf("invalid CAKE class dump")
		}
		if legacyClasses != "" {
			for line := range strings.SplitSeq(legacyClasses, "\n") {
				f := strings.Fields(line)
				if len(f) != 5 || f[0] != "class" || f[3] != "parent" {
					return q, fmt.Errorf("unknown CAKE class")
				}
				flows = append(flows, map[string]string{"class": f[1], "handle": f[2], "parent": f[4]})
			}
		}
		for _, flow := range flows {
			minor, ok := strings.CutPrefix(flow["handle"], q.Handle)
			id, err := strconv.ParseUint(minor, 16, 16)
			if len(flow) != 3 || flow["class"] != "cake" || flow["parent"] != q.Handle || !ok || err != nil || id == 0 || id > 1024 {
				return q, fmt.Errorf("unknown CAKE class")
			}
		}
		q.Classes = []byte("[]")
		// Only recognize the fixed trial profile, never a custom CAKE tree.
		// Accept both 200ms (current) and 100ms (pre-upgrade) so active
		// tunnels survive binary upgrades without failing recovery.
		for k, want := range map[string]string{"diffserv": `"besteffort"`, "flowmode": `"flows"`, "nat": "false", "wash": "false", "ingress": "false", "ack-filter": `"disabled"`, "split_gso": "true", "raw": "true", "overhead": "0"} {
			if string(rows[0].Options[k]) != want {
				return q, fmt.Errorf("unsupported CAKE option %s", k)
			}
			delete(rows[0].Options, k)
		}
		if rtt := string(rows[0].Options["rtt"]); rtt != "200000" && rtt != "100000" {
			return q, fmt.Errorf("unsupported CAKE option rtt")
		}
		delete(rows[0].Options, "rtt")
		if mem, ok := rows[0].Options["memlimit"]; ok {
			if string(mem) != "8388608" {
				return q, fmt.Errorf("unsupported CAKE option memlimit")
			}
			delete(rows[0].Options, "memlimit")
		}
		if string(rows[0].Options["fwmark"]) == `"0"` {
			delete(rows[0].Options, "fwmark")
		}
	} else if legacyClasses != "" {
		return q, fmt.Errorf("queue has dependent objects")
	}
	for k, b := range rows[0].Options {
		if q.Tunnel && q.Kind == "cake" && k == "bandwidth" && string(b) == `"unlimited"` {
			// Only tc's explicit string maps to the kernel's zero BASE_RATE64.
			q.Options[k] = 0
			continue
		}
		if q.Tunnel && q.Kind == "fq" {
			// Some tc JSON keys include a trailing display space.
			if k == "priomap" || k == "weights" {
				k += " "
			}
			if want, ok := fqDefaults[k]; ok {
				var compact bytes.Buffer
				if json.Compact(&compact, b) != nil || compact.String() != want {
					return q, fmt.Errorf("unsupported fq option %s", k)
				}
				continue
			}
		}
		var n uint64
		if k == "ecn" && string(b) == "true" {
			n = 1
		} else if k == "ecn" && string(b) == "false" {
			n = 0
		} else if string(b) == "null" || json.Unmarshal(b, &n) != nil {
			return q, fmt.Errorf("unknown tc option %s", k)
		}
		if k == "maxrate" && n == unlimitedRate/8 && q.Kind == "fq" && q.Tunnel {
			continue
		}
		if k == "bandwidth" || k == "maxrate" {
			if n == 0 || n > ^uint64(0)/8 {
				return q, fmt.Errorf("invalid rate")
			}
			n *= 8
		}
		q.Options[k] = n
	}
	if allowImplicitFQ && q.Tunnel && q.Handle == "0:" && q.Kind == "fq" {
		if e := checkImplicitFQ(q, root); e != nil {
			return q, e
		}
		return q, nil
	}
	check := q
	if quantum := q.Options["quantum"]; q.Tunnel && q.Handle == "0:" && q.Kind == "fq_codel" && quantum != 0 && (quantum == original || quantum == undoMTU) {
		check.MTU = quantum
	}
	_, e = Rebuild(check)
	if e == nil && q.Tunnel && q.Handle == "0:" {
		if allowImplicitFQ {
			e = checkDefaultQdiscOptional(root, "fq_codel")
		} else {
			e = checkDefaultQdisc(root, "fq_codel")
		}
	}
	return q, e
}

func checkImplicitFQ(q QueueImage, root string) error {
	if q.Index <= 0 || q.Device == "" || q.Identity == "" || strings.HasPrefix(q.Device, "ifb") || strings.ContainsAny(q.Device, "/ \t\n") || q.External || q.Children {
		return fmt.Errorf("unsupported queue ownership or hierarchy")
	}
	for _, raw := range []json.RawMessage{q.Classes, q.Filters, q.Ingress} {
		var items []json.RawMessage
		if len(raw) == 0 || json.Unmarshal(raw, &items) != nil || items == nil || len(items) > 0 {
			return fmt.Errorf("queue has dependent objects")
		}
	}
	if q.Options["maxrate"] != 0 {
		return fmt.Errorf("unsupported implicit fq maxrate")
	}
	for k := range q.Options {
		if !slices.Contains([]string{"limit", "flow_limit", "quantum", "initial_quantum"}, k) {
			return fmt.Errorf("unsupported option %s", k)
		}
	}
	return checkDefaultQdiscOptional(root, "fq")
}

// Non-init Linux network namespaces hide /proc/sys/net/core/default_qdisc.
// Connect-time CAKE preparation never deletes the root back to the default
// qdisc, so an absent sysctl file in a private netns is safe when the live
// implicit root has already been verified.
func checkDefaultQdiscOptional(root, want string) error {
	kind, err := system.Read(filepath.Join(root, "proc/sys/net/core/default_qdisc"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cannot verify default_qdisc: %w", err)
	}
	if kind != want {
		return fmt.Errorf("cannot restore %s with default_qdisc %q", want, kind)
	}
	return nil
}

func checkDefaultQdisc(root, want string) error {
	kind, err := system.Read(filepath.Join(root, "proc/sys/net/core/default_qdisc"))
	if err != nil {
		return fmt.Errorf("cannot verify default_qdisc: %w", err)
	}
	if kind != want {
		return fmt.Errorf("cannot restore %s with default_qdisc %q", want, kind)
	}
	return nil
}

func checkDefaultCodel(root string) error {
	return checkDefaultQdisc(root, "fq_codel")
}

func SetQueue(ctx context.Context, run system.Command, q QueueImage) error {
	return SetQueueIfAt(ctx, run, q, nil, "/")
}

// PrepareCAKEAt is the only creation path for an unlimited TUN root. Check
// both directions and the queue itself immediately before the exclusive add.
func (send NetlinkSend) PrepareCAKEAt(ctx context.Context, run system.Command, q QueueImage, root string) error {
	if _, err := Rebuild(q); err != nil || !q.Tunnel || q.Value() != "cake unlimited" {
		return fmt.Errorf("invalid CAKE template")
	}
	before, err := ReadImplicitTunnelForPrepareAt(ctx, run, q.Device, root)
	if err != nil {
		return err
	}
	if !before.SameDevice(q) || before.Handle != "0:" || (before.Kind != "fq_codel" && before.Kind != "fq") {
		return fmt.Errorf("expected implicit fq_codel or fq")
	}
	raw, err := run(ctx, "tc", "-j", "-s", "qdisc", "show", "dev", q.Device)
	if err != nil {
		return err
	}
	var rows []struct {
		Root                          bool
		Kind, Handle                  string
		Packets, Bytes, Backlog, Qlen *uint64
	}
	if json.Unmarshal(raw, &rows) != nil || len(rows) != 1 || !rows[0].Root || rows[0].Kind != before.Kind || rows[0].Handle != before.Handle {
		return fmt.Errorf("unknown queue statistics")
	}
	for _, n := range []*uint64{rows[0].Packets, rows[0].Bytes, rows[0].Backlog, rows[0].Qlen} {
		if n == nil || *n != 0 {
			return fmt.Errorf("expected unused queue")
		}
	}
	for _, key := range []string{"rx_packets", "tx_packets", "rx_bytes", "tx_bytes"} {
		if v, err := system.Read(filepath.Join(root, "sys/class/net", q.Device, "statistics", key)); err != nil || v != "0" {
			return fmt.Errorf("cannot confirm zero %s", key)
		}
	}
	if id, err := tunnelIdentity(root, q.Device, q.Index); err != nil || id != q.Identity {
		return fmt.Errorf("tunnel changed")
	}
	msg, err := buildQueueRequest(q, &before, true)
	if err != nil {
		return err
	}
	if send == nil {
		send = sendQueue
	}
	return send(ctx, msg)
}

func SetQueueIfAt(ctx context.Context, run system.Command, q QueueImage, before *QueueImage, root string) error {
	return NetlinkSend(sendQueue).SetQueueIfAt(ctx, run, q, before, root)
}

func (send NetlinkSend) SetQueueIfAt(ctx context.Context, run system.Command, q QueueImage, before *QueueImage, root string) error {
	return send.SetQueueCheckedAt(ctx, run, q, before, root, nil)
}

// SetQueueCheckedAt runs the trial guard after the last potentially slow tc
// probes, then rechecks the link identity before sending by interface index.
func (send NetlinkSend) SetQueueCheckedAt(ctx context.Context, run system.Command, q QueueImage, before *QueueImage, root string, check func() error) error {
	args, e := Rebuild(q)
	if e != nil {
		return e
	}
	current, e := ReadQueueAt(ctx, run, q.Device, root)
	if e != nil {
		return e
	}
	if !q.SameDevice(current) || before != nil && !current.Equal(*before) {
		return fmt.Errorf("device changed")
	}
	if current.Tunnel {
		if check != nil {
			if err := check(); err != nil {
				return err
			}
		}
		identity, err := tunnelIdentity(root, current.Device, current.Index)
		if err != nil {
			return err
		}
		if current.Identity != identity {
			return fmt.Errorf("tunnel changed")
		}
		if q.Handle == "0:" {
			if err := checkDefaultCodel(root); err != nil {
				return err
			}
		}
		msg, err := queueRequest(q, before)
		if err != nil {
			return err
		}
		if send == nil {
			send = sendQueue
		}
		return send(ctx, msg)
	}
	_, e = run(ctx, "tc", args[0]...)
	return e
}
