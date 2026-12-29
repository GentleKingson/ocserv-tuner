package network

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
	"syscall"
)

// NetlinkSend exchanges one request and acknowledgement on a fresh route socket.
type NetlinkSend func(context.Context, []byte) error

// Linux rtnetlink.h, pkt_sched.h and netlink.h. A fresh socket needs one sequence.
const (
	newQdisc         = 36
	delQdisc         = 37
	requestAck       = 0x5
	createExclusive  = 0x600
	tcRoot           = 0xffffffff
	tcaKind          = 1
	tcaOptions       = 2
	fqPacketLimit    = 1
	fqFlowLimit      = 2
	fqQuantum        = 3
	fqInitialQuantum = 4
	fqFlowMaxRate    = 7
)

func queueRequest(q QueueImage, before *QueueImage) ([]byte, error) {
	return buildQueueRequest(q, before, false)
}

func buildQueueRequest(q QueueImage, before *QueueImage, prepare bool) ([]byte, error) {
	if q.Index <= 0 || q.Index > math.MaxInt32 {
		return nil, fmt.Errorf("invalid interface index")
	}
	order := binary.NativeEndian
	// nlmsghdr followed by tcmsg. The kernel looks up this ifindex under
	// RTNL, so a new link taking the same name cannot receive the change.
	msg := make([]byte, 36)
	order.PutUint32(msg[8:], 1)
	order.PutUint32(msg[20:], uint32(q.Index))
	order.PutUint32(msg[28:], tcRoot)
	root := &q
	if q.Handle == "0:" {
		// RTM_DELQDISC must match the trial root under RTNL, not just
		// whichever root happens to be installed after the last read.
		if before == nil {
			return nil, fmt.Errorf("missing expected root")
		}
		root = before
	}
	if root.Kind != "fq" && root.Kind != "cake" {
		return nil, fmt.Errorf("unsupported trial root")
	}
	handle, err := strconv.ParseUint(strings.TrimSuffix(root.Handle, ":"), 16, 16)
	if err != nil || handle == 0 {
		return nil, fmt.Errorf("invalid queue handle %q", root.Handle)
	}
	order.PutUint32(msg[24:], uint32(handle)<<16)
	msg = order.AppendUint16(msg, uint16(5+len(root.Kind)))
	msg = order.AppendUint16(msg, tcaKind)
	msg = append(msg, root.Kind...)
	msg = append(msg, make([]byte, 4-len(root.Kind)%4)...)
	if q.Handle == "0:" {
		order.PutUint16(msg[4:], delQdisc)
		order.PutUint16(msg[6:], requestAck)
	} else {
		order.PutUint16(msg[4:], newQdisc)
		// Never replace an explicit root installed after the last read.
		flags := uint16(requestAck)
		switch {
		case before == nil:
			return nil, fmt.Errorf("missing expected root")
		case before.Handle == "0:" && (before.Kind == "fq_codel" || prepare && before.Kind == "fq"):
			if q.Kind == "cake" && q.Options["bandwidth"] == 0 && !prepare {
				return nil, fmt.Errorf("cannot create unlimited CAKE")
			}
			flags |= createExclusive
		case before.Handle != q.Handle || before.Kind != q.Kind:
			return nil, fmt.Errorf("unexpected trial root")
		}
		order.PutUint16(msg[6:], flags)
		options := len(msg)
		msg = order.AppendUint16(msg, 0)
		msg = order.AppendUint16(msg, tcaOptions)
		if q.Kind == "cake" {
			// pkt_sched.h: BASE_RATE64 (bytes/s), DIFFSERV_MODE=BESTEFFORT,
			// FLOW_MODE=FLOWS, RTT and TARGET in microseconds.
			msg = order.AppendUint16(msg, 12)
			msg = order.AppendUint16(msg, 2)
			msg = order.AppendUint64(msg, q.Options["bandwidth"]/8)
			// A same-handle change only updates the rate, including unlimited (0).
			if flags&createExclusive != 0 {
				// pkt_sched.h: DIFFSERV_MODE=BESTEFFORT(3), FLOW_MODE=FLOWS(5),
				// RTT=200ms(7), TARGET=10ms(8), MEMORY=8MiB(10).
				for _, a := range [][2]uint32{{3, 3}, {5, 4}, {7, 200000}, {8, 10000}, {10, 8 << 20}} {
					msg = order.AppendUint16(msg, 8)
					msg = order.AppendUint16(msg, uint16(a[0]))
					msg = order.AppendUint32(msg, a[1])
				}
			}
		} else {
			for _, attr := range []struct {
				name string
				kind uint16
			}{
				{"limit", fqPacketLimit}, {"flow_limit", fqFlowLimit}, {"quantum", fqQuantum},
				{"initial_quantum", fqInitialQuantum}, {"maxrate", fqFlowMaxRate},
			} {
				value, ok := q.Options[attr.name]
				if attr.kind == fqFlowMaxRate {
					if !ok {
						value = unlimitedRate
					}
					value /= 8
				} else if !ok {
					continue
				}
				if value > math.MaxUint32 {
					return nil, fmt.Errorf("fq %s out of range", attr.name)
				}
				msg = order.AppendUint16(msg, 8)
				msg = order.AppendUint16(msg, attr.kind)
				msg = order.AppendUint32(msg, uint32(value))
			}
		}
		order.PutUint16(msg[options:], uint16(len(msg)-options))
	}
	order.PutUint32(msg, uint32(len(msg)))
	return msg, nil
}

func queueAck(reply []byte, kind uint16) error {
	order := binary.NativeEndian
	// NLMSG_ERROR contains a signed errno and the echoed request header.
	if len(reply) < 36 || order.Uint32(reply) != uint32(len(reply)) || order.Uint16(reply[4:]) != 2 || order.Uint32(reply[8:]) != 1 || order.Uint16(reply[24:]) != kind {
		return fmt.Errorf("unexpected qdisc netlink acknowledgement")
	}
	if status := int32(order.Uint32(reply[16:])); status != 0 {
		return fmt.Errorf("qdisc netlink: %w", syscall.Errno(-status))
	}
	return nil
}
