package events

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)

const step = 5 * time.Minute

// usage builds samples every step for n windows of 5h: u5 grows to peak over
// 4h of each window, u7 grows by r(window)*peak, both quantized to whole pct
// like the statusline.
func usage(n int, peak float64, r func(w int) float64, jitter float64, seed int64) []Sample {
	rng := rand.New(rand.NewSource(seed))
	var out []Sample
	u7 := 0.10
	r7 := t0.Add(6 * 24 * time.Hour)
	for w := 0; w < n; w++ {
		ws := t0.Add(time.Duration(w) * 5 * time.Hour)
		rw := r(w) * (1 + jitter*(2*rng.Float64()-1))
		base7 := u7
		for t := time.Duration(0); t < 5*time.Hour; t += step {
			f := math.Min(1, float64(t)/float64(4*time.Hour))
			u5 := peak * f
			u7 = base7 + rw*u5
			out = append(out, Sample{At: ws.Add(t), U5: q(u5), U7: q(u7), R5: ws.Add(5 * time.Hour), R7: r7})
		}
	}
	return out
}

func q(u float64) float64 { return math.Round(u*100) / 100 }

func flat(r float64) func(int) float64 { return func(int) float64 { return r } }

func kinds(ev []Event) (n5, n7, nl int) {
	for _, e := range ev {
		switch {
		case e.Kind == FreeReset && e.Window == "5h":
			n5++
		case e.Kind == FreeReset:
			n7++
		default:
			nl++
		}
	}
	return
}

func TestNormalResetsNoEvents(t *testing.T) {
	ev := Detect(usage(9, 0.8, flat(0.125), 0, 1), Config{})
	if len(ev) != 0 {
		t.Fatalf("want no events, got %v", ev)
	}
}

func TestNoiseNoFalseLimitChange(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		ev := Detect(usage(20, 0.7, flat(0.125), 0.25, seed), Config{})
		if _, _, nl := kinds(ev); nl != 0 {
			t.Fatalf("seed %d: false limits_changed %v", seed, ev)
		}
	}
}

func TestPromoStartEnd(t *testing.T) {
	r := func(w int) float64 {
		if w >= 6 && w < 14 {
			return 0.0625 // 7d twice as large relative to 5h
		}
		return 0.125
	}
	ev := Detect(usage(22, 0.8, r, 0.1, 3), Config{})
	if n5, n7, nl := kinds(ev); n5+n7 != 0 || nl != 2 {
		t.Fatalf("want 2 limits_changed, got %v", ev)
	}
	if f := ev[0].Factor; f < 0.4 || f > 0.65 {
		t.Fatalf("promo factor %v, want ~0.5", f)
	}
	if ev[1].Factor != 1 {
		t.Fatalf("end factor %v, want 1", ev[1].Factor)
	}
	start := t0.Add(6 * 5 * time.Hour)
	if d := ev[0].At.Sub(start); d < 0 || d > 5*time.Hour {
		t.Fatalf("promo start %v, want within a window of %v", ev[0].At, start)
	}
	cur, _ := Regimes(usage(22, 0.8, r, 0.1, 3), Config{})
	if cur.R != 0.125 {
		t.Fatalf("current regime %v, want base", cur.R)
	}
}

func TestFree7dMidWeek(t *testing.T) {
	s := usage(4, 0.6, flat(0.125), 0, 1)
	at := t0.Add(12 * time.Hour)
	for i := range s {
		if !s[i].At.Before(at) {
			s[i].U7 -= 0.30 // allowance returned, schedule unchanged
		}
	}
	ev := Detect(s, Config{})
	if n5, n7, nl := kinds(ev); n7 != 1 || n5+nl != 0 {
		t.Fatalf("want one 7d free reset, got %v", ev)
	}
	if e := ev[0]; !e.At.Equal(at) || math.Abs(e.Gained-0.30) > 0.011 {
		t.Fatalf("got %+v", e)
	}
}

func TestFree7dNewSchedule(t *testing.T) {
	s := usage(4, 0.6, flat(0.125), 0, 1)
	at := t0.Add(7 * time.Hour)
	for i := range s {
		if !s[i].At.Before(at) {
			s[i].U7, s[i].R7 = 0.01, at.Add(7*24*time.Hour)
		}
	}
	ev := Detect(s, Config{})
	if n5, n7, nl := kinds(ev); n7 != 1 || n5+nl != 0 {
		t.Fatalf("want one 7d free reset, got %v", ev)
	}
}

func TestEarly5h(t *testing.T) {
	s := usage(3, 0.8, flat(0.125), 0, 1)
	at := t0.Add(5*time.Hour + 2*time.Hour) // window 1, 3h before its reset
	for i := range s {
		if !s[i].At.Before(at) && s[i].At.Before(t0.Add(10*time.Hour)) {
			s[i].U5, s[i].R5 = 0, at.Add(5*time.Hour)
		}
	}
	// window 2 then follows the new schedule
	for i := range s {
		if !s[i].At.Before(t0.Add(10 * time.Hour)) {
			s[i].R5 = at.Add(5 * time.Hour)
		}
	}
	ev := Detect(s, Config{})
	if n5, n7, nl := kinds(ev); n5 != 1 || n7+nl != 0 {
		t.Fatalf("want one 5h free reset, got %v", ev)
	}
}

func TestLaggingOutliersIgnored(t *testing.T) {
	s := usage(4, 0.8, flat(0.125), 0, 1)
	// one stale sample from an idle session: lower usage, same window
	s[40].U5, s[40].U7 = 0.05, 0.02
	// one stale sample whose reset already passed
	s[70].R5, s[70].U5 = s[70].At.Add(-time.Hour), 0.9
	if ev := Detect(s, Config{}); len(ev) != 0 {
		t.Fatalf("want no events, got %v", ev)
	}
}

func TestGapAcrossScheduledReset(t *testing.T) {
	s := usage(4, 0.8, flat(0.125), 0, 1)
	var g []Sample
	for _, x := range s {
		if x.At.Before(t0.Add(4*time.Hour)) || !x.At.Before(t0.Add(6*time.Hour)) {
			g = append(g, x)
		}
	}
	if ev := Detect(g, Config{}); len(ev) != 0 {
		t.Fatalf("want no events, got %v", ev)
	}
}

func TestUnknownResetIgnored(t *testing.T) {
	s := usage(2, 0.8, flat(0.125), 0, 1)
	s[30].R5, s[30].R7, s[30].U5, s[30].U7 = time.Time{}, time.Time{}, 0, 0
	if ev := Detect(s, Config{}); len(ev) != 0 {
		t.Fatalf("want no events, got %v", ev)
	}
}

func TestScheduled7dReset(t *testing.T) {
	s := usage(3, 0.8, flat(0.125), 0, 1)
	r7 := t0.Add(6 * time.Hour)
	for i := range s {
		if s[i].At.Before(r7) {
			s[i].R7, s[i].U7 = r7, 0.9
		} else {
			s[i].R7, s[i].U7 = r7.Add(7*24*time.Hour), 0.01
		}
	}
	if ev := Detect(s, Config{}); len(ev) != 0 {
		t.Fatalf("want no events, got %v", ev)
	}
}

func TestStaleSessionIgnored(t *testing.T) {
	s := usage(3, 0.8, flat(0.125), 0, 1)
	for i := range s {
		s[i].Src = "a"
		if i >= 20 && i < 50 && i%2 == 0 { // idle session repeating an old reading
			s[i].Src, s[i].U5, s[i].U7 = "b", s[5].U5, s[5].U7
			s[i].R5, s[i].R7 = s[5].R5, s[5].R7
		}
	}
	if ev := Detect(s, Config{}); len(ev) != 0 {
		t.Fatalf("want no events, got %v", ev)
	}
}
