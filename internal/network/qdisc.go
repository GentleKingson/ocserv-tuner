package network

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type QueueImage struct {
	Device                    string
	Index                     int
	Identity                  string
	Kind                      string
	Handle                    string
	Options                   map[string]uint64
	External, Children        bool
	Classes, Filters, Ingress json.RawMessage
}

func (q QueueImage) SameDevice(o QueueImage) bool {
	return q.Index == o.Index && q.Device == o.Device && q.Identity == o.Identity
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
	args := []string{"qdisc", "replace", "dev", q.Device, "root"}
	if q.Handle != "" && q.Handle != "0:" {
		if !strings.HasSuffix(q.Handle, ":") || strings.Trim(strings.TrimSuffix(q.Handle, ":"), "0123456789abcdef") != "" {
			return nil, fmt.Errorf("unsupported handle")
		}
		args = append(args, "handle", q.Handle)
	}
	args = append(args, q.Kind)
	allowed := map[string][]string{"fq": {"limit", "flow_limit", "quantum", "initial_quantum"}, "fq_codel": {"limit", "flows", "quantum", "target", "interval", "memory_limit", "ecn"}, "cake": {"bandwidth"}}
	keys, ok := allowed[q.Kind]
	if !ok || q.Kind == "cake" && q.Options["bandwidth"] == 0 {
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
		if k == "ecn" && n <= 1 {
			args = append(args, []string{"noecn", "ecn"}[n])
			continue
		}
		if n == 0 || k == "ecn" {
			return nil, fmt.Errorf("invalid option %s", k)
		}
		unit := map[string]string{"target": "us", "interval": "us", "bandwidth": "bit"}[k]
		args = append(args, k, strconv.FormatUint(n, 10)+unit)
	}
	return [][]string{args}, nil
}

func ReadQueue(ctx context.Context, run system.Command, dev string) (QueueImage, error) {
	var q QueueImage
	raw, e := run(ctx, "ip", "-j", "link", "show", "dev", dev)
	if e != nil {
		return q, e
	}
	var links []struct {
		Ifindex         int
		Ifname, Address string
	}
	if json.Unmarshal(raw, &links) != nil || len(links) != 1 || links[0].Ifname != dev {
		return q, fmt.Errorf("unknown device")
	}
	q.Device = dev
	q.Index = links[0].Ifindex
	q.Identity = links[0].Address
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
	for k, b := range rows[0].Options {
		var n uint64
		if k == "ecn" && string(b) == "true" {
			n = 1
		} else if k == "ecn" && string(b) == "false" {
			n = 0
		} else if string(b) == "null" || json.Unmarshal(b, &n) != nil {
			return q, fmt.Errorf("unknown tc option %s", k)
		}
		if k == "bandwidth" {
			if n > ^uint64(0)/8 {
				return q, fmt.Errorf("invalid rate")
			}
			n *= 8
		}
		q.Options[k] = n
	}
	_, e = Rebuild(q)
	return q, e
}

func SetQueue(ctx context.Context, run system.Command, q QueueImage) error {
	args, e := Rebuild(q)
	if e != nil {
		return e
	}
	current, e := ReadQueue(ctx, run, q.Device)
	if e != nil {
		return e
	}
	if !q.SameDevice(current) {
		return fmt.Errorf("device changed")
	}
	_, e = run(ctx, "tc", args[0]...)
	return e
}
