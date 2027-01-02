package installer

import "testing"

func TestReleaseAssets(t *testing.T) {
	names := map[string]bool{}
	for _, p := range Platforms {
		name, e := AssetName("v0.1.0", p.OS, p.Arch)
		if e != nil || names[name] {
			t.Fatal(name, e)
		}
		names[name] = true
	}
	if len(names) != 2 {
		t.Fatal(names)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if !names["ocserv-tuner-v0.1.0-linux-"+arch+".tar.gz"] {
			t.Fatal(names)
		}
	}
	for _, bad := range [][2]string{{"linux", "arm"}, {"darwin", "arm64"}, {"windows", "amd64"}} {
		if _, e := AssetName("v0.1.0", bad[0], bad[1]); e == nil {
			t.Fatalf("unexpected platform %v", bad)
		}
	}
}
