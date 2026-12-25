package benchmark

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentQuota(t *testing.T) {
	b := NewBudget(5 << 20)
	var w sync.WaitGroup
	var sum atomic.Uint64
	for range 8 {
		w.Go(func() { sum.Add(b.Take(1 << 20)) })
	}
	w.Wait()
	f, e := Preset("full")
	if e != nil || f.Bytes != 1<<30 || sum.Load() != 5<<20 || b.Take(1) != 0 {
		t.Fatal(sum.Load(), f, e)
	}
	b = NewBudget(8)
	b.until = time.Now().Add(-time.Second)
	if b.Take(8) != 0 {
		t.Fatal("deadline")
	}
	if _, e = Estimate(100, 0); e == nil {
		t.Fatal("rate")
	}
}
