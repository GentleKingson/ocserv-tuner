package benchmark

import (
	"math"
	"slices"
	"time"
)

type Latency struct {
	Count                                                         int
	Min, Mean, P50, P95, P99, Max, StdDev, Jitter, TimeoutPercent float64
}

func Statistics(times []time.Duration, attempts int) Latency {
	n := len(times)
	l := Latency{Count: n}
	if attempts > 0 {
		l.TimeoutPercent = 100 * float64(attempts-n) / float64(attempts)
	}
	if n == 0 {
		return l
	}
	ms := func(t time.Duration) float64 { return float64(t) / 1e6 }
	for i, d := range times {
		l.Mean += ms(d)
		if i > 0 {
			l.Jitter += ms((d - times[i-1]).Abs())
		}
	}
	l.Mean /= float64(n)
	l.Jitter /= float64(max(n-1, 1))
	for _, d := range times {
		l.StdDev += math.Pow(ms(d)-l.Mean, 2)
	}
	l.StdDev = math.Sqrt(l.StdDev / float64(n))
	v := slices.Sorted(slices.Values(times))
	quantile := func(q int) float64 { return ms(v[(q*n+99)/100-1]) }
	l.Min = ms(v[0])
	l.Max = ms(v[n-1])
	l.P50 = quantile(50)
	l.P95 = quantile(95)
	l.P99 = quantile(99)
	return l
}
func Goodput(bytes uint64, d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(bytes) * 8 / d.Seconds()
}
