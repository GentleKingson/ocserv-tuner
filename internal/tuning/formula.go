package tuning

import (
	"math/big"
	"time"
)

type Mode string

const (
	Balanced   Mode = "balanced"
	Throughput Mode = "throughput"
	Latency    Mode = "latency"
	Stability  Mode = "stability"
	Auto       Mode = "auto"
)

type strategy struct {
	dpd, mobile, fallback                                      int
	tcpHalves, udpMS, queueMS, minPackets, maxPackets, percent uint64
	queue, alternative                                         string
}

var strategies = map[Mode]strategy{
	Balanced:   {90, 1800, 25, 3, 20, 3, 10, 32, 15, "fq_codel", ""},
	Throughput: {90, 1800, 25, 4, 40, 8, 16, 128, 25, "fq", "fq_codel"},
	Latency:    {60, 600, 20, 2, 5, 1, 5, 10, 10, "cake", "fq_codel"},
	Stability:  {30, 300, 15, 3, 30, 3, 10, 32, 15, "fq_codel", "cake"},
}

func ceil(num, den []uint64) (uint64, error) {
	product := func(values []uint64) *big.Int {
		n := big.NewInt(1)
		for _, v := range values {
			n.Mul(n, new(big.Int).SetUint64(v))
		}
		return n
	}
	a, b := product(num), product(den)
	if a.Sign() == 0 || b.Sign() == 0 {
		return 0, errRange
	}
	a.Add(a, b)
	a.Sub(a, big.NewInt(1))
	a.Quo(a, b)
	if !a.IsUint64() {
		return 0, errRange
	}
	return a.Uint64(), nil
}
func BDP(bps, flows uint64, rtt time.Duration) (uint64, error) {
	if rtt <= 0 {
		return 0, errRange
	}
	return ceil([]uint64{bps, uint64(rtt)}, []uint64{flows, 8e9})
}
func TCP(bps, flows uint64, rtt time.Duration, mode Mode) (uint64, error) {
	if rtt <= 0 {
		return 0, errRange
	}
	return ceil([]uint64{bps, uint64(rtt), strategies[mode].tcpHalves}, []uint64{flows, 16e9})
}
func UDP(peak uint64, mode Mode) (uint64, error) {
	return ceil([]uint64{peak, strategies[mode].udpMS}, []uint64{8000})
}
func Packets(bps uint64, mtu int, mode Mode) (int, error) {
	if mtu <= 0 || mtu > 65535 {
		return 0, errRange
	}
	s := strategies[mode]
	n, err := ceil([]uint64{bps, s.queueMS}, []uint64{8000, uint64(mtu)})
	if err != nil {
		return 0, err
	}
	return int(min(s.maxPackets, max(n, s.minPackets))), nil
}

// FQRate reserves 10% headroom and rounds down to whole bytes per second.
func FQRate(capacity, flows uint64) (uint64, error) {
	if flows == 0 {
		return 0, errRange
	}
	rate := (capacity/10*9 + capacity%10*9/10) / flows &^ 7
	if rate == 0 || rate >= 34359738360 {
		return 0, errRange
	}
	return rate, nil
}
