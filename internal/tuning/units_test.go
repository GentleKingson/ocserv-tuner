package tuning

import (
	"math"
	"testing"
	"time"
)

func TestFlowBDP(t *testing.T) {
	b, e := BDP(500000000, 4, 160*time.Millisecond)
	p, pe := Packets(100000000, 1400, Throughput)
	_, z := BDP(1, 0, 1)
	_, o := BDP(math.MaxUint64, 1, time.Hour)
	if e != nil || pe != nil || b != 2500000 || p != 72 || z == nil || o == nil {
		t.Fatal(b, p, e, pe, z, o)
	}
	if n, e := Bandwidth("0.5Mbps"); n != 500000 || e != nil {
		t.Fatal(n, e)
	}
	for _, s := range []string{"0Mbps", "1MiB", "1/2Mbps", "1e100Mbps", "-2Mbps"} {
		if _, e := Bandwidth(s); e == nil {
			t.Error(s)
		}
	}
}
