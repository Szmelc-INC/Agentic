package autopilot

import (
	"context"
	"testing"
	"time"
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
