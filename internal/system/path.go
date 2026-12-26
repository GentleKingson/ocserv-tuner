package system

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

func Route(ctx context.Context, dst netip.Addr) (Path, error) {
	var p Path
	if !dst.IsValid() || dst.IsUnspecified() || dst.IsMulticast() {
		return p, fmt.Errorf("invalid destination")
	}
	// UDP connect selects a local address without sending a datagram.
	c, e := new(net.Dialer).DialContext(ctx, "udp", netip.AddrPortFrom(dst, 9).String())
	if e != nil {
		return p, e
	}
	src := c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
	c.Close()
	return sourcePath(ctx, dst, src)
}
func sourcePath(ctx context.Context, dst, src netip.Addr) (Path, error) {
	var p Path
	devices, e := net.Interfaces()
	if e != nil {
		return p, e
	}
	for _, d := range devices {
		addrs, err := d.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			prefix, err := netip.ParsePrefix(a.String())
			if err != nil || prefix.Addr().Unmap() != src.WithZone("") {
				continue
			}
			if src.Zone() != "" && src.Zone() != d.Name && src.Zone() != strconv.Itoa(d.Index) {
				continue
			}
			if p.Device != "" && p.Device != d.Name {
				return Path{}, fmt.Errorf("ambiguous source interface")
			}
			p.Device = d.Name
			p.Source = src.String()
			p.Destination = dst.String()
			p.Index = d.Index
			p.Outer = "unknown"
			p.Metrics = map[string]Measurement[uint64]{"mtu": Valid("interface", uint64(d.MTU))}
			for _, key := range []string{"rx_bytes", "tx_bytes", "cpu", "dns_servers", "wireless"} {
				p.Metrics[key] = Measurement[uint64]{Status: "unavailable", Source: "platform"}
			}
			observePath(ctx, &p)
		}
	}
	if p.Device == "" {
		return p, fmt.Errorf("no source interface")
	}
	return p, nil
}
func VerifyPath(p Path, expected string) error {
	if expected == "" || p.Device != expected {
		return fmt.Errorf("unexpected interface")
	}
	for _, v := range []string{p.Source, p.Destination} {
		if _, e := netip.ParseAddr(v); e != nil {
			return e
		}
	}
	return nil
}
func (p Path) SameRoute(q Path) bool {
	return p.Device == q.Device && p.Index == q.Index && p.Source == q.Source && p.Destination == q.Destination && p.Outer == q.Outer
}
func dnsCount(p *Path) {
	if raw, e := Read("/etc/resolv.conf"); e == nil {
		var n uint64
		for line := range strings.SplitSeq(raw, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "nameserver ") {
				n++
			}
		}
		p.Metrics["dns_servers"] = Valid("resolv.conf", n)
	}
}
