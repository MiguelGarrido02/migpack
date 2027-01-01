package metrics

import (
	"math"
	"slices"
)

type Summary struct {
	N    int     `json:"n"`
	Mean float64 `json:"mean"`
	P50  float64 `json:"p50"`
	P95  float64 `json:"p95"`
	P99  float64 `json:"p99"`
	Max  float64 `json:"max"`
}

// Summarize uses nearest-rank percentiles.
func Summarize(xs []float64) Summary {
	if len(xs) == 0 {
		return Summary{}
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	rank := func(p float64) float64 {
		return s[max(0, int(math.Ceil(p*float64(len(s))))-1)]
	}
	sum := 0.0
	for _, x := range s {
		sum += x
	}
	return Summary{N: len(s), Mean: sum / float64(len(s)), P50: rank(0.5), P95: rank(0.95), P99: rank(0.99), Max: s[len(s)-1]}
}
