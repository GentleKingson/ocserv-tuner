package benchmark

import (
	"net/netip"
	"testing"
	"time"
)

func TestLossAndGoodput(t *testing.T) {
	l := Loss([]uint64{1, 3, 3, 2, 6}, 6)
	if l.Lost != 2 || l.Duplicates != 1 || l.Reordered != 1 || Goodput(1e6, 2*time.Second) != 4e6 || Goodput(1, 0) != 0 {
		t.Fatal(l)
	}
	p, _ := Preset("quick")
	p.Flows = 4
	server, e := Listen(t.Context(), netip.MustParseAddr("127.0.0.1"), p)
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	c, e := Pair(t.Context(), server.Addr(), server.Credential())
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	for _, d := range []string{"upload", "download", "both", "udp"} {
		sample, e := c.Measure(t.Context(), Round{Direction: d, Bytes: 65536, Flows: 4, Number: 1, Rate: 10000000})
		if e != nil || sample.Bytes == 0 || sample.Bytes > 65536 || sample.BPS <= 0 {
			t.Fatal(d, sample, e)
		}
	}
}
