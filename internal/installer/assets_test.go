package installer

import (
	"testing"
)

func TestReleaseAssets(t *testing.T) {
	names := map[string]bool{}
	for _, p := range Platforms {
		name, e := AssetName("v0.1.0", p.Role, p.OS, p.Arch)
		if e != nil || names[name] {
			t.Fatal(name, e)
		}
		names[name] = true
	}
	if len(names) != 7 || !names["ocserv-tuner-client-v0.1.0-darwin-arm64.tar.gz"] || !names["ocserv-tuner-client-v0.1.0-windows-amd64.zip"] {
		t.Fatal(names)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if !names["ocserv-tuner-v0.1.0-linux-"+arch+".tar.gz"] || !names["ocserv-tuner-client-v0.1.0-linux-"+arch+".tar.gz"] {
			t.Fatal(names)
		}
	}
	if _, e := AssetName("v0.1.0", "server", "linux", "arm"); e == nil {
		t.Fatal("unexpected 32-bit ARM server")
	}
}
