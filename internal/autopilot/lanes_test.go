package autopilot

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
)

func laneOf(t *testing.T, ls []Lane, key string) Lane {
	t.Helper()
	i := slices.IndexFunc(ls, func(l Lane) bool { return l.Key == key })
	if i < 0 {
		t.Fatalf("no lane %s", key)
	}
	return ls[i]
}

func TestLookLanesClaude(t *testing.T) {
	root, wt := t.TempDir(), t.TempDir()
	t.Setenv("CENTRALA_ROOT", root)
	e, u := engine(t, plan.Result{Tier: "HIGH", Agents: 2, U5: 0.2})
	e.Cfg.Worktrees = filepath.Join(wt, "{ID}-*")
	e.Tasks = &recTasks{tasks: []Task{{ID: "T-0001", Kind: "task", Title: "one", Status: "doing", Assignee: "autopilot"}}}
	u.running = []string{"ap-t-0001.service"}
	repo, ws := filepath.Join(wt, "T-0001-repo"), filepath.Join(root, "ws", "20261227-1344-ap-t-0001")
	for _, d := range []string{repo, ws, filepath.Join(wt, "T-0001-out"), filepath.Join(root, "ws", "20261226-0100-ap-t-0001")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: x"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.St.Log("spawn T-0001 model=sonnet effort=low")
	e.St.Log("spawn T-0001 model=opus effort=high")
	_, ls := e.LookLanes(context.Background(), 5)
	c := laneOf(t, ls, LaneKeyClaude)
	if len(c.Runs) != 1 || c.Runs[0].Model != "opus" { // from the log: started before runs/ID.model
		t.Fatalf("runs %+v", c.Runs)
	}
	if want := []string{repo, ws}; !slices.Equal(c.Runs[0].Dirs, want) {
		t.Fatalf("dirs %v, want %v", c.Runs[0].Dirs, want)
	}
	_ = e.St.Put("runs/T-0001.model", "haiku")
	if _, ls = e.LookLanes(context.Background(), 5); laneOf(t, ls, LaneKeyClaude).Runs[0].Model != "haiku" {
		t.Fatal("runs/ID.model must win over the log")
	}
	for _, k := range []string{LaneKeyWrapi, LaneKeyLocal, "router"} {
		if !laneOf(t, ls, k).Off() {
			t.Errorf("%s must be off by default", k)
		}
	}
}

func TestLookLanesWrapiDriver(t *testing.T) {
	e, _, _, w := laneEngine(t, plan.Result{}, Task{ID: "T-0002", Kind: "task", Title: "two", Status: "doing", Assignee: "wrapi"})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SOUL.md"), []byte("I am Skajnet."), 0o644); err != nil {
		t.Fatal(err)
	}
	now := e.St.Now().Unix()
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r0", Driver: "pool", Attempt: 1, Started: now - 900, Status: "done", Dir: "/x"},
		laneRun{Task: "T-0002", Run: "r1", Driver: "pool", Attempt: 2, Started: now - 600, Status: "active", Dir: dir})
	w.runs = []WrapiRun{{ID: "r1", Driver: "chatgpt", Status: "running", Step: 7}}
	_, ls := e.LookLanes(context.Background(), 5)
	l := laneOf(t, ls, LaneKeyWrapi)
	if len(l.Runs) != 1 || l.State != "on" {
		t.Fatalf("lane %+v", l)
	}
	j := l.Runs[0]
	if j.Model != "chatgpt" || j.Identity != "Skajnet" || j.Status != "running" || j.Minutes != 10 || j.Dirs[0] != dir || j.LastLog != "step 7" {
		t.Fatalf("job %+v", j)
	}
	if len(l.Last) != 1 || l.Last[0].Status != "done" {
		t.Fatalf("last %+v", l.Last)
	}
}

func TestLookLanesRouter(t *testing.T) {
	e, _, f := routerEngine(t, Task{ID: "T-0003", Kind: "task", Title: "three", Status: "doing", Assignee: "router"})
	e.St.Log("router done T-0001 via google/gemini → /out/1.md")
	e.St.Log("router failed T-0004: HTTP 500")
	_, ls := e.LookLanes(context.Background(), 5)
	l := laneOf(t, ls, "router")
	if l.State != "on" || len(l.Runs) != 1 || l.Runs[0].Task != "T-0003" || !strings.Contains(strings.Join(l.Guards, " "), "today 3") {
		t.Fatalf("lane %+v", l)
	}
	if len(l.Last) != 2 || l.Last[0].Task != "T-0004" || l.Last[0].Status != "failed" || l.Last[1].Info != "via google/gemini → /out/1.md" {
		t.Fatalf("last %+v", l.Last)
	}
	f.used = 0.95
	if _, ls = e.LookLanes(context.Background(), 5); laneOf(t, ls, "router").State != "hold" {
		t.Fatal("a full meter must show as hold")
	}
	if err := e.SwitchLane(context.Background(), "router", false); err != nil {
		t.Fatal(err)
	}
	if _, ls = e.LookLanes(context.Background(), 5); laneOf(t, ls, "router").State != "stopped" {
		t.Fatal("stopped")
	}
	if e.KillRun(context.Background(), "router", "T-0003", "router") == nil {
		t.Fatal("a router run can't be killed")
	}
}

// A killed WrAPI run is nobody's failure: no rating, no count, and the requeued task keeps its attempt.
func TestKillWrapiRun(t *testing.T) {
	ctx := context.Background()
	e, _, rt, w := laneEngine(t, plan.Result{}, Task{ID: "T-0002", Kind: "task", Status: "doing", Assignee: "wrapi", Tags: []string{"autopilot", "research"}})
	now := e.St.Now().Unix()
	seedRun(t, e, laneRun{Task: "T-0002", Run: "r0", Driver: "ecosia", Attempt: 1, Started: now - 900, Status: "failed"},
		laneRun{Task: "T-0002", Run: "r1", Driver: "chatgpt", Attempt: 2, Started: now - 30, Status: "active", Dir: "/x"})
	w.runs = []WrapiRun{{ID: "r1", Driver: "chatgpt", Status: "running"}}
	if err := e.KillRun(ctx, LaneKeyWrapi, "T-0002", "r1"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.stopped, []string{"r1"}) || e.laneRuns()[1].Status != "killed" {
		t.Fatalf("stopped %v rows %+v", w.stopped, e.laneRuns())
	}
	if len(rt.sets) != 1 || !strings.HasPrefix(rt.sets[0], "T-0002 status=todo assignee= | wrapi r1 killed by") {
		t.Fatalf("sets %v", rt.sets)
	}
	if e.KillRun(ctx, LaneKeyWrapi, "T-0002", "r1") == nil {
		t.Fatal("a second kill must say the run is gone")
	}
	w.runs[0].Status = "stopped"
	rt.tasks[0].Status, rt.tasks[0].Assignee = "todo", ""
	e.laneTick(ctx, rt.tasks)
	rows := e.laneRuns()
	if len(w.starts) != 1 || len(rows) != 3 || rows[2].Attempt != 2 {
		t.Fatalf("want one new start as attempt 2: starts %v rows %+v", w.starts, rows)
	}
	if len(e.ratings()) != 0 || e.St.Int("wrapi/fastfail", 0) != 0 {
		t.Fatalf("the kill was booked as a failure: %v", e.ratings())
	}
}

// A run that finished but is not booked yet (stopped lane) keeps its result.
func TestKillFinishedRun(t *testing.T) {
	ctx := context.Background()
	e, _, rt, w := laneEngine(t, plan.Result{}, Task{ID: "T-0002", Kind: "task", Status: "doing", Assignee: "wrapi"})
	seedRun(t, e, laneRun{Task: "T-0002", Run: "r1", Driver: "chatgpt", Attempt: 1, Started: 1, Status: "active", Dir: "/x"})
	w.runs = []WrapiRun{{ID: "r1", Status: "done"}}
	err := e.KillRun(ctx, LaneKeyWrapi, "T-0002", "r1")
	if err == nil || !strings.Contains(err.Error(), "finished already") {
		t.Fatalf("err %v", err)
	}
	if len(w.stopped) != 0 || len(rt.sets) != 0 || e.laneRuns()[0].Status != "active" {
		t.Fatalf("finished work was dropped: %v %v %+v", w.stopped, rt.sets, e.laneRuns())
	}
}

// A killed local run stays dead when the gate opens; a paused row whose run was resumed outside the lane is stopped too.
func TestKillLocalRun(t *testing.T) {
	for _, tc := range []struct {
		row, harness string
		stops        int
	}{{"active", "running", 1}, {"paused", "stopped", 0}, {"paused", "running", 1}} {
		ctx, name := context.Background(), tc.row+"/"+tc.harness
		e, _, rt, l, g := localEngine(t, plan.Result{}, Task{ID: "T-0005", Kind: "task", Status: "doing", Assignee: "local", Tags: []string{"autopilot", "via-local"}})
		l.live, l.runs = true, []WrapiRun{{ID: "r1", Status: tc.harness}}
		if err := e.saveRunsAt("local", []laneRun{{Task: "T-0005", Run: "r1", Attempt: 1, Started: e.St.Now().Unix() - 600, Status: tc.row, Dir: t.TempDir()}}); err != nil {
			t.Fatal(err)
		}
		if err := e.KillRun(ctx, LaneKeyLocal, "T-0005", "r1"); err != nil {
			t.Fatal(name, err)
		}
		if len(l.stops) != tc.stops || len(rt.sets) != 1 || !strings.Contains(rt.sets[0], "status=todo assignee=") {
			t.Fatalf("%s: stops %v sets %v", name, l.stops, rt.sets)
		}
		g.open = true
		rt.tasks[0].Status, rt.tasks[0].Assignee = "todo", ""
		e.localTick(ctx, rt.tasks)
		rows := e.runsAt("local")
		if len(l.resumes) != 0 || rows[0].Status != "killed" {
			t.Fatalf("%s: came back: resumes %v rows %+v", name, l.resumes, rows)
		}
		if len(l.starts) != 1 || len(rows) != 2 || rows[1].Attempt != 1 || e.St.Int("local/fastfail", 0) != 0 {
			t.Fatalf("%s: want one new start as attempt 1: %+v", name, rows)
		}
	}
}

func TestRouterMeterReadOnce(t *testing.T) {
	e, _, _ := routerEngine(t)
	e.Cfg.Providers = []Router{Router{Name: "gemini", Provider: "google", Enabled: true}.inherit(e.Cfg.Router)}
	n := 0
	e.Router = countRouter{e.Router, &n}
	start := time.Now()
	_, ls := e.LookLanes(context.Background(), 5)
	if n != 1 {
		t.Fatalf("%d meter readings, want 1", n)
	}
	if l := laneOf(t, ls, "router-gemini"); l.Title != "Gemini" || l.Provider != "google" || l.State != "on" {
		t.Fatalf("lane %+v", l)
	}
	if time.Since(start) > meterTimeout {
		t.Fatal("slow")
	}
}

type countRouter struct {
	RouterAPI
	n *int
}

func (c countRouter) Usage(ctx context.Context) (RouterUsage, error) {
	*c.n++
	return c.RouterAPI.Usage(ctx)
}
