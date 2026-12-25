package tuning

import (
	"errors"
	"math/big"
	"strings"
)

var errRange = errors.New("invalid units or value out of range")

func quantity(s string, units map[string]int64) (uint64, error) {
	if len(s) > 64 {
		return 0, errRange
	}
	for suffix, m := range units {
		raw, ok := strings.CutSuffix(s, suffix)
		if !ok || strings.Trim(raw, "0123456789.") != "" {
			continue
		}
		v, ok := new(big.Rat).SetString(raw)
		if !ok {
			break
		}
		v.Mul(v, big.NewRat(m, 1))
		if v.Sign() > 0 && v.IsInt() && v.Num().IsUint64() {
			return v.Num().Uint64(), nil
		}
	}
	return 0, errRange
}
func Bandwidth(s string) (uint64, error) {
	return quantity(s, map[string]int64{"bps": 1, "Kbps": 1000, "Mbps": 1000000, "Gbps": 1000000000})
}
func Memory(s string) (uint64, error) {
	return quantity(s, map[string]int64{"B": 1, "KiB": 1024, "MiB": 1 << 20, "GiB": 1 << 30})
}
