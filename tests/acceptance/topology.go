package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type NetworkState struct {
	Route, DNS, Boot                              string
	SSH, Tunnel, DTLS, Reconnect, Timeout, Commit bool
}

func CheckRunner(a, b NetworkState) error {
	if a.Route == "" || a.DNS == "" || a.Route != b.Route || a.DNS != b.DNS {
		return fmt.Errorf("runner network changed")
	}
	return nil
}
func CheckTopology(a, b NetworkState) error {
	if e := CheckRunner(a, b); e != nil {
		return e
	}
	if a.Boot == "" || b.Boot == "" || a.Boot == b.Boot {
		return fmt.Errorf("missing guest reboot evidence")
	}
	if !b.SSH || !b.Tunnel || !b.DTLS || !b.Reconnect || !b.Timeout || !b.Commit {
		return fmt.Errorf("incomplete VPN or recovery evidence")
	}
	return nil
}
func conditionsPassed(passed []string) bool {
	for _, name := range []string{"low", "normal", "regional", "long", "weak", "severe", "asymmetric", "CPU", "TUN-FQ-RESTORE"} {
		if !slices.Contains(passed, name) {
			return false
		}
	}
	return true
}

func verify(dir string) error {
	var err error
	read := func(name string) string {
		b, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			err = e
		}
		return strings.TrimSpace(string(b))
	}
	a := NetworkState{Route: read("route.before"), DNS: read("dns.before"), Boot: read("boot.before")}
	b := NetworkState{Route: read("route.after"), DNS: read("dns.after"), Boot: read("boot.after")}
	passed := strings.Fields(read("passed"))
	if err != nil {
		return err
	}
	if !conditionsPassed(passed) {
		return fmt.Errorf("missing network or CPU pressure evidence")
	}
	ok := func(key string) bool { return slices.Contains(passed, key) }
	b.SSH = ok("SSH")
	b.Tunnel = ok("TCP") && ok("B") && ok("C") && ok("D") && ok("A")
	b.DTLS = ok("DTLS")
	b.Reconnect = ok("RECONNECT")
	b.Timeout = ok("TIMEOUT")
	b.Commit = ok("COMMIT") && ok("BOOT-RESTORE")
	for _, phase := range []string{"during", "reconnect"} {
		if e := CheckRunner(a, NetworkState{Route: read("route." + phase), DNS: read("dns." + phase)}); e != nil {
			return e
		}
	}
	if e := CheckTopology(a, b); e != nil {
		return e
	}
	status := read("lifecycle")
	if err != nil {
		return err
	}
	return CheckLifecycle(Evidence{Status: status, Passed: passed})
}
func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: acceptance RESULTS")
		os.Exit(2)
	}
	if e := verify(os.Args[1]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
	fmt.Println("VPN and recovery evidence verified")
}
