package autotune

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"syscall"
	"time"
	"unsafe"
)

type udpWindow struct {
	start, end time.Time
	workers    map[flow]string
	identities map[flow]string
	seen       map[flow]int
	valid      bool
}

type udpSampler struct {
	done   chan udpWindow
	cancel context.CancelFunc
	socket *os.File // owned exclusively by the reader until done is received
}

func (u *udpSampler) stop() {
	if u.done != nil {
		u.cancel()
		<-u.done
	}
	if u.socket != nil {
		u.socket.Close()
	}
	*u = udpSampler{}
}

// Consume at most one window, and only for the same socket lifetime. The
// reader never holds references to the engine's mutable sessions or tracks.
func (u *udpSampler) sample(ctx context.Context, wanted map[flow]*reading, tracks map[string]*track) {
	if len(wanted) == 0 || ctx.Err() != nil {
		u.stop()
		return
	}
	var last udpWindow
	select {
	case last = <-u.done:
		u.cancel()
		u.cancel, u.done = nil, nil
	default:
	}
	workers := make(map[flow]string)
	identities := make(map[flow]string)
	var resting bool
	for key, r := range wanted {
		if r == nil {
			continue
		}
		r.udpState, r.udpActive = "unsampled", false
		r.udpStart, r.udpEnd = time.Time{}, time.Time{}
		old := tracks[r.session.Device]
		if old != nil && old.session.Worker == r.session.Worker && old.session.Identity == r.session.Identity {
			if worker, ok := last.workers[key]; ok && worker == r.session.Worker && last.identities[key] == r.session.Identity {
				r.udpStart, r.udpEnd = last.start, last.end
				r.udpState = "insufficient"
				if last.valid && !last.start.Before(old.sample.At) && !last.end.After(r.sample.At) && last.seen[key] >= 2 {
					r.udpState, r.udpActive = "active", true
				}
			}
			if r.sample.TX == old.sample.TX {
				continue
			}
			if old.protocol == "dtls" && r.udpActive {
				resting = true // keep the paused socket across the intentional gap
				continue
			}
		}
		workers[key] = r.session.Worker
		identities[key] = r.session.Identity
	}
	if len(workers) == 0 {
		if !resting {
			u.stop()
		}
		return
	}
	if u.done != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan udpWindow, 1)
	u.cancel, u.done = cancel, done
	go func() {
		w := udpWindow{workers: workers, identities: identities, seen: make(map[flow]int), start: time.Now()}
		w.valid = u.capture(ctx, &w)
		w.end = time.Now()
		if !w.valid && u.socket != nil {
			u.socket.Close()
			u.socket = nil
		}
		done <- w
	}()
}

// A short header-only sample can confirm activity, never capacity or delivery.
// Bind only after installing the filter. Skip fragments, options and extension
// headers rather than guessing the UDP offset. No privileges => no evidence.
func (u *udpSampler) capture(ctx context.Context, w *udpWindow) bool {
	fresh := u.socket == nil
	if fresh {
		fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM|syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			return false
		}
		u.socket = os.NewFile(uintptr(fd), "dtls-headers")
		if syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TIMESTAMPNS, 1) != nil {
			return false
		}
	}
	f := u.socket
	fd := int(f.Fd())
	raw, err := f.SyscallConn()
	deadline := w.start.Add(350 * time.Millisecond)
	if err != nil || f.SetReadDeadline(deadline) != nil || ctx.Err() != nil {
		return false
	}
	if syscall.AttachLsf(fd, udpHeaderFilter()) != nil {
		return false
	}
	if fresh && syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: binary.NativeEndian.Uint16([]byte{0, syscall.ETH_P_ALL})}) != nil {
		return false
	}
	stop := context.AfterFunc(ctx, func() { f.SetReadDeadline(time.Now()) })
	valid := w.read(raw, deadline)
	// Never reuse a socket if cancellation could still change its deadline.
	if !stop() || !valid || ctx.Err() != nil {
		return false
	}
	if syscall.AttachLsf(fd, []syscall.SockFilter{{Code: syscall.BPF_RET, K: 0}}) != nil {
		return false
	}
	// Linux tpacket_stats: tp_packets, tp_drops. A lossy window is unknown.
	var stats [2]uint32
	size := uint32(unsafe.Sizeof(stats))
	_, _, errno := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), syscall.SOL_PACKET, syscall.PACKET_STATISTICS, uintptr(unsafe.Pointer(&stats)), uintptr(unsafe.Pointer(&size)), 0)
	return ctx.Err() == nil && errno == 0 && size == 8 && stats[1] == 0
}

func udpHeaderFilter() []syscall.SockFilter {
	const load = syscall.BPF_LD | syscall.BPF_ABS
	const equal = syscall.BPF_JMP | syscall.BPF_JEQ
	return []syscall.SockFilter{
		{Code: load | syscall.BPF_B, K: 0xfffff004}, // SKF_AD_OFF + SKF_AD_PKTTYPE
		{Code: equal, K: syscall.PACKET_OUTGOING, Jf: 12},
		{Code: load | syscall.BPF_H, K: 0xfffff000}, // SKF_AD_PROTOCOL
		{Code: equal, K: syscall.ETH_P_IP, Jf: 7},
		{Code: load | syscall.BPF_B, K: 0},
		{Code: equal, K: 0x45, Jf: 8},
		{Code: load | syscall.BPF_H, K: 6},
		{Code: syscall.BPF_JMP | syscall.BPF_JSET, K: 0x3fff, Jt: 6},
		{Code: load | syscall.BPF_B, K: 9},
		{Code: equal, K: syscall.IPPROTO_UDP, Jf: 4},
		{Code: syscall.BPF_RET, K: 28},
		{Code: equal, K: syscall.ETH_P_IPV6, Jf: 2},
		{Code: load | syscall.BPF_B, K: 6},
		{Code: equal, K: syscall.IPPROTO_UDP, Jt: 1},
		{Code: syscall.BPF_RET, K: 0},
		{Code: syscall.BPF_RET, K: 48},
	}
}

func (w *udpWindow) read(raw syscall.RawConn, deadline time.Time) bool {
	remaining := len(w.workers)
	// Filter replacement does not purge queued or in-flight packets. Check
	// the kernel timestamp even for the first packet after a long pause.
	var header [48]byte
	var stamp struct {
		h syscall.Cmsghdr
		t syscall.Timespec
	}
	oob := unsafe.Slice((*byte)(unsafe.Pointer(&stamp)), unsafe.Sizeof(stamp))
	var n, control int
	var readErr error
	read := func(fd uintptr) bool {
		for {
			n, control, _, _, readErr = syscall.Recvmsg(int(fd), header[:], oob, syscall.MSG_DONTWAIT)
			if readErr != syscall.EINTR {
				return readErr != syscall.EAGAIN
			}
		}
	}
	for range 2048 {
		if err := raw.Read(read); err != nil {
			return errors.Is(err, os.ErrDeadlineExceeded)
		}
		if readErr != nil {
			return false
		}
		if control != len(oob) || stamp.h.Level != syscall.SOL_SOCKET || stamp.h.Type != syscall.SCM_TIMESTAMPNS {
			continue
		}
		at := time.Unix(stamp.t.Unix())
		if at.Before(w.start) || at.After(deadline) {
			continue
		}
		var src, dst netip.Addr
		switch {
		case n == 28 && header[0] == 0x45:
			src, dst = netip.AddrFrom4([4]byte(header[12:16])), netip.AddrFrom4([4]byte(header[16:20]))
		case n == 48 && header[0]>>4 == 6:
			src, dst = netip.AddrFrom16([16]byte(header[8:24])), netip.AddrFrom16([16]byte(header[24:40]))
		default:
			continue
		}
		udp := header[n-8 : n]
		key := flow{"udp", netip.AddrPortFrom(src, binary.BigEndian.Uint16(udp)), netip.AddrPortFrom(dst, binary.BigEndian.Uint16(udp[2:]))}
		if _, ok := w.workers[key]; !ok || w.seen[key] >= 2 || binary.BigEndian.Uint16(udp[4:]) < 256 {
			continue
		}
		w.seen[key]++
		if w.seen[key] == 2 {
			remaining--
			if remaining == 0 {
				break
			}
		}
	}
	return true
}
