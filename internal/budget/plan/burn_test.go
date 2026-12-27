package plan

import (
	"testing"
	"time"
)

func TestNewBurn(t *testing.T) {
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		r    Result
		left float64 // hours to the deadline
		was  bool
		on   bool
		from float64 // hours from now
	}{
		{"fresh week waits", Result{U7: 0.05, M5: 300}, 160, false, false, 160 - 38},
		{"last day, half unspent", Result{U7: 0.5, M5: 300}, 20, false, true, 0},
		{"near the line stays off", Result{U7: 0.5, M5: 300}, 24, false, false, 4},
		{"near the line stays on", Result{U7: 0.5, M5: 300}, 24, true, true, 0},
		{"used up", Result{U7: 1, M5: 300}, 3, true, false, 3},
		{"deadline passed", Result{U7: 0.2, M5: 300}, -1, true, false, 0},
	} {
		dl := now.Add(time.Duration(c.left * float64(time.Hour)))
		b := NewBurn(c.r, now, dl, 0.125, 1, 1, c.was)
		if b.Now != c.on {
			t.Errorf("%s: now=%v (%+v)", c.name, b.Now, b)
		}
		if c.left > 0 && b.From.Sub(now).Hours()-c.from > 0.01 || c.from-b.From.Sub(now).Hours() > 0.01 && c.left > 0 {
			t.Errorf("%s: from +%.2fh, want +%.2fh", c.name, b.From.Sub(now).Hours(), c.from)
		}
	}
}
