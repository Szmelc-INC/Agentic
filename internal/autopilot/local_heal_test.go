package autopilot

// Self-heal of the local lane (T-0332): gate-flap debounce, dead runs, the
// resume cap, the stall watchdog and `local start` recovery, on a fake clock
// and fake harness units.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/gpugate"
)

// fakeClock is the engine's clock in these tests.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time                { return c.t }
func (c *fakeClock) add(d time.Duration) time.Time { c.t = c.t.Add(d); return c.t }

// healEngine: one local run loc-1 of T-0001 (doing, the lane's), active and
// running, its dir with an agent line in progress.md; T-0002 waits in the
// queue (a flap must not start it). Gate open since long ago.
func healEngine(t *testing.T) (*Engine, *fakeClock, *recTasks, *fakeLocal, *gateSwitch, string) {
	t.Helper()
	doing := task("T-0001", "doing", "P1", "autopilot via-local")
	doing.Assignee = "local"
	e, _, rt, l, g := localEngine(t, plan.Result{Agents: 1, Tier: "HIGH", Src: "live"}, doing,
		task("T-0002", "todo", "P1", "autopilot via-local"))
	clk := &fakeClock{t: time.Date(2026, 12, 27, 6, 0, 0, 0, time.Local)}
	e.St.Now = clk.now
	g.open = true
	dir := filepath.Join(e.Cfg.Local.OutDir, "T-0001", "1-1")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "progress.md"), []byte("# T-0001\n\n05:00:00 step 1: read the repo → next: plan\n"), 0o644)
	if err := e.saveRunsAt("local", []laneRun{{Task: "T-0001", Run: "loc-1", Driver: "ollama-uncensored", Attempt: 1,
		Started: clk.t.Add(-time.Hour).Unix(), Status: "active", Dir: dir}}); err != nil {
		t.Fatal(err)
	}
	l.live = true
	l.runs = []WrapiRun{{ID: "loc-1", Status: "running"}}
	return e, clk, rt, l, g, dir
}

func row(t *testing.T, e *Engine, run string) laneRun {
	t.Helper()
	for _, r := range e.runsAt("local") {
		if r.Run == run {
			return r
		}
	}
	t.Fatalf("no row %s in %+v", run, e.runsAt("local"))
	return laneRun{}
}

// 10 flaps in 3 min (DND on/off): one pause at once, no resume, no new start
// while it flaps; one resume once the gate stayed open resume_after (60 s).
func TestLocalFlapDebounce(t *testing.T) {
	e, clk, _, l, g, _ := healEngine(t)
	ctx := context.Background()
	flip := func(open bool) {
		g.open, g.since = open, clk.t
		if err := e.LocalSync(ctx); err != nil { // the watcher's hook on every change
			t.Fatal(err)
		}
	}
	for i := range 20 { // 10 close+open pairs, 9 s apart = 3 min
		flip(i%2 == 1)
		if i%7 == 0 { // the timer's ticks land in between
			if err := e.Tick(ctx); err != nil {
				t.Fatal(err)
			}
		}
		clk.add(9 * time.Second)
	}
	if len(l.stops) != 1 || len(l.resumes) != 0 || len(l.starts) != 0 || row(t, e, "loc-1").Status != "paused" {
		t.Fatalf("during flaps: stops %v resumes %v starts %d row %+v", l.stops, l.resumes, len(l.starts), row(t, e, "loc-1"))
	}
	// Steady open (the last flip opened it): 30 s is not enough, 60 s is.
	clk.t = g.since.Add(30 * time.Second)
	_ = e.Tick(ctx)
	if len(l.resumes) != 0 {
		t.Fatalf("resumed after 30 s: %v", l.resumes)
	}
	clk.t = g.since.Add(61 * time.Second)
	_ = e.Tick(ctx)
	_ = e.Tick(ctx)
	if !slices.Equal(l.resumes, []string{"loc-1"}) || len(l.starts) != 0 || row(t, e, "loc-1").Status != "active" {
		t.Fatalf("after 61 s: resumes %v starts %d row %+v", l.resumes, len(l.starts), row(t, e, "loc-1"))
	}
}

// A live reading (no watcher) has Since = now on every read: the lane's own
// first-seen-open time debounces it.
func TestLocalDebounceLiveGate(t *testing.T) {
	e, clk, _, l, _, _ := healEngine(t)
	ctx := context.Background()
	gate := func(open bool) { // Since is always now, as gpugate.Current makes it
		e.Gate = func(context.Context) (s gpugate.State) {
			s.Open, s.Since, s.Source = open, clk.t, "live"
			if !open {
				s.Reason = "dnd"
			}
			return s
		}
	}
	gate(false)
	_ = e.LocalSync(ctx)
	gate(true)
	_ = e.Tick(ctx)
	clk.add(30 * time.Second)
	_ = e.Tick(ctx)
	if len(l.resumes) != 0 {
		t.Fatalf("live gate resumed at once: %v", l.resumes)
	}
	clk.add(31 * time.Second)
	_ = e.Tick(ctx)
	if !slices.Equal(l.resumes, []string{"loc-1"}) {
		t.Fatalf("live gate never resumed: %v", l.resumes)
	}
}

// The incident: `wrapi agent stop` by hand while active, then the gate closes.
// The lane must not book it as its own pause nor resume it: once the gate
// opens it fails and the next attempt starts fresh.
func TestLocalExternalStopNeverResumed(t *testing.T) {
	e, clk, rt, l, g, _ := healEngine(t)
	ctx := context.Background()
	l.set("loc-1", "stopped") // outside the lane
	g.open, g.since = false, clk.t
	_ = e.LocalSync(ctx)
	if len(l.stops) != 0 || row(t, e, "loc-1").Status != "active" {
		t.Fatalf("closed: stops %v row %+v", l.stops, row(t, e, "loc-1"))
	}
	clk.add(time.Minute)
	g.open, g.since = true, clk.t
	_ = e.LocalSync(ctx)
	clk.add(2 * time.Minute)
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.resumes) != 0 || row(t, e, "loc-1").Status != "failed" || len(l.starts) != 1 {
		t.Fatalf("open: resumes %v row %+v starts %d", l.resumes, row(t, e, "loc-1"), len(l.starts))
	}
	if !slices.ContainsFunc(rt.sets, func(x string) bool { return strings.Contains(x, "attempt 2") }) {
		t.Fatalf("no attempt 2: %q", rt.sets)
	}
}

// A run that ends while the gate is closed is left for reconcile (done → review).
func TestLocalDoneWhileClosed(t *testing.T) {
	e, clk, rt, l, g, _ := healEngine(t)
	ctx := context.Background()
	l.set("loc-1", "done")
	l.runs[0].Text = "DONE: a.md"
	g.open, g.since = false, clk.t
	_ = e.LocalSync(ctx)
	if len(l.stops) != 0 || row(t, e, "loc-1").Status != "active" {
		t.Fatalf("closed: stops %v row %+v", l.stops, row(t, e, "loc-1"))
	}
	g.open, g.since = true, clk.t.Add(-time.Hour)
	_ = e.Tick(ctx)
	if row(t, e, "loc-1").Status != "done" || !slices.ContainsFunc(rt.sets, func(x string) bool { return strings.Contains(x, "verify") }) {
		t.Fatalf("done: row %+v sets %q", row(t, e, "loc-1"), rt.sets)
	}
}

// Resumes that never get it running: resume_tries (3) tries, then failed (a
// fresh attempt), never an endless loop.
func TestLocalResumeCap(t *testing.T) {
	for _, mode := range []string{"error", "noop"} {
		t.Run(mode, func(t *testing.T) {
			e, clk, _, l, g, _ := healEngine(t)
			ctx := context.Background()
			if mode == "error" {
				l.resumeErr = errors.New("wrapi: exit 3")
			} else {
				l.resumeNoop = true
			}
			g.open, g.since = false, clk.t
			_ = e.LocalSync(ctx)
			g.open, g.since = true, clk.t
			for range 12 {
				clk.add(2 * time.Minute) // past the resume grace each time
				if err := e.Tick(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if len(l.resumes) != 3 || row(t, e, "loc-1").Status != "failed" || len(l.starts) != 1 {
				t.Fatalf("resumes %v row %+v starts %d", l.resumes, row(t, e, "loc-1"), len(l.starts))
			}
		})
	}
}

// Stall watchdog: 30 min of open-gate time without new agent lines → stop,
// failed, notify, retry. The lane's own lines and closed-gate time do not
// count; a new agent line resets the clock.
func TestLocalStallWatchdog(t *testing.T) {
	e, clk, rt, l, g, dir := healEngine(t)
	e.Cfg.Local.Stall = "30m"
	n := &recNotify{}
	e.Notify = n
	ctx := context.Background()
	tick := func(k int) {
		for range k {
			clk.add(time.Minute)
			if err := e.Tick(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	tick(20)
	appendFile(t, dir, "\n06:20:00 step 2: wrote PLAN.md → next: code\n") // progress: the clock restarts
	tick(20)
	// A 2 h game: paused, then resumed (the lane writes its own lines).
	g.open, g.since = false, clk.t
	_ = e.LocalSync(ctx)
	clk.add(2 * time.Hour)
	g.open, g.since = true, clk.t
	tick(2)
	if len(l.stops) != 1 || len(l.resumes) != 1 || row(t, e, "loc-1").Status != "active" {
		t.Fatalf("not stalled yet: stops %v resumes %v row %+v", l.stops, l.resumes, row(t, e, "loc-1"))
	}
	tick(10) // 20 + ~10 open minutes since the agent's last line
	if len(l.stops) != 2 || row(t, e, "loc-1").Status != "failed" || len(l.starts) != 1 {
		t.Fatalf("stall: stops %v row %+v starts %d", l.stops, row(t, e, "loc-1"), len(l.starts))
	}
	if !slices.ContainsFunc(n.titles, func(x string) bool { return strings.Contains(x, "stalled") }) {
		t.Fatalf("no notify: %q", n.titles)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "progress.md"))
	if !strings.Contains(string(b), "stalled: no new agent lines") {
		t.Fatalf("progress.md: %s", b)
	}
	if !slices.ContainsFunc(rt.sets, func(x string) bool { return strings.Contains(x, "attempt 2") }) {
		t.Fatalf("no retry: %q", rt.sets)
	}
	if e.St.Has("local/idle.loc-1") || e.St.Has("local/resumes.loc-1") {
		t.Fatal("per-run state left behind")
	}
}

// `local stop` + `local start`: start clears the fast-failure stop and the
// resume counter, re-syncs with the gate (the paused run resumes) and kicks a tick.
func TestLocalToggleRecovers(t *testing.T) {
	e, clk, _, l, g, _ := healEngine(t)
	ctx := context.Background()
	u := e.Units.(*fakeUnits)
	g.open, g.since = false, clk.t
	_ = e.LocalSync(ctx)
	if err := e.LocalToggle(ctx, false); err != nil {
		t.Fatal(err)
	}
	_ = e.St.Put("local/fastfail", 3)
	_ = e.St.Put("local/resumes.loc-1", 3) // a resume loop gave up meanwhile
	g.open, g.since = true, clk.t.Add(-time.Hour)
	if err := e.LocalToggle(ctx, true); err != nil {
		t.Fatal(err)
	}
	if e.St.Has("local/stopped") || e.St.Has("local/fastfail") || u.kicked == 0 {
		t.Fatalf("start: stopped %v fastfail %v kicked %d", e.St.Has("local/stopped"), e.St.Has("local/fastfail"), u.kicked)
	}
	if !slices.Equal(l.resumes, []string{"loc-1"}) || row(t, e, "loc-1").Status != "active" {
		t.Fatalf("start did not re-sync: resumes %v row %+v", l.resumes, row(t, e, "loc-1"))
	}
}

func appendFile(t *testing.T, dir, s string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "progress.md"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func TestAgentProgressIgnoresLaneLines(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "progress.md"), []byte("# x\nstep 1\n"), 0o644)
	a := agentProgress(dir)
	progress(dir, "paused, GPU gate closed (dnd)")
	progress(dir, "resumed, GPU gate open")
	if b := agentProgress(dir); b != a {
		t.Fatalf("lane lines counted: %d → %d", a, b)
	}
	appendFile(t, dir, "step 2\n")
	if agentProgress(dir) == a || agentProgress(t.TempDir()) != -1 {
		t.Fatal("agent line not counted / missing file not -1")
	}
}

// `wrapi agent stop` only asks: the lane's own just-paused run still lists as
// running through a flap. It is neither adopted nor booked as stopped outside;
// once the stop lands it resumes normally, on the same attempt.
func TestLocalStopLagThroughFlap(t *testing.T) {
	e, clk, _, l, g, _ := healEngine(t)
	ctx := context.Background()
	l.stopLag = true
	g.open, g.since = false, clk.t
	_ = e.LocalSync(ctx)
	clk.add(30 * time.Second)
	g.open, g.since = true, clk.t
	_ = e.LocalSync(ctx)
	for range 3 {
		clk.add(time.Minute)
		_ = e.Tick(ctx)
	}
	if r := row(t, e, "loc-1"); r.Status != "paused" || len(l.resumes) != 0 || len(l.starts) != 0 {
		t.Fatalf("stop landing: row %+v resumes %v starts %d", r, l.resumes, len(l.starts))
	}
	l.set("loc-1", "stopped") // the stop landed
	clk.add(time.Minute)
	_ = e.Tick(ctx)
	if r := row(t, e, "loc-1"); r.Status != "active" || !slices.Equal(l.resumes, []string{"loc-1"}) || len(l.starts) != 0 {
		t.Fatalf("after the stop: row %+v resumes %v starts %d", r, l.resumes, len(l.starts))
	}
}
