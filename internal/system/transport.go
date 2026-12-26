package system

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

func TransportRoute(ctx context.Context, protocol string, ap netip.AddrPort) (Path, error) {
	dst := ap.Addr()
	if !ap.IsValid() || dst.IsMulticast() || dst.IsUnspecified() || ap.Port() == 0 || protocol != "tcp" && protocol != "udp" {
		return Path{}, fmt.Errorf("invalid transport endpoint")
	}
	if runtime.GOOS != "linux" || dst.IsLoopback() {
		return Route(ctx, dst)
	}
	raw, e := Exec(ctx, "ip", "-j", "route", "get", dst.String(), "ipproto", protocol, "dport", strconv.Itoa(int(ap.Port())))
	if e != nil {
		return Path{}, e
	}
	var routes []struct{ Dev, Prefsrc string }
	if json.Unmarshal(raw, &routes) != nil || len(routes) != 1 {
		return Path{}, fmt.Errorf("ambiguous route")
	}
	src, e := netip.ParseAddr(routes[0].Prefsrc)
	if e != nil {
		return Path{}, e
	}
	p, e := sourcePath(ctx, dst, src)
	if e == nil {
		e = VerifyPath(p, routes[0].Dev)
	}
	return p, e
}
func (p Path) Dialer(protocol, expected string) (*net.Dialer, error) {
	if expected != "" {
		if e := VerifyPath(p, expected); e != nil {
			return nil, e
		}
	}
	src, e := netip.ParseAddr(p.Source)
	if e != nil {
		return nil, e
	}
	local := netip.AddrPortFrom(src, 0)
	d := &net.Dialer{Timeout: 5 * time.Second}
	if protocol == "udp" {
		d.LocalAddr = net.UDPAddrFromAddrPort(local)
	} else {
		d.LocalAddr = net.TCPAddrFromAddrPort(local)
	}
	if !src.IsLoopback() {
		d.Control = func(_, _ string, c syscall.RawConn) error {
			var err error
			if e := c.Control(func(fd uintptr) { err = bindDevice(fd, p, src.Is6()) }); e != nil {
				return e
			}
			return err
		}
	}
	return d, nil
}
func (p Path) Dial(ctx context.Context, protocol, address, expected string) (net.Conn, error) {
	d, e := p.Dialer(protocol, expected)
	if e != nil {
		return nil, e
	}
	conn, e := d.DialContext(ctx, protocol, address)
	if e != nil {
		return nil, e
	}
	actual, e := netip.ParseAddrPort(conn.LocalAddr().String())
	if e != nil || actual.Addr().Unmap().String() != p.Source {
		conn.Close()
		return nil, fmt.Errorf("unexpected source address")
	}
	return conn, nil
}
