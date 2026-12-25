package transaction

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func TestSnapshotRetention(t *testing.T) {
	s, e := Open(filepath.Join(t.TempDir(), "store"))
	if e != nil {
		t.Fatal(e)
	}
	op := tuning.Operation{Key: "dpd", Before: "90"}
	for i := 0; i < 25; i++ {
		id := ID(fmt.Sprintf("snap-%02d", i))
		if e = s.SaveSnapshot(Snapshot{ID: id, Created: time.Unix(int64(i), 0), Manual: i == 0, Protected: i == 1 || i == 2, Operations: []tuning.Operation{op}}); e != nil {
			t.Fatal(e)
		}
		if e = s.baseline([]tuning.Operation{op}); e != nil {
			t.Fatal(e)
		}
		op.Before = "30"
	}
	b, e := s.LoadSnapshot("baseline")
	if e != nil || b.Operations[0].Before != "90" {
		t.Fatal(b, e)
	}
	if e = s.Prune(time.Now()); e != nil {
		t.Fatal(e)
	}
	ids, e := s.ListSnapshots()
	if e != nil || len(ids) != 23 {
		t.Fatal(ids, e)
	}
	for _, id := range []ID{"snap-00", "snap-01", "snap-02"} {
		if _, e = s.LoadSnapshot(id); e != nil {
			t.Fatal(e)
		}
	}
	if e = os.WriteFile(filepath.Join(s.Root, "snapshots", "snap-00.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = s.LoadSnapshot("snap-00"); e == nil {
		t.Fatal("corruption")
	}
}
