package system

import "syscall"

func bindDevice(fd uintptr, p Path, v6 bool) error {
	return syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, p.Device)
}
