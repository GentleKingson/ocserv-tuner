package benchmark

import (
	"fmt"
	"math/big"
	"sync/atomic"
	"time"
)

type Budget struct {
	remaining atomic.Uint64
	until     time.Time
}

func NewBudget(limit uint64) *Budget { b := new(Budget); b.remaining.Store(limit); return b }
func (b *Budget) Take(request uint64) uint64 {
	for b.until.IsZero() || time.Now().Before(b.until) {
		n := b.remaining.Load()
		v := min(n, request)
		if b.remaining.CompareAndSwap(n, n-v) {
			return v
		}
	}
	return 0
}
func Estimate(bytes, rate uint64) (time.Duration, error) {
	if rate == 0 || bytes == 0 {
		return 0, fmt.Errorf("positive budget and rate required")
	}
	n := new(big.Int).SetUint64(bytes)
	n.Mul(n, big.NewInt(8000000000))
	n.Quo(n, new(big.Int).SetUint64(rate))
	if !n.IsInt64() {
		return 0, fmt.Errorf("duration overflow")
	}
	return time.Duration(n.Int64()), nil
}
