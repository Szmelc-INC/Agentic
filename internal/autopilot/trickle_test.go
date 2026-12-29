package autopilot

import (
	"context"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
)

// Idle trickle runs back off: 15 min, doubling, until one works, the 5h
// window resets or a human switches trickle on.
func TestTrickleCooldown(t *testing.T) {
	ctx := context.Background()
	e, u := engine(t, at("HIGH", 0, 0.9, 0.5), someTasks...)
	now := time.Now()
	e.St.Now = func() time.Time { return now }
	_ = e.St.Put("rank.for", now.Unix()+200*60) // this window is ranked
	_ = e.St.Touch("curator.last")
	tick := func(want int, what string) {
		t.Helper()
		if err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if len(u.jobs) != want {
			t.Fatalf("%s: %d spawns, want %d", what, len(u.jobs), want)
		}
	}
	run := func(d time.Duration, result string) {
		t.Helper()
		now = now.Add(d)
		if err := e.Ended(ctx, RoleTrickle, result); err != nil {
			t.Fatal(err)
		}
	}

	tick(1, "first run")
	run(12*time.Second, "success")
	tick(1, "right after an idle run")
	now = now.Add(14 * time.Minute)
	tick(1, "in the cooldown")
	now = now.Add(2 * time.Minute)
	tick(2, "cooldown over")
	run(12*time.Second, "success")
	now = now.Add(29 * time.Minute)
	tick(2, "second cooldown is twice as long")
	now = now.Add(2 * time.Minute)
	tick(3, "second cooldown over")

	run(5*time.Minute, "success")
	tick(4, "a long run clears it")
	run(12*time.Second, "success")
	tick(4, "idle again")
	now = now.Add(16 * time.Minute)
	tick(5, "the doubling started over")

	done := append([]Task{}, someTasks...)
	done[0].Status = "done" // T-0001 was offered to the running worker
	e.Tasks = fakeTasks(done)
	run(50*time.Second, "success")
	tick(6, "a short run that closed an item")

	run(12*time.Second, "success") // T-0001 is not in this run's queue any more
	tick(6, "an item closed by an earlier run does not count")
	if err := e.SetTrickle(true); err != nil {
		t.Fatal(err)
	}
	tick(7, "trickle on ends the cooldown")

	run(12*time.Second, "success")
	e.Budget = fakeBudget(at("HIGH", 0, 0.02, 0.5)) // 5h reset without a hold before it
	_ = e.St.Put("rank.for", now.Unix()+200*60)
	tick(7, "no agents in the budget")
	if e.St.Has("trickle.cool") || e.St.Has("trickle.idle") {
		t.Fatal("cooldown survived the 5h reset")
	}
}

// `trickle off` lasts until the 5h reset: not shorter when usage is low, not
// longer when the window ended without a hold.
func TestTrickleOffUntilReset(t *testing.T) {
	ctx := context.Background()
	e, u := engine(t, at("HIGH", 0, 0.1, 0.5), someTasks...)
	now := time.Now()
	e.St.Now = func() time.Time { return now }
	_ = e.St.Touch("curator.last")
	tick := func(p plan.Result, off bool, what string) {
		t.Helper()
		e.Budget = fakeBudget(p)
		_ = e.St.Put("rank.for", now.Unix()+int64(p.M5)*60) // ranked
		if err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if e.St.Has("trickle-off") != off {
			t.Fatalf("%s: trickle-off = %v, want %v", what, !off, off)
		}
	}
	plan5 := func(u5 float64, m5 int, src string) plan.Result {
		p := at("HIGH", 0, u5, 0.5)
		p.M5, p.Src = m5, src
		return p
	}
	runs := func() (n int) {
		for _, j := range u.jobs { // the ranker runs too, while no window is open
			if j.ID == RoleTrickle {
				n++
			}
		}
		return n
	}
	off := func() {
		t.Helper()
		if err := e.SetTrickle(false); err != nil {
			t.Fatal(err)
		}
	}

	off()
	tick(plan5(0, 300, "live-oauth"), true, "window not open")
	tick(plan5(0.1, 10, "snapshots FALLBACK"), true, "no live plan")
	if e.St.Get("trickle-off") != "" {
		t.Fatal("stamped without a live, open window")
	}
	tick(plan5(0.1, 200, "live-oauth"), true, "early in the window")
	now = now.Add(190 * time.Minute)
	tick(plan5(0.9, 10, "live-oauth"), true, "end of the window")
	if runs() != 0 {
		t.Fatal("trickle ran while off")
	}

	now = now.Add(11 * time.Minute)
	off() // again, just after the reset: the old stamp must not end it
	tick(plan5(0.02, 299, "live-oauth"), true, "switched off again in the new window")
	now = now.Add(300 * time.Minute)
	tick(plan5(0.02, 299, "live-oauth"), false, "5h reset without a hold")
	if e.St.Has("hold") {
		t.Fatal("this test must not hold")
	}
	now = now.Add(200 * time.Minute)
	tick(plan5(0.9, 99, "live-oauth"), false, "end of the next window")
	if runs() != 1 {
		t.Fatalf("%d trickle runs after the reset, want 1", runs())
	}
}
