package autotune

import (
	"errors"
	"net"
	"strconv"
	"syscall"
)

func hookPeer(c *net.UnixConn) (string, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return "", err
	}
	var cred *syscall.Ucred
	if e := raw.Control(func(fd uintptr) {
		cred, err = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); e != nil {
		return "", e
	}
	if err != nil {
		return "", err
	}
	if cred.Uid != 0 || cred.Pid <= 0 {
		return "", errors.New("unverified hook peer")
	}
	return strconv.Itoa(int(cred.Pid)), nil
}
