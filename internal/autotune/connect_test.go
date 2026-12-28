//go:build linux

package autotune

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPendingTunnelBelongsToWaitingInstance(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, pid := range []string{"self", "21", "22", "23"} {
		write(pid+"/cgroup", "0::/system.slice/ocserv.service\n")
		if err := os.Mkdir(filepath.Join(root, pid, "ns"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("net:[1]", filepath.Join(root, pid, "ns/net")); err != nil {
			t.Fatal(err)
		}
	}
	write("23/status", "Name:\ttuner\nPPid:\t21\nUid:\t0\n")
	write("21/fdinfo/9", "iff:\tvpns10\n")
	write("21/fdinfo/10", "iff:\tvpns1\n")
	write("23/environ", "REASON=connect\x00ID=22\x00DEVICE=vpns1\x00")
	check := func(want string) {
		t.Helper()
		got, err := pendingDevice(root, "23", "21", "ocserv.service")
		if got != want || (err == nil) != (want != "") {
			t.Fatal(got, err)
		}
	}
	check("vpns1")
	for file, bad := range map[string]string{
		"23/status":    "Name:\ttuner\nPPid:\t210\nUid:\t0\n",
		"23/environ":   "REASON=disconnect\x00ID=22\x00DEVICE=vpns1\x00",
		"22/cgroup":    "0::/system.slice/other.service\n",
		"21/fdinfo/10": "iff:\tvpns11\n",
	} {
		old, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		write(file, bad)
		check("")
		write(file, string(old))
	}
}
