package network

import (
	"context"
	"encoding/binary"
	"fmt"
	"syscall"
	"time"
)

func sendQueue(ctx context.Context, msg []byte) error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	wait := 3 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline))
	}
	if wait <= 0 {
		return context.DeadlineExceeded
	}
	end := time.Now().Add(wait)
	setTimeouts := func() error {
		left := time.Until(end)
		if left <= 0 {
			return context.DeadlineExceeded
		}
		tv := syscall.NsecToTimeval(left.Nanoseconds())
		for _, option := range []int{syscall.SO_SNDTIMEO, syscall.SO_RCVTIMEO} {
			if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, option, &tv); err != nil {
				return err
			}
		}
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := setTimeouts(); err != nil {
			return err
		}
		err := syscall.Sendto(fd, msg, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK})
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	var reply [4096]byte
	var n, flags int
	var from syscall.Sockaddr
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := setTimeouts(); err != nil {
			return err
		}
		n, _, flags, from, err = syscall.Recvmsg(fd, reply[:], nil, 0)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	addr, ok := from.(*syscall.SockaddrNetlink)
	if !ok || addr.Pid != 0 || flags&syscall.MSG_TRUNC != 0 {
		return fmt.Errorf("invalid qdisc netlink response")
	}
	return queueAck(reply[:n], binary.NativeEndian.Uint16(msg[4:]))
}
