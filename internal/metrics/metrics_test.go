package metrics

import "testing"

func TestSummarize(t *testing.T) {
	xs := make([]float64, 100)
	for i := range xs {
		xs[i] = float64(100 - i)
	}
	s := Summarize(xs)
	if s.N != 100 || s.P50 != 50 || s.P95 != 95 || s.P99 != 99 || s.Max != 100 || s.Mean != 50.5 {
		t.Errorf("%+v", s)
	}
	if xs[0] != 100 {
		t.Error("input was sorted in place")
	}
	if one := Summarize([]float64{3}); one.P50 != 3 || one.P99 != 3 {
		t.Errorf("%+v", one)
	}
	if (Summarize(nil) != Summary{}) {
		t.Error("empty input")
	}
}
