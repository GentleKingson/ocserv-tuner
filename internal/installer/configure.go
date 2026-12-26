package installer

import (
	"context"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

type Draft struct {
	ServerCA, Candidate                                                                    string
	NeedStart, NeedEnable                                                                  bool
	Applied                                                                                bool `json:"-"`
	Schema, Step                                                                           int
	Version, Config, Digest, Domain, Cert, Key, CA, Auth, Pool, IPv6, DNS, Routes, Exclude string
	Port, MTU                                                                              int
	Start, Enable, Verified                                                                bool   `json:"-"`
	Account                                                                                string `json:"-"`
}

func render(raw []byte, d Draft) ([]byte, error) {
	p, e := netip.ParsePrefix(d.Pool)
	if e != nil || !p.Addr().Is4() || p.Bits() > 30 || p.Masked() != p || d.MTU < 576 || d.MTU > 9000 {
		return nil, fmt.Errorf("invalid IPv4 pool or MTU")
	}
	auth := map[string]string{"plain": "plain[passwd=/etc/ocserv/passwd]", "pam": "pam", "certificate": "certificate"}[d.Auth]
	if auth == "" || d.Auth == "certificate" && d.CA == "" {
		return nil, fmt.Errorf("invalid authentication or missing CA")
	}
	vals := map[string]string{"auth": auth, "tcp-port": strconv.Itoa(d.Port), "udp-port": strconv.Itoa(d.Port), "server-cert": d.Cert, "server-key": d.Key, "ipv4-network": p.Addr().String(), "ipv4-netmask": net.IP(net.CIDRMask(p.Bits(), 32)).String(), "mtu": strconv.Itoa(d.MTU)}
	if d.CA != "" {
		vals["ca-cert"] = d.CA
	}
	if d.IPv6 != "" {
		v, e := netip.ParsePrefix(d.IPv6)
		if e != nil || !v.Addr().Is6() {
			return nil, fmt.Errorf("invalid IPv6 pool")
		}
		vals["ipv6-network"] = v.String()
	}
	var extra strings.Builder
	for _, key := range []string{"auth", "tcp-port", "udp-port", "server-cert", "server-key", "ca-cert", "ipv4-network", "ipv4-netmask", "ipv6-network", "mtu"} {
		v := vals[key]
		if v == "" {
			continue
		}
		if strings.ContainsAny(v, "\r\n#;\"\\") {
			return nil, fmt.Errorf("invalid %s", key)
		}
		fmt.Fprintf(&extra, "%s = %s\n", key, v)
	}
	for _, pair := range [][2]string{{"dns", d.DNS}, {"route", d.Routes}, {"no-route", d.Exclude}} {
		if pair[1] == "" && pair[0] == "no-route" {
			continue
		}
		for item := range strings.SplitSeq(pair[1], ",") {
			if pair[0] == "dns" {
				if _, e := netip.ParseAddr(item); e != nil {
					return nil, e
				}
			} else if item != "default" {
				route, e := netip.ParsePrefix(item)
				if e != nil {
					return nil, e
				}
				if route.Addr().Is4() {
					item = route.Masked().Addr().String() + "/" + net.IP(net.CIDRMask(route.Bits(), 32)).String()
				}
			}
			fmt.Fprintf(&extra, "%s = %s\n", pair[0], item)
		}
	}
	for line := range strings.SplitAfterSeq(string(raw), "\n") {
		k, _, _ := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if strings.HasPrefix(k, "[") {
			return nil, fmt.Errorf("use manage for multiple virtual hosts")
		}
		if _, ok := vals[k]; ok || k == "route" || k == "no-route" || k == "dns" || k == "ca-cert" || k == "ipv6-network" || k == "ipv6-subnet-prefix" {
			continue
		}
		extra.WriteString(line)
	}
	return []byte(extra.String()), nil
}
func checkPool(ctx context.Context, pool string) error {
	p, e := netip.ParsePrefix(pool)
	if e != nil {
		return e
	}
	b, e := system.Exec(ctx, "ip", "route", "show", "table", "all")
	if e != nil {
		return e
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == "default" {
			continue
		}
		if q, e := netip.ParsePrefix(f[0]); e == nil && p.Overlaps(q) {
			return fmt.Errorf("pool overlaps route %s", q)
		}
	}
	return nil
}
func account(ctx context.Context, user string) error {
	path := "/etc/ocserv/passwd"
	if st, e := os.Stat(path); e == nil && st.Size() > 0 {
		return nil
	} else if e != nil && !os.IsNotExist(e) {
		return e
	}
	if !regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$").MatchString(user) {
		return fmt.Errorf("supply --account or prepare /etc/ocserv/passwd")
	}
	tty, e := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if e != nil {
		return e
	}
	defer tty.Close()
	cmd := exec.CommandContext(ctx, "ocpasswd", "-c", path, user)
	cmd.Stdin = tty
	cmd.Stdout = tty
	cmd.Stderr = tty
	return cmd.Run()
}
func Configure(ctx context.Context, d Draft) (Readiness, error) {
	var result Readiness
	if e := certificate(d); e != nil {
		return result, e
	}
	e := Maintenance(func() error {
		if d.Config != Config || d.Digest == "" {
			return fmt.Errorf("missing installation baseline")
		}
		before, e := transaction.Capture(Config)
		if e != nil {
			return e
		}
		if d.Applied {
			if checksum(before.Data) != d.Candidate {
				return transaction.ErrDrift
			}
			if d.NeedStart && !d.Start || d.NeedEnable && !d.Enable {
				return fmt.Errorf("repeat requested --start / --enable to resume activation")
			}
			return activate(ctx, d, &result)
		}
		if checksum(before.Data) != d.Digest {
			return transaction.ErrDrift
		}
		if e = freePort(ctx, d.Port); e != nil {
			return e
		}
		if e = checkPool(ctx, d.Pool); e != nil {
			return e
		}
		b, e := render(before.Data, d)
		if e != nil {
			return e
		}
		if d.Auth == "plain" {
			if e = account(ctx, d.Account); e != nil {
				return e
			}
		}
		candidate := Root + "/candidate.conf"
		if e = save(candidate, b); e != nil {
			return e
		}
		if _, e = system.Exec(ctx, "ocserv", "--test-config", "--config", candidate); e != nil {
			return e
		}
		if e = save(Root+"/original.conf", before.Data); e != nil {
			return e
		}
		d.Candidate = checksum(b)
		d.NeedStart, d.NeedEnable = d.Start, d.Enable
		d.Step = 8
		if e = SaveDraft(DraftPath, d); e != nil {
			return e
		}
		if e = transaction.Replace(Config, before, b); e != nil {
			return e
		}
		return activate(ctx, d, &result)
	})
	return result, e
}
func activate(ctx context.Context, d Draft, result *Readiness) error {
	state, e := property(ctx, "ActiveState")
	if e != nil {
		return e
	}
	running := state == "active"
	if d.Start && !running {
		if e = ctl(ctx, "start", "ocserv.service"); e != nil {
			return e
		}
		running = true
	}
	if running {
		if e = waitListeners(ctx, d.Port, system.Exec); e != nil {
			return e
		}
	}
	if d.Enable {
		if e = ctl(ctx, "enable", "ocserv.service"); e != nil {
			return e
		}
	}
	*result = readiness(running, d.Verified)
	return nil
}
