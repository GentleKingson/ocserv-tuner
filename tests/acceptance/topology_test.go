package main

import "testing"

func TestRunnerIsolation(t *testing.T) {
	a := NetworkState{Route: "default", DNS: "example", Boot: "a"}
	b := NetworkState{Route: a.Route, DNS: a.DNS, Boot: "b", SSH: true, Tunnel: true, DTLS: true, Reconnect: true, Timeout: true, Commit: true}
	if e := CheckTopology(a, b); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []func(*NetworkState){func(x *NetworkState) { x.Route = "tun0" }, func(x *NetworkState) { x.DNS = "" }, func(x *NetworkState) { x.Tunnel = false }, func(x *NetworkState) { x.Boot = "a" }} {
		x := b
		bad(&x)
		if CheckTopology(a, x) == nil {
			t.Fatal(x)
		}
	}
}
func TestDuringTunnel(t *testing.T) {
	a := NetworkState{Route: "r", DNS: "d"}
	if CheckRunner(a, NetworkState{Route: "r", DNS: "vpn"}) == nil {
		t.Fatal("temporary DNS hijack")
	}
}

func TestConditions(t *testing.T) {
	evidence := []string{"low", "normal", "regional", "long", "weak", "severe", "asymmetric", "CPU", "TUN-FQ-RESTORE"}
	if !conditionsPassed(evidence) {
		t.Fatal("complete matrix rejected")
	}
	for i := range evidence {
		partial := append([]string{}, evidence...)
		partial[i] = ""
		if conditionsPassed(partial) {
			t.Fatal("missing", evidence[i])
		}
	}
}
