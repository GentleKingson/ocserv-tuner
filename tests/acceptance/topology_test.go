package main

import (
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

func TestGuestImages(t *testing.T) {
	raw, err := os.ReadFile("images")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for dist, target := range map[string]string{"bookworm": "deb12", "trixie": "deb13", "jammy": "ubuntu22.04", "noble": "ubuntu24.04", "resolute": "ubuntu26.04"} {
		for _, arch := range []string{"amd64", "arm64"} {
			want[dist+" "+arch] = target
		}
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Split(line, " ")
		if len(fields) != 5 {
			t.Fatal(line)
		}
		key := fields[0] + " " + fields[1]
		digest, err := hex.DecodeString(fields[3])
		if target, ok := want[key]; !ok || target != fields[2] || err != nil || len(digest) != 32 || !strings.Contains(fields[4], "-"+fields[1]) {
			t.Fatal(line)
		}
		delete(want, key)
	}
	if len(want) != 0 {
		t.Fatal("missing guest images", want)
	}
}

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
