package network

import (
	"context"
	"encoding/binary"
	"errors"
	"syscall"
	"time"
)

var errDumpInterrupted = errors.New("inconsistent netlink response")

// NetlinkQuery uses a private socket per snapshot. Never return a partial dump:
// absent rows could otherwise look like disappeared or uniquely owned objects.
func NetlinkQuery(ctx context.Context, protocol int, kind, replyKind uint16, dump bool, payload []byte) ([][]byte, error) {
	end := time.Now().Add(time.Second)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(end) {
		end = deadline
	}
	attempts := 1
	if dump {
		attempts = 3
	}
	var lastErr error
	for range attempts {
		rows, err := netlinkQueryOnce(ctx, end, protocol, kind, replyKind, dump, payload)
		if !errors.Is(err, errDumpInterrupted) {
			return rows, err
		}
		lastErr = err
	}
	return nil, lastErr
}

func netlinkQueryOnce(ctx context.Context, end time.Time, protocol int, kind, replyKind uint16, dump bool, payload []byte) ([][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, protocol)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(fd)
	flags := uint16(syscall.NLM_F_REQUEST)
	if dump {
		flags |= syscall.NLM_F_DUMP
	}
	order := binary.NativeEndian
	msg := make([]byte, syscall.NLMSG_HDRLEN+len(payload))
	order.PutUint32(msg, uint32(len(msg)))
	order.PutUint16(msg[4:], kind)
	order.PutUint16(msg[6:], flags)
	order.PutUint32(msg[8:], 1)
	copy(msg[syscall.NLMSG_HDRLEN:], payload)
	for {
		err := syscall.Sendto(fd, msg, syscall.MSG_DONTWAIT, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK})
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		break
	}
	var rows [][]byte
	var buf [65536]byte
	for total := 0; ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		left := time.Until(end)
		if left <= 0 {
			return nil, context.DeadlineExceeded
		}
		tv := syscall.NsecToTimeval(left.Nanoseconds())
		if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
			return nil, err
		}
		n, _, flags, from, err := syscall.Recvmsg(fd, buf[:], nil, 0)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		addr, ok := from.(*syscall.SockaddrNetlink)
		total += n
		if !ok || addr.Pid != 0 || flags&syscall.MSG_TRUNC != 0 || n == 0 || total > 16<<20 {
			return nil, errors.New("invalid or oversized netlink snapshot")
		}
		done, err := readReplies(buf[:n], replyKind, dump, &rows)
		if err != nil {
			return nil, err
		}
		if done {
			return rows, nil
		}
	}
}

func readReplies(data []byte, replyKind uint16, dump bool, rows *[][]byte) (bool, error) {
	const dumpInterrupted = 0x10
	order := binary.NativeEndian
	for len(data) != 0 {
		if len(data) < syscall.NLMSG_HDRLEN || order.Uint32(data[8:]) != 1 {
			return false, errors.New("inconsistent netlink response")
		}
		if order.Uint16(data[6:])&dumpInterrupted != 0 {
			return false, errDumpInterrupted
		}
		n := int(order.Uint32(data))
		aligned := (n + 3) &^ 3
		if n < syscall.NLMSG_HDRLEN || aligned > len(data) {
			return false, errors.New("invalid netlink message length")
		}
		body := data[syscall.NLMSG_HDRLEN:n]
		switch order.Uint16(data[4:]) {
		case syscall.NLMSG_ERROR, syscall.NLMSG_DONE:
			if len(body) < 4 {
				return false, errors.New("missing netlink status")
			}
			if code := int32(order.Uint32(body)); code != 0 {
				return false, syscall.Errno(-code)
			}
			if !dump || order.Uint16(data[4:]) != syscall.NLMSG_DONE || aligned != len(data) {
				return false, errors.New("unexpected netlink completion")
			}
			return true, nil
		case replyKind:
			if !dump && (aligned != len(data) || order.Uint16(data[6:])&syscall.NLM_F_MULTI != 0) {
				return false, errors.New("ambiguous netlink response")
			}
			*rows = append(*rows, append([]byte(nil), body...))
		default:
			return false, errors.New("unexpected netlink message type")
		}
		data = data[aligned:]
	}
	return !dump, nil
}

// NetlinkAttrs preserves empty flag attributes. Empty padding attributes can
// repeat when the kernel aligns multiple 64-bit values in one message.
func NetlinkAttrs(data []byte) (map[uint16][]byte, error) {
	attrs := make(map[uint16][]byte)
	for len(data) > 0 {
		if len(data) < 4 {
			return nil, errors.New("short netlink attribute")
		}
		n := int(binary.NativeEndian.Uint16(data))
		kind := binary.NativeEndian.Uint16(data[2:]) & 0x3fff
		aligned := (n + 3) &^ 3
		if n < 4 || aligned > len(data) {
			return nil, errors.New("invalid netlink attribute length")
		}
		if old, exists := attrs[kind]; exists && (n != 4 || len(old) != 0) {
			return nil, errors.New("duplicate netlink attribute")
		}
		attrs[kind] = data[4:n]
		data = data[aligned:]
	}
	return attrs, nil
}
