package system

import (
	"math/bits"
	"syscall"
)

func bindDevice(fd uintptr, p Path, v6 bool) error {
	const unicastIF = 31
	if v6 {
		return syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IPV6, unicastIF, p.Index)
	}
	// IP_UNICAST_IF takes the IPv4 interface index in network byte order.
	return syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IP, unicastIF, int(bits.ReverseBytes32(uint32(p.Index))))
}
