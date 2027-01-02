package installer

import (
	"strings"
	"testing"
)

func TestDigestManifest(t *testing.T) {
	asset := "ocserv-tuner-v0.2.0-linux-amd64.tar.gz"
	line := strings.Repeat("a", 64) + "  " + asset + "\n"
	got, e := digest(asset, strings.NewReader(line))
	if e != nil || got != strings.Repeat("a", 64) {
		t.Fatal(got, e)
	}
	for _, raw := range []string{line + line, strings.Replace(line, "ocserv", "../ocserv", 1), "short  " + asset + "\n"} {
		if _, e = digest(asset, strings.NewReader(raw)); e == nil {
			t.Fatal(raw)
		}
	}
	if _, e = digest("ocserv-tuner-v0.2.0-linux-arm64.tar.gz", strings.NewReader(line)); e == nil {
		t.Fatal("missing asset should fail")
	}
}
