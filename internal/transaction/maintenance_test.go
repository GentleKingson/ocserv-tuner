package transaction

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInterruptedPackage(t *testing.T) {
	s, e := Open(filepath.Join(t.TempDir(), "store"))
	if e != nil {
		t.Fatal(e)
	}
	dir := filepath.Join(s.Root, "installation")
	if e = os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "pending.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if s.Maintenance(func() error { return nil }) == nil {
		t.Error("uninstall while pending")
	}
	if _, e = s.Claim("apply"); e == nil {
		t.Error("tuning while pending")
	}
}
