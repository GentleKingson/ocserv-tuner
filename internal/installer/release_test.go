package installer

import (
	"strings"
	"testing"
)

func TestReleaseIdentity(t *testing.T) {
	line := strings.Repeat("a", 64) + "  ocserv_1.6.0-2.deb12_amd64.deb\n"
	a, e := Resolve("1.6.0-2", "deb12", "amd64", strings.NewReader(line))
	if e != nil || a.Version != "1.6.0-2~deb12" {
		t.Fatal(a, e)
	}
	for _, raw := range []string{line + line, strings.Replace(line, "ocserv", "../ocserv", 1), strings.Replace(line, "deb12", "ubuntu24.04", 1)} {
		if _, e = Resolve("1.6.0-2", "deb12", "amd64", strings.NewReader(raw)); e == nil {
			t.Fatal(raw)
		}
	}
	if _, e = Resolve("1.6.0-2", "deb12", "arm64", strings.NewReader(line)); e == nil {
		t.Fatal("arch")
	}
	armHash := strings.Repeat("b", 64)
	armName := "ocserv_1.6.0-2.deb12_arm64.deb"
	arm, e := Resolve("1.6.0-2", "deb12", "arm64", strings.NewReader(line+armHash+"  "+armName+"\n"))
	if e != nil || arm.Name != armName || arm.SHA256 != armHash || arm.Version != a.Version {
		t.Fatal(arm, e)
	}
	if _, e = Resolve("1.6.0", "deb12", "amd64", strings.NewReader(strings.Replace(line, "-2.", "-1.", 1))); e != nil {
		t.Fatal(e)
	}
	if Verify(t.Context(), a, "release_test.go") == nil {
		t.Fatal("digest")
	}
}
