package autopilot

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/budget/promo"
)

var paceNow = time.Date(2026, 12, 27, 8, 0, 0, 0, time.Local)

func TestPace(t *testing.T) {
	week := plan.Result{U5: 0.1, U7: 0.05, H7: 160, M5: 240}
	end := plan.Result{U5: 0.1, U7: 0.4, H7: 20, M5: 240}
	ends := func(d time.Duration, by string) promo.State {
		return promo.State{Current: &promo.Promo{Factor: 2, Until: paceNow.Add(d), Confirmed: by}}
	}
	for _, c := range []struct {
		name          string
		manual        float64
		p             plan.Result
		f             PaceFacts
		ratio         float64
		max           int
		speedrun      bool
		deadlineHours float64
	}{
		{"nothing known → config", 0, week, PaceFacts{}, 0.2, 2, false, 160},
		{"measured replaces the default", 0, week, PaceFacts{Ratio: 0.125}, 0.125, 2, false, 160},
		{"manual pace is never slowed down", 0.05, week, PaceFacts{Ratio: 0.125}, 0.05, 2, false, 160},
		{"measured may speed the manual pace up", 0.2, week, PaceFacts{Ratio: 0.06}, 0.06, 2, false, 160},
		{"unspent allowance near the reset → speedrun", 0.05, end, PaceFacts{Ratio: 0.125}, 0.05, 0, true, 20},
		{"manual ratio alone does not fake a speedrun", 0.05, plan.Result{U5: 0.1, U7: 0.7, H7: 30, M5: 240}, PaceFacts{Ratio: 0.125}, 0.05, 2, false, 30},
		{"promo end is the deadline", 0, week, PaceFacts{Ratio: 0.125, Promo: ends(30*time.Hour, promo.ByOwner)}, 0.125, 0, true, 30},
		{"unconfirmed promo is ignored", 0, week, PaceFacts{Ratio: 0.125, Promo: ends(30*time.Hour, "")}, 0.125, 2, false, 160},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Limits.RegMaxWorkers, cfg.Limits.Ratio = 2, c.manual
			got, pc := cfg.pace(c.p, paceNow, c.f, false)
			if pc.Ratio != c.ratio || got.Limits.RegMaxWorkers != c.max || pc.Burn.Now != c.speedrun {
				t.Fatalf("ratio=%v max=%d speedrun=%v", pc.Ratio, got.Limits.RegMaxWorkers, pc.Burn.Now)
			}
			if h := pc.Burn.Deadline.Sub(paceNow).Hours(); math.Abs(h-c.deadlineHours) > 0.01 {
				t.Fatalf("deadline in %.1f h", h)
			}
			got.Limits.RegMaxWorkers = cfg.Limits.RegMaxWorkers
			if got.Limits != cfg.Limits {
				t.Fatal("pace changed another limit")
			}
		})
	}
}

// week simulates one 7d window under the regulator: every worker burns burn of
// the 5h window per hour, a full 5h window costs truth of the 7d one, believed
// is what the sensor reports (0 = auto pace off). freeAt is the hour of a free
// 7d reset, promoEnd the hour a confirmed promo ends (0 = none). It returns the
// unspent share, the highest u5, u7 at promoEnd and the highest cap an hour later.
func week(t *testing.T, truth, believed float64, cap, freeAt, promoEnd int) (unspent, peak5, atEnd float64, capAfter int) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Limits.RegMaxWorkers, cfg.Limits.Land5 = cap, 0.97
	const step, burn = 10, 0.10 // minutes; u5 per worker and hour
	var st RegState
	var u5, u7 float64
	was, level := false, 1
	f := PaceFacts{Ratio: believed}
	if promoEnd > 0 {
		f.Promo.Current = &promo.Promo{Factor: 2, Until: paceNow.Add(time.Duration(promoEnd) * time.Hour), Confirmed: promo.ByOwner}
	}
	for m := 0; m < 7*24*60; m += step {
		if m%300 == 0 {
			u5 = 0
		}
		if freeAt > 0 && m == freeAt*60 {
			u7 = 0
		}
		p := plan.Result{U5: u5, U7: u7, H7: 168 - float64(m)/60, M5: 300 - m%300}
		now := paceNow.Add(time.Duration(m) * time.Minute)
		if m%30 == 0 {
			c, ratio := cfg, cfg.ratioAt(now)
			if believed > 0 {
				var pc Pace
				c, pc = cfg.pace(p, now, f, was)
				ratio, was = pc.Ratio, pc.Burn.Now
			}
			var d RegDecision
			st, d = c.regulateStep(st, RegSample{At: now.Unix(), U5: u5, U7: u7, H7: p.H7, M5: p.M5}, Ladder[level].Max, ratio)
			level = d.To
		}
		if u5 < cfg.Limits.Spawn5 && u7 < cfg.Limits.Hold7 {
			d := burn * float64(Ladder[level].Max) * step / 60
			u5, u7 = u5+d, u7+d*truth
		}
		peak5 = math.Max(peak5, u5)
		if m <= promoEnd*60 {
			atEnd = u7
		} else if m > promoEnd*60+60 && m < 6*24*60 {
			capAfter = max(capAfter, Ladder[level].Max)
		}
	}
	return 1 - u7, peak5, atEnd, capAfter
}

// Auto pace against the frozen regulator on the same weeks, and the brake: a
// sensor that is wrong by a lot must stay inside the 5h and 7d limits.
func TestAutoPaceBeatsFrozen(t *testing.T) {
	for _, c := range []struct {
		name          string
		truth, belief float64
		cap, freeAt   int
		better        bool
	}{
		{"steady week", 0.125, 0.125, 1, 0, false},
		{"free reset on day 5", 0.125, 0.125, 1, 110, true},
		{"promo: 7d twice as large", 0.0625, 0.0625, 1, 0, true},
		{"brake: ratio believed 4x too small", 0.125, 0.03, 1, 0, false},
		{"brake: ratio believed 4x too large", 0.125, 0.5, 1, 0, false},
	} {
		frozen, _, _, _ := week(t, c.truth, 0, c.cap, c.freeAt, 0)
		auto, peak, _, _ := week(t, c.truth, c.belief, c.cap, c.freeAt, 0)
		t.Logf("%-36s unspent: frozen %.0f%%, auto %.0f%%, peak u5 %.0f%%", c.name, frozen*100, auto*100, peak*100)
		if c.better && auto > frozen-0.05 {
			t.Errorf("%s: auto leaves %.2f, frozen %.2f", c.name, auto, frozen)
		}
		if peak > 0.97 || auto < 0 {
			t.Errorf("%s: limits broken, u5 %.2f, unspent %.2f", c.name, peak, auto)
		}
	}
}

// Holiday 2026: the promo ends 21 h into a fresh week. The speedrun moves work
// before that end, then the pace is steady again and the week still ends spent.
func TestPromoEndSpeedrun(t *testing.T) {
	frozen, _, before, _ := week(t, 0.125, 0, 1, 0, 21)
	auto, peak, atEnd, capAfter := week(t, 0.125, 0.125, 1, 0, 21)
	t.Logf("spent before the promo ends: frozen %.0f%%, auto %.0f%%; unspent at the reset: %.0f%% / %.0f%%; peak u5 %.0f%%",
		before*100, atEnd*100, frozen*100, auto*100, peak*100)
	if atEnd < 2*before || capAfter > 1 || peak > 0.97 || auto > 0.05 {
		t.Fatalf("spent %.2f (frozen %.2f), cap after %d, peak %.2f, unspent %.2f", atEnd, before, capAfter, peak, auto)
	}
}

func TestRegulateSpeedrun(t *testing.T) {
	e, _ := engine(t, plan.Result{Tier: "MAX", Agents: 5, U5: 0.02, U7: 0.4, H7: 10, M5: 290, Src: "live"})
	e.Cfg.Limits.RegMaxWorkers = 1
	e.Facts = func(time.Time) PaceFacts { return PaceFacts{Ratio: 0.125} }
	if _, err := e.RegulateNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.MaxWorkers() != 4 {
		t.Fatalf("speedrun: %d workers", e.MaxWorkers())
	}
	v := e.Look(context.Background(), 1)
	if v.Pace == nil || !strings.Contains(v.Pace.String(), "SPEEDRUN") {
		t.Fatalf("status: %+v", v.Pace)
	}
	e.Cfg.Limits.AutoPace = false // the off switch
	_ = e.St.Remove("regulate.json")
	if _, err := e.RegulateNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.MaxWorkers() != 1 {
		t.Fatalf("auto_pace off: %d workers", e.MaxWorkers())
	}
}
