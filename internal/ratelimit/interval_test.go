package ratelimit

import (
	"math"
	"testing"
	"time"
)

// Redis counts in whole microseconds; the rounding must stay within 5% up to MaxRate.
func TestIntervalPrecision(t *testing.T) {
	for _, rate := range []float64{MinRate, 0.5, 1, 3, 7_000, 60_000, 66_667, MaxRate} {
		got := Limit{Rate: rate, Burst: 1}.interval()
		want := float64(time.Second) / rate
		if diff := math.Abs(float64(got)-want) / want; diff > 0.05 {
			t.Errorf("rate %v: interval %v, want %v (off by %.1f%%)", rate, got, time.Duration(want), diff*100)
		}
	}
}
