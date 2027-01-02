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

func TestLegacyPersistedFields(t *testing.T) {
	s, e := Open(filepath.Join(t.TempDir(), "store"))
	if e != nil {
		t.Fatal(e)
	}
	p := tuning.Plan{
		Schema: 1,
		Intent: tuning.Intent{AdaptiveFloor: 1200000, ActiveFlows: 4},
		Operations: []tuning.Operation{{
			Kind: "qdisc", Key: "qdisc", Before: "fq_codel", Target: "fq maxrate 1000000", FlowLimit: 256,
		}},
		// Produced by v0.2.2 before managed operation fields existed.
		Digest: "8a2d49e56f0cb7857a1185fe2d133489ef536a797d76c8f3bfc6deb6a4b5aa1b",
	}
	id, e := s.Claim("apply")
	if e != nil {
		t.Fatal(e)
	}
	if e := s.Prepare(id, p); e != nil {
		t.Fatal(e)
	}
	if got, e := s.Plan(id); e != nil || got.Intent.AdaptiveFloor != 1200000 || got.Intent.ActiveFlows != 4 || got.Operations[0].FlowLimit != 256 {
		t.Fatalf("failed to load legacy plan: %+v err=%v", got, e)
	}
	if e := s.Record(id, Entry{
		AutoStage: "prepared", PreviousRate: 800000, PreviousUnlimited: true, Stage: "verified",
	}); e != nil {
		t.Fatal(e)
	}
	entries, e := s.Entries(id)
	if e != nil || len(entries) != 1 || entries[0].AutoStage != "prepared" || entries[0].PreviousRate != 800000 || !entries[0].PreviousUnlimited {
		t.Fatalf("failed to load legacy journal entry: %+v err=%v", entries, e)
	}
}
