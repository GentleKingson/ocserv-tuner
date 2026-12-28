package autotune

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"
)

func TestUDPWindowIdentity(t *testing.T) {
	var key flow
	var m track
	m.session.Device, m.session.Worker, m.session.Identity = "tun", "worker", "new"
	m.sample.At = time.Now()
	r := m.reading
	r.sample.At = m.sample.At.Add(time.Second)
	for _, tc := range []struct {
		worker, identity string
		valid            bool
		state            string
	}{
		{"worker", "new", true, "active"},
		{"worker", "old", true, "unsampled"},
		{"other", "new", true, "unsampled"},
		{"worker", "new", false, "insufficient"},
	} {
		u := udpSampler{done: make(chan udpWindow, 1), cancel: func() {}}
		u.done <- udpWindow{start: m.sample.At, end: r.sample.At, valid: tc.valid,
			workers: map[flow]string{key: tc.worker}, identities: map[flow]string{key: tc.identity}, seen: map[flow]int{key: 2}}
		u.sample(t.Context(), map[flow]*reading{key: &r}, map[string]*track{"tun": &m})
		if r.udpState != tc.state || r.udpActive != (tc.state == "active") || u.done != nil {
			t.Fatal(tc, r.udpState, r.udpActive)
		}
	}
}

func TestUDPSocketReuse(t *testing.T) {
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skip("requires CAP_NET_RAW")
	}
	if err != nil {
		t.Fatal(err)
	}
	syscall.Close(fd)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	addr := conn.LocalAddr().(*net.UDPAddr).AddrPort()
	key := flow{"udp", addr, addr}
	send := func() {
		if _, err := conn.WriteToUDPAddrPort(make([]byte, 256), addr); err != nil {
			t.Fatal(err)
		}
	}
	var m track
	m.session.Device, m.session.Worker, m.session.Identity = "tun", "worker", "id"
	m.protocol = "dtls"
	m.sample.At = time.Now()
	r := m.reading
	r.sample.TX++
	wanted := map[flow]*reading{key: &r}
	tracks := map[string]*track{"tun": &m}
	var u udpSampler
	defer u.stop()
	u.sample(t.Context(), wanted, tracks)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(2 * time.Second)
waiting:
	for {
		select {
		case w := <-u.done:
			u.done <- w
			break waiting
		case <-tick.C:
			send()
		case <-deadline:
			t.Fatal("capture did not finish")
		}
	}
	r.sample.At = time.Now()
	u.sample(t.Context(), wanted, tracks)
	if !r.udpActive || u.socket == nil || u.done != nil {
		t.Fatal("expected a paused socket after confirmation", r.udpState)
	}
	f := u.socket
	fd = int(f.Fd())
	// Clear any tail of the first burst, then verify the pause in-kernel.
	var buf [48]byte
	for {
		_, err := syscall.Read(fd, buf[:])
		if err == syscall.EAGAIN {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	send()
	if _, err := syscall.Read(fd, buf[:]); err != syscall.EAGAIN {
		t.Fatal("packet received while paused", err)
	}
	// Simulate two unread headers left behind by an early window exit.
	if err := syscall.AttachLsf(fd, udpHeaderFilter()); err != nil {
		t.Fatal(err)
	}
	send()
	send()
	if _, _, err := syscall.Recvfrom(fd, buf[:], syscall.MSG_PEEK); err != nil {
		t.Fatal("missing stale packet fixture", err)
	}
	u.sample(t.Context(), wanted, tracks)
	w := <-u.done
	u.done <- w
	if !w.valid || w.seen[key] != 0 || u.socket != f {
		t.Fatal("stale packets or socket replacement", w.valid, w.seen)
	}
	m.sample.TX = r.sample.TX
	u.sample(t.Context(), wanted, tracks)
	if u.socket != nil || f.Fd() != ^uintptr(0) || u.done != nil {
		t.Fatal("socket retained after idle")
	}
	ctx, cancel := context.WithCancel(t.Context())
	r.sample.TX++
	u.sample(ctx, wanted, tracks)
	tick.Reset(30 * time.Millisecond)
	<-tick.C
	cancel()
	u.stop()
	if u.socket != nil || u.done != nil || u.cancel != nil {
		t.Fatal("sampler retained after cancellation")
	}
}
