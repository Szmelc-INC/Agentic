package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
)

// recTasks records every change.
type recTasks struct {
	tasks []Task
	shows map[string]string
	sets  []string // "ID field field… | msg"
	logs  []string
	adds  []string
}

func (r *recTasks) List(context.Context) ([]Task, error) { return r.tasks, nil }
func (r *recTasks) Set(_ context.Context, id string, f []string, msg string) error {
	r.sets = append(r.sets, id+" "+strings.Join(f, " ")+" | "+msg)
	return nil
}
func (r *recTasks) LastLog(context.Context, string) string { return "" }
func (r *recTasks) Show(_ context.Context, id string) (string, error) {
	return r.shows[id], nil
}
func (r *recTasks) Log(_ context.Context, id, msg string) error {
	r.logs = append(r.logs, id+" "+msg)
	return nil
}
func (r *recTasks) Add(_ context.Context, kind, title, prio string, tags []string, body string) (string, error) {
	r.adds = append(r.adds, fmt.Sprintf("%s|%s|%s|%s|%s", kind, title, prio, strings.Join(tags, ","), body))
	return "T-0900", nil
}

type fakeWrapi struct {
	prepared []Workspace
	starts   []WrapiStart
	runs     []WrapiRun
	logs     map[string][]string
	events   map[string][]WrapiEvent
	drivers  []WrapiDriver
	startErr error
	removed  []string
	stopped  []string
	resumed  []string // runs moved to another driver; starts has them too
	moveErr  error
}

func (f *fakeWrapi) Prepare(_ context.Context, w Workspace) error {
	f.prepared = append(f.prepared, w)
	return nil
}
func (f *fakeWrapi) Start(_ context.Context, s WrapiStart) (string, error) {
	if f.startErr != nil {
		return "", f.startErr
	}
	f.starts = append(f.starts, s)
	return fmt.Sprintf("run-%d", len(f.starts)), nil
}
func (f *fakeWrapi) Runs(context.Context) ([]WrapiRun, error) { return f.runs, nil }
func (f *fakeWrapi) Log(_ context.Context, id string, _ int) ([]string, error) {
	return f.logs[id], nil
}
func (f *fakeWrapi) Events(_ context.Context, id string, _ int) ([]WrapiEvent, error) {
	return f.events[id], nil
}
func (f *fakeWrapi) Drivers(context.Context) ([]WrapiDriver, error) { return f.drivers, nil }
func (f *fakeWrapi) Stop(_ context.Context, id string) error {
	f.stopped = append(f.stopped, id)
	return nil
}
func (f *fakeWrapi) Resume(_ context.Context, id string, s WrapiStart) error {
	if f.moveErr != nil {
		return f.moveErr
	}
	f.resumed, f.starts = append(f.resumed, id), append(f.starts, s)
	return nil
}
func (f *fakeWrapi) Remove(_ context.Context, w Workspace) error {
	f.removed = append(f.removed, w.Dir)
	return os.RemoveAll(w.Dir)
}

// healthy is a ranking of free drivers, best first.
func healthy(sites ...string) []WrapiDriver {
	var out []WrapiDriver
	for i, s := range sites {
		out = append(out, WrapiDriver{Site: s, Score: float64(95 - i)})
	}
	return out
}

type recNotify struct{ titles []string }

func (n *recNotify) Notify(_ context.Context, _, title string, _ ...string) error {
	n.titles = append(n.titles, title)
	return nil
}

func laneEngine(t *testing.T, p plan.Result, tasks ...Task) (*Engine, *fakeUnits, *recTasks, *fakeWrapi) {
	t.Helper()
	e, u := engine(t, p)
	e.Cfg.Wrapi.Enabled = true
	e.Cfg.Wrapi.OutDir, e.Cfg.Wrapi.Worktree = t.TempDir(), t.TempDir()
	rt := &recTasks{tasks: tasks, shows: map[string]string{}}
	w := &fakeWrapi{logs: map[string][]string{}, events: map[string][]WrapiEvent{}, drivers: healthy("mercury", "ecosia", "google-ai", "chatgpt", "deepai")}
	e.Tasks, e.Wrapi = rt, w
	return e, u, rt, w
}

func TestLaneConfigDefaults(t *testing.T) {
	w := DefaultConfig().Wrapi
	if w.Enabled || w.Max != 4 || w.Attempts != 3 || w.Driver != "pool" || w.Timeout != "1h" || w.Patience != "10m" ||
		w.Steps != 0 || !slices.Equal(w.Tags, []string{"research", "chore", "chores", "via-wrapi"}) ||
		!slices.Equal(w.Roles, []string{RoleReview}) || w.Assignee != "wrapi" {
		t.Fatalf("defaults: %+v", w)
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "autopilot.json")
	_ = os.WriteFile(f, []byte(`{"wrapi_lane": {"enabled": true, "max": 2, "driver": "mercury"}}`), 0o644)
	c, err := LoadConfig(f)
	if err != nil || c.Wrapi.Max != 2 || c.Wrapi.Driver != "mercury" || c.Wrapi.Attempts != 3 || len(c.Wrapi.Tags) != 4 {
		t.Fatalf("partial file: %+v %v", c.Wrapi, err)
	}
	for bad, want := range map[string]string{
		`{"wrapi_lane": {"enabled": true, "tags": ["research", "wrapi"]}}`: "WrAPI development",
		`{"wrapi_lane": {"enabled": true, "roles": ["curator"]}}`:          "can't run on the lane",
		`{"wrapi_lane": {"enabled": true, "timeout": "soon"}}`:             "timeout",
		`{"wrapi_lane": {"enabled": true, "out_dir": "rel/dir"}}`:          "absolute",
	} {
		_ = os.WriteFile(f, []byte(bad), 0o644)
		if _, err := LoadConfig(f); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	_ = os.WriteFile(f, []byte(`{"wrapi_lane": {"enabled": false, "tags": ["wrapi"]}}`), 0o644)
	if _, err := LoadConfig(f); err != nil {
		t.Errorf("disabled lane is not checked: %v", err)
	}
}

func TestLaneQueueSplit(t *testing.T) {
	c := DefaultConfig()
	c.Wrapi.Enabled = true
	priv := task("T-0004", "todo", "P1", "autopilot research")
	priv.Vis = "private"
	person := task("T-0005", "todo", "P1", "autopilot chore")
	person.Assignee = "sernik"
	lock := task("T-0007", "todo", "P1", "autopilot chores")
	lock.Title = "🔒 keys"
	tasks := []Task{
		task("T-0001", "todo", "P1", "autopilot research"),
		task("T-0002", "todo", "P1", "autopilot"),
		task("T-0003", "todo", "P1", "autopilot wrapi"), // WrAPI dev work stays with Claude
		priv, person,
		task("T-0006", "todo", "P1", "research"), // not in the queue at all
		lock,                                     // private by title
		task("T-0008", "doing", "P1", "autopilot via-wrapi"),     // mid-run on Claude: stays there
		task("T-0009", "inbox", "P2", "autopilot via-wrapi top"), // lane
	}
	ids := func(items []Item) (out []string) {
		for _, i := range items {
			out = append(out, i.ID)
		}
		return
	}
	if got := ids(c.LaneQueue(tasks, nil)); !slices.Equal(got, []string{"T-0009", "T-0001"}) {
		t.Errorf("lane queue %v", got)
	}
	if got := ids(c.Rank(tasks, nil, false)); !slices.Equal(got, []string{"T-0008", "T-0002", "T-0003", "T-0004", "T-0005", "T-0007"}) {
		t.Errorf("claude queue %v", got)
	}
	c.Wrapi.Enabled = false
	if got := ids(c.Rank(tasks, nil, false)); len(got) != 8 || len(c.LaneQueue(tasks, nil)) != 0 {
		t.Errorf("lane off: claude %v", got)
	}
}

// The lane runs during a Claude budget hold, with its own cap, and never via Claude units.
func TestLaneSpawnDuringHold(t *testing.T) {
	var tasks []Task
	for i := 1; i <= 6; i++ {
		tasks = append(tasks, task(fmt.Sprintf("T-%04d", i), "todo", "P1", "autopilot research"))
	}
	e, u, rt, w := laneEngine(t, at("HIGH", 4, 0.98, 0.5), tasks...)
	rt.shows["T-0001"] = "---\nid: T-0001\n---\nFind the five best papers on X.\nrepo: ~/code/secret-place\nverify: list has 5 items\nnotes in " +
		home() + "/notes\n\n## Log\n- 2026-12-26 13:37 sernik: private note"
	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.starts) != 4 || len(u.jobs) != 0 {
		t.Fatalf("starts %d (want the lane cap 4), claude jobs %v", len(w.starts), u.jobs)
	}
	s := w.starts[0]
	if s.Driver != "mercury" || s.Steps != 0 || s.Timeout != "1h" || s.Patience != "10m" {
		t.Errorf("start %+v", s)
	}
	if !strings.Contains(s.Brief, "Find the five best papers") || !strings.Contains(s.Brief, "verify: list has 5 items") ||
		strings.Contains(s.Brief, "secret-place") || strings.Contains(s.Brief, "private note") || !strings.Contains(s.Brief, "DONE:") ||
		strings.Contains(s.Brief, home()) || !strings.Contains(s.Brief, "notes in ~/notes") {
		t.Errorf("brief:\n%s", s.Brief)
	}
	ws := w.prepared[0]
	if ws.Repo == "" || !strings.HasPrefix(ws.Branch, "wrapi/T-0001-1") || !under(ws.Dir, e.Cfg.Wrapi.Worktree) {
		t.Errorf("repo workspace %+v", ws)
	}
	if p := w.prepared[1]; p.Repo != "" || !under(p.Dir, e.Cfg.Wrapi.OutDir) || !strings.Contains(p.Dir, "T-0002/1-") {
		t.Errorf("plain workspace %+v", p)
	}
	if !slices.ContainsFunc(rt.sets, func(l string) bool {
		return strings.HasPrefix(l, "T-0001 status=doing assignee=wrapi | wrapi run-1 on mercury (attempt 1)")
	}) {
		t.Errorf("sets %v", rt.sets)
	}
	if rows := e.laneRuns(); len(rows) != 4 || rows[0].Status != "active" {
		t.Errorf("runs.tsv %+v", rows)
	}
	for _, d := range []string{"mercury", "ecosia", "google-ai", "chatgpt"} {
		if c := e.counts()[d]; c.req != 1 {
			t.Errorf("counts %s %+v", d, c)
		}
	}
	// stopped stops both lanes
	_ = e.St.Touch("stopped")
	w.starts = nil
	_ = e.Tick(context.Background())
	if len(w.starts) != 0 {
		t.Error("lane ran while the autopilot is stopped")
	}
}

func seedRun(t *testing.T, e *Engine, rows ...laneRun) {
	t.Helper()
	if err := e.saveRuns(rows); err != nil {
		t.Fatal(err)
	}
}

func TestLaneDone(t *testing.T) {
	e, _, rt, w := laneEngine(t, at("HIGH", 0, 0.1, 0.5),
		task("T-0001", "doing", "P1", "autopilot research top"), task("T-0002", "doing", "P1", "autopilot chore"))
	rt.tasks[0].Assignee, rt.tasks[1].Assignee = "wrapi", "wrapi"
	start := time.Now().Add(-30 * time.Minute).Unix()
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "pool", Attempt: 1, Started: start, Status: "active", Dir: "/out/T-0001/1-1"},
		laneRun{Task: "T-0002", Run: "r2", Driver: "pool", Attempt: 1, Started: start, Status: "active", Dir: "/wt/T-0002-1", Branch: "wrapi/T-0002-1", Repo: "/repo"})
	w.runs = []WrapiRun{{ID: "r1", Status: "done", Driver: "mercury", Text: "DONE: papers.md — five papers"}, {ID: "r2", Status: "done"}}
	w.logs["r1"] = []string{"12-26 14:00:01 1 read x", "12-26 14:00:02 2 reply timed out", "12-26 14:00:03 3 done"}
	e.laneTick(context.Background(), rt.tasks)
	joined := strings.Join(rt.sets, "\n")
	if !strings.Contains(joined, "T-0001 status=todo assignee= tags=autopilot,top,verify,via-wrapi-done | wrapi done → Claude verifies") ||
		!strings.Contains(joined, "T-0002 status=todo assignee= tags=autopilot,verify,via-wrapi-done,verify-diff") {
		t.Errorf("sets:\n%s", joined)
	}
	if !strings.Contains(strings.Join(rt.logs, "\n"), "T-0001 wrapi r1 done on mercury: DONE: papers.md — five papers — out: /out/T-0001/1-1") ||
		!strings.Contains(strings.Join(rt.logs, "\n"), "worktree: /wt/T-0002-1 (branch wrapi/T-0002-1") {
		t.Errorf("logs %v", rt.logs)
	}
	if rows := e.laneRuns(); rows[0].Status != "done" || rows[1].Status != "done" {
		t.Errorf("rows %+v", rows)
	}
	r := e.ratings()
	if r[[2]string{"mercury", "reliability"}].n != 1 || r[[2]string{"mercury", "speed"}].n != 1 {
		t.Errorf("ratings %v", r)
	}
	es := e.LaneErrors(10, "")
	if len(es) != 1 || es[0].Driver != "mercury" || len(es[0].Before) != 1 || len(es[0].After) != 1 || !strings.HasSuffix(es[0].TS[:19], "12-26T14:00:02") {
		t.Errorf("journal %+v", es)
	}
}

func TestJournalTimeAndCommand(t *testing.T) {
	e, _, _, w := laneEngine(t, at("HIGH", 0, 0.1, 0.5))
	w.logs["r1"] = []string{"12-26 22:51:46   7 run make", "      FAILED: exit code 2", "12-26 22:52:00   8 edit a.go", "        FAILED: no match"}
	e.journal(context.Background(), laneRun{Run: "r1"}, "mercury")
	es := e.LaneErrors(10, "")
	if len(es) != 2 || !strings.HasSuffix(es[0].TS[:19], "12-26T22:51:46") || !strings.HasSuffix(es[1].TS[:19], "12-26T22:52:00") {
		t.Fatalf("without events %+v", es)
	}
	var evs []WrapiEvent
	now := e.St.Now()
	for i, s := range []string{`{"type":"action","action":{"tool":"run","body":"cd x\nmake check"}}`, `{"type":"result"}`,
		`{"type":"action","action":{"tool":"edit","arg":"a.go","body":"old text"}}`, `{"type":"result"}`} {
		var x WrapiEvent
		if err := json.Unmarshal([]byte(s), &x); err != nil {
			t.Fatal(err)
		}
		x.Time = now.Add(time.Duration(i-10) * time.Minute)
		evs = append(evs, x)
	}
	w.events = map[string][]WrapiEvent{"r1": evs}
	e.journal(context.Background(), laneRun{Run: "r1"}, "mercury")
	es = e.LaneErrors(2, "")
	if es[0].TS != evs[1].Time.Format(time.RFC3339) || es[1].TS != evs[3].Time.Format(time.RFC3339) ||
		es[0].Command != "run cd x make check" || es[1].Command != "edit a.go" || es[0].Line() != "FAILED: exit code 2 ← run cd x make check" {
		t.Errorf("with events %+v", es)
	}
}

func TestJournalSkipsActionsByEventType(t *testing.T) {
	e, _, _, w := laneEngine(t, at("HIGH", 0, 0.1, 0.5))
	w.logs["r1"] = []string{"12-26 22:51:46   7 run timeout 100 python3 x.py", "      exit 0, no error", "12-26 22:52:00   8 note",
		"      moving to another site: timed out", "12-26 22:53:00   9 done no timeout left"}
	now := e.St.Now()
	w.events = map[string][]WrapiEvent{"r1": {{Time: now, Type: "action"}, {Time: now, Type: "result", OK: true},
		{Time: now, Type: "action"}, {Time: now, Type: "note"}, {Time: now, Type: "done", OK: true}}}
	e.journal(context.Background(), laneRun{Run: "r1"}, "mercury")
	if es := e.LaneErrors(10, ""); len(es) != 1 || !strings.Contains(es[0].Error, "timed out") {
		t.Fatalf("errors %+v", es)
	}
}

func TestLaneFailRetriesThenHandsToClaude(t *testing.T) {
	e, _, rt, w := laneEngine(t, at("HIGH", 0, 0.1, 0.5), task("T-0001", "doing", "P1", "autopilot research"))
	rt.tasks[0].Assignee = "wrapi"
	w.drivers = []WrapiDriver{{Site: "mercury", Score: 90}, {Site: "lumo", Score: 80, Cooldown: 30}, {Site: "low", Score: 40},
		{Site: "ex", Score: 85, Excluded: "broken"}, {Site: "chatgpt", Score: 70}}
	old := time.Now().Add(-20 * time.Minute).Unix()
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "ecosia", Attempt: 1, Started: old, Status: "active", Dir: "/o/1"})
	w.runs = []WrapiRun{{ID: "r1", Status: "failed", Text: "site refused"}}
	e.laneTick(context.Background(), rt.tasks)
	if len(w.starts) != 1 || w.starts[0].Driver != "mercury" {
		t.Fatalf("retry 1: %+v", w.starts)
	}
	rows := e.laneRuns()
	if rows[0].Status != "failed" || rows[1].Attempt != 2 || rows[1].Status != "active" || e.counts()["ecosia"].err != 1 {
		t.Fatalf("rows %+v counts %v", rows, e.counts())
	}
	// attempt 2 fails → the best driver not used yet
	rows[1].Started = old
	seedRun(t, e, rows...)
	w.runs = append(w.runs, WrapiRun{ID: "run-1", Status: "stopped"})
	e.laneTick(context.Background(), rt.tasks)
	if len(w.starts) != 2 || w.starts[1].Driver != "chatgpt" {
		t.Fatalf("retry 2: %+v", w.starts)
	}
	// attempt 3 fails → Claude lane
	rows = e.laneRuns()
	rows[2].Started = old
	seedRun(t, e, rows...)
	w.runs = append(w.runs, WrapiRun{ID: "run-2", Status: "interrupted"})
	rt.sets = nil
	e.laneTick(context.Background(), rt.tasks)
	if len(w.starts) != 2 || len(rt.sets) != 1 ||
		!strings.Contains(rt.sets[0], "T-0001 status=todo assignee= tags=autopilot | lane: wrapi failed 3× → claude") {
		t.Fatalf("hand-off: starts %d sets %v", len(w.starts), rt.sets)
	}
	if rows := e.laneRuns(); rows[2].Status != "handed" {
		t.Errorf("rows %+v", rows)
	}
	handed := task("T-0001", "todo", "P1", "autopilot")
	if q := e.Cfg.Rank([]Task{handed}, nil, false); len(q) != 1 {
		t.Error("handed task is not on the Claude queue")
	}
}

func TestLaneFastFailuresStopLane(t *testing.T) {
	e, u, rt, w := laneEngine(t, at("HIGH", 1, 0.1, 0.5),
		task("T-0001", "todo", "P1", "autopilot research"), task("T-0002", "todo", "P1", "autopilot chore"),
		task("T-0003", "todo", "P1", "autopilot chores"), task("T-0004", "todo", "P1", "autopilot"))
	n := &recNotify{}
	e.Notify = n
	w.startErr = errors.New("wrapi: connection refused")
	_ = e.St.Put("rank.for", time.Now().Unix()+200*60)
	for i := range 3 { // one failure per tick: one bad minute does not stop the lane
		if err := e.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := e.St.Int("wrapi/fastfail", 0); got != int64(i+1) {
			t.Fatalf("tick %d: fastfail %d", i, got)
		}
		u.running = nil
	}
	if !e.St.Has("wrapi/stopped") || len(n.titles) != 1 || e.St.Has("stopped") {
		t.Fatalf("lane stopped=%v autopilot stopped=%v notes %v", e.St.Has("wrapi/stopped"), e.St.Has("stopped"), n.titles)
	}
	if len(u.jobs) == 0 || u.jobs[0].ID != "T-0004" {
		t.Errorf("the Claude lane goes on: %+v", u.jobs)
	}
	for _, s := range rt.sets {
		if strings.Contains(s, "assignee=wrapi") {
			t.Errorf("claimed without a run: %s", s)
		}
	}
	if err := e.SetLane(true); err != nil || e.St.Has("wrapi/stopped") || e.St.Has("wrapi/fastfail") {
		t.Error("start does not clear the lane stop")
	}
}

func TestRateStep(t *testing.T) {
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	if v, n := RateStep(0, 0, 6, 1); n != 1 || !near(v, 1.2) { // α = clamp(1/2) = 0.2
		t.Errorf("first: %v %d", v, n)
	}
	if v, _ := RateStep(0, 0, 6, 3); !near(v, 0.4) { // w = 1/(1+2)
		t.Errorf("rho 3 up: %v", v)
	}
	if v, _ := RateStep(5, 0, -5, 3); !near(v, 3) { // w only when the score is above the value
		t.Errorf("rho 3 down: %v", v)
	}
	if v, _ := RateStep(0, 9, 10, 1); !near(v, 1/11.0*10) { // α = 1/11
		t.Errorf("n=10: %v", v)
	}
	if v, _ := RateStep(0, 999, 10, 1); !near(v, 0.2) { // floor 0.02
		t.Errorf("floor: %v", v)
	}
	c := map[string]driverCount{"a": {10, 5}, "b": {10, 0}}
	if r := rho(c, "a"); !near(r, 2) || rho(c, "b") != 0 || rho(map[string]driverCount{}, "x") != 1 {
		t.Errorf("rho a=%v", r)
	}
	e, _, _, _ := laneEngine(t, plan.Result{})
	if _, err := e.Rate("mercury", "vibes", 5, ""); err == nil {
		t.Error("bad metric accepted")
	}
	if _, err := e.Rate("mercury", "quality", 11, ""); err == nil {
		t.Error("score 11 accepted")
	}
	if v, err := e.Rate("mercury", "quality", 5, "ok"); err != nil || !near(v, 1) {
		t.Errorf("rate: %v %v", v, err)
	}
	if rs := e.Ratings(); len(rs) != 1 || rs[0].Overall != 1 || rs[0].N["quality"] != 1 {
		t.Errorf("ratings %+v", rs)
	}
}

func TestReviewOnLane(t *testing.T) {
	priv := task("T-0002", "todo", "P1", "autopilot")
	priv.Vis = "private"
	priv.Title = "secret plan"
	e, u, rt, w := laneEngine(t, at("HIGH", 2, 0.1, 0.5), task("T-0001", "todo", "P1", "autopilot"), priv)
	e.Cfg.Limits.ReviewEveryS = 3600
	_ = e.St.Put("rank.for", time.Now().Unix()+200*60)
	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.starts) != 1 || slices.ContainsFunc(u.jobs, func(j Job) bool { return j.ID == RoleReview }) {
		t.Fatalf("review: lane %d, claude %+v", len(w.starts), u.jobs)
	}
	files := w.prepared[0].Files
	if !strings.Contains(files["tasks.json"], "T-0001") || strings.Contains(files["tasks.json"], "secret plan") ||
		!strings.Contains(w.starts[0].Brief, "tasks.sz") {
		t.Errorf("review inputs: %v", files["tasks.json"])
	}
	// a failed start does not eat the day's review
	w2 := *w
	w2.startErr = errors.New("down")
	e.Wrapi = &w2
	_ = e.St.Remove("review.last")
	_ = e.saveRuns(nil)
	e.laneTick(context.Background(), rt.tasks)
	if e.St.Has("review.last") {
		t.Error("review.last kept after a failed start")
	}
	e.Wrapi = w
	_ = e.St.Remove("wrapi/fastfail")
	_ = e.saveRuns(rows0(t, e, w))
	// done → a verify task for Claude, nothing applied
	rows := e.laneRuns()
	w.runs = []WrapiRun{{ID: rows[0].Run, Status: "done", Driver: "mercury"}}
	e.laneTick(context.Background(), rt.tasks)
	if len(rt.adds) != 1 || !strings.Contains(rt.adds[0], "|P1|autopilot,verify,via-wrapi-done|") {
		t.Errorf("adds %v", rt.adds)
	}
	// handed to Claude after failures → the Claude review runs on the next tick
	_ = e.St.Touch("wrapi/review.claude")
	_ = e.St.Remove("review.last")
	u.jobs = nil
	_ = e.Tick(context.Background())
	if !slices.ContainsFunc(u.jobs, func(j Job) bool { return j.ID == RoleReview }) || e.St.Has("wrapi/review.claude") {
		t.Errorf("claude review: %+v", u.jobs)
	}
}

func TestVerifyRunsEco(t *testing.T) {
	e, u := engine(t, at("MAX", 2, 0.1, 0.5), task("T-0001", "todo", "P1", "autopilot verify"),
		task("T-0002", "todo", "P1", "autopilot verify verify-diff"))
	_ = e.St.Put("rank.for", time.Now().Unix()+200*60)
	_ = e.Tick(context.Background())
	if len(u.jobs) != 2 {
		t.Fatalf("jobs %+v", u.jobs)
	}
	for _, j := range u.jobs {
		eco := j.Model == e.Cfg.Models.Eco && j.Effort == "low"
		if eco != (j.ID == "T-0001") {
			t.Errorf("%s: model %s effort %s", j.ID, j.Model, j.Effort)
		}
	}
}

func TestLaneClean(t *testing.T) {
	e, _, _, w := laneEngine(t, plan.Result{})
	in := filepath.Join(e.Cfg.Wrapi.OutDir, "T-0001", "1-1")
	_ = os.MkdirAll(in, 0o755)
	outside := t.TempDir()
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Status: "done", Dir: in},
		laneRun{Task: "T-0001", Run: "r2", Status: "failed", Dir: outside},
		laneRun{Task: "T-0001", Run: "r3", Status: "active", Dir: filepath.Join(e.Cfg.Wrapi.OutDir, "T-0001", "3-1")})
	gone, err := e.Clean(context.Background(), "T-0001")
	if len(gone) != 1 || gone[0] != in || err == nil || !strings.Contains(err.Error(), "left alone") {
		t.Fatalf("gone %v err %v", gone, err)
	}
	if _, err := os.Stat(outside); err != nil || len(w.removed) != 1 {
		t.Error("touched a dir outside the lane roots or an active run")
	}
}

func TestTaskBody(t *testing.T) {
	body, repo := taskBody("---\nid: T-1\ntags: [a]\n---\nDo X.\n  repo: ~/code/Y\nThen Z.\n## Log\n- x")
	if body != "Do X.\nThen Z." || repo != "~/code/Y" {
		t.Errorf("%q %q", body, repo)
	}
}

// The real backend never asks WrAPI for network access or extra mounts.
func TestCLIWrapiStartArgs(t *testing.T) {
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	bin := filepath.Join(dir, "wrapi")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+argv+"\ncat > "+argv+".in\necho '{\"id\":\"agent-1\",\"unit\":\"wrapi-agent-1\"}'\n"), 0o755)
	id, err := CLIWrapi{Cmd: bin}.Start(context.Background(), WrapiStart{Dir: "/x", Driver: "pool", Brief: "$HOME do it", Timeout: "1h", Patience: "10m"})
	if err != nil || id != "agent-1" {
		t.Fatalf("%q %v", id, err)
	}
	b, _ := os.ReadFile(argv)
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{"agent", "start", "--json", "--no-color", "--steps", "0", "--timeout", "1h", "--patience", "10m",
		"--driver", "pool", "-C", "/x", "-"}
	if !slices.Equal(got, want) || slices.Contains(got, "--") || slices.Contains(got, "--net") {
		t.Errorf("argv %q", got)
	}
	if in, _ := os.ReadFile(argv + ".in"); string(in) != "$HOME do it" {
		t.Errorf("stdin %q", in)
	}
}

// rows0 is the review run of TestReviewOnLane again (it was cleared for the failed-start check).
func rows0(t *testing.T, e *Engine, w *fakeWrapi) []laneRun {
	t.Helper()
	return []laneRun{{Task: RoleReview, Run: "run-1", Driver: "pool", Attempt: 1, Started: time.Now().Unix(), Status: "active", Dir: w.prepared[0].Dir}}
}

// A task dropped or finished while its run went on is left alone.
func TestLaneLeavesChangedTasks(t *testing.T) {
	e, _, rt, w := laneEngine(t, plan.Result{}, task("T-0001", "dropped", "P1", "autopilot research"),
		task("T-0002", "done", "P1", "autopilot chore"))
	old := time.Now().Add(-20 * time.Minute).Unix()
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "pool", Attempt: 1, Started: old, Status: "active", Dir: "/o/1"},
		laneRun{Task: "T-0002", Run: "r2", Driver: "pool", Attempt: 1, Started: old, Status: "active", Dir: "/o/2"})
	w.runs = []WrapiRun{{ID: "r1", Status: "done"}, {ID: "r2", Status: "failed"}}
	e.laneTick(context.Background(), rt.tasks)
	if len(rt.sets) != 0 || len(w.starts) != 0 || len(rt.logs) != 2 {
		t.Fatalf("sets %v starts %d logs %v", rt.sets, len(w.starts), rt.logs)
	}
	if rows := e.laneRuns(); rows[0].Status != "done" || rows[1].Status != "failed" {
		t.Errorf("rows %+v", rows)
	}
}

// drivers of the starts, in order.
func startDrivers(w *fakeWrapi) (out []string) {
	for _, s := range w.starts {
		out = append(out, s.Driver)
	}
	return
}

// Concurrent runs always get distinct concrete drivers; with fewer free drivers
// than slots the rest wait (never pool), and an active pool run blocks every start.
func TestLaneDistinctDrivers(t *testing.T) {
	var tasks []Task
	for i := 1; i <= 3; i++ {
		tasks = append(tasks, task(fmt.Sprintf("T-%04d", i), "todo", "P1", "autopilot research"))
	}
	e, _, rt, w := laneEngine(t, plan.Result{}, tasks...)
	e.laneTick(context.Background(), rt.tasks)
	if got := startDrivers(w); !slices.Equal(got, []string{"mercury", "ecosia", "google-ai"}) {
		t.Fatalf("3 tasks → %v, want 3 distinct drivers", got)
	}

	// Our ratings move a driver up; the configured concrete driver goes first.
	e, _, rt, w = laneEngine(t, plan.Result{}, tasks...)
	for range 30 {
		e.rate("deepai", "quality", 10, "test")
	}
	e.Cfg.Wrapi.Driver = "chatgpt"
	e.laneTick(context.Background(), rt.tasks)
	if got := startDrivers(w); !slices.Equal(got, []string{"chatgpt", "deepai", "mercury"}) {
		t.Fatalf("ratings/preference order %v", got)
	}

	// Two healthy drivers, cap 4: two runs, the third task waits; no fast failure.
	e, _, rt, w = laneEngine(t, plan.Result{}, tasks...)
	w.drivers = append(healthy("mercury", "ecosia"), WrapiDriver{Site: "lumo", Score: 99, Cooldown: 60},
		WrapiDriver{Site: "low", Score: 10}, WrapiDriver{Site: "x", Score: 99, Excluded: "not in the pool"},
		WrapiDriver{Site: e.Cfg.Local.Driver, Score: 99})
	e.laneTick(context.Background(), rt.tasks)
	if got := startDrivers(w); !slices.Equal(got, []string{"mercury", "ecosia"}) || e.St.Int("wrapi/fastfail", 0) != 0 {
		t.Fatalf("2 free drivers → %v (fastfail %d)", got, e.St.Int("wrapi/fastfail", 0))
	}
	e.laneTick(context.Background(), rt.tasks) // both still busy (not listed yet)
	if len(w.starts) != 2 {
		t.Fatalf("a busy driver was reused: %v", startDrivers(w))
	}

	// A legacy pool run may sit on any driver: nothing starts beside it.
	e, _, rt, w = laneEngine(t, plan.Result{}, tasks...)
	seedRun(t, e, laneRun{Task: "T-0009", Run: "r9", Driver: "pool", Attempt: 1, Started: time.Now().Unix(), Status: "active", Dir: "/o/9"})
	e.laneTick(context.Background(), rt.tasks)
	if len(w.starts) != 0 {
		t.Fatalf("started beside a pool run: %v", startDrivers(w))
	}

	// wrapi drivers fails → nothing starts (never the configured pool).
	e, _, rt, w = laneEngine(t, plan.Result{}, tasks...)
	w.drivers = nil
	e.laneTick(context.Background(), rt.tasks)
	if len(w.starts) != 0 {
		t.Fatalf("no ranking → %v", startDrivers(w))
	}
}

// An error moves the task at once (same tick) to the next free driver: not one
// another active run holds, not one this task used.
func TestLaneErrorNextDriver(t *testing.T) {
	e, _, rt, w := laneEngine(t, plan.Result{}, task("T-0001", "doing", "P1", "autopilot research"),
		task("T-0002", "doing", "P1", "autopilot research"))
	rt.tasks[0].Assignee, rt.tasks[1].Assignee = "wrapi", "wrapi"
	old := time.Now().Add(-20 * time.Minute).Unix()
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "mercury", Attempt: 1, Started: old, Status: "active", Dir: "/o/1"},
		laneRun{Task: "T-0002", Run: "r2", Driver: "ecosia", Attempt: 1, Started: old, Status: "active", Dir: "/o/2"})
	w.runs = []WrapiRun{{ID: "r1", Driver: "mercury", Status: "failed", Text: "site refused"}, {ID: "r2", Driver: "ecosia", Status: "running"}}
	e.laneTick(context.Background(), rt.tasks)
	if got := startDrivers(w); !slices.Equal(got, []string{"google-ai"}) {
		t.Fatalf("retry on %v, want google-ai (mercury failed, ecosia busy)", got)
	}
	if e.counts()["mercury"].err != 1 {
		t.Errorf("counts %v", e.counts())
	}

	// No free driver left → back to the queue, not pool, not a fast failure.
	w.drivers = healthy("mercury", "ecosia", "google-ai")
	rows := e.laneRuns()
	rows[2].Started = old
	seedRun(t, e, rows...)
	w.runs[0].Driver = "google-ai" // moved there, failed again
	rt.sets = nil
	e.laneTick(context.Background(), rt.tasks)
	if len(w.starts) != 2 || w.starts[1].Driver != "mercury" {
		// mercury is free again and the only one: a used driver beats waiting forever
		t.Fatalf("starts %v sets %v", startDrivers(w), rt.sets)
	}
	w.drivers = healthy("ecosia")
	rows = e.laneRuns()
	rows[3].Started = old
	seedRun(t, e, rows...)
	w.runs[0].Driver = "mercury"
	e.Cfg.Wrapi.Attempts = 5
	rt.sets = nil
	e.laneTick(context.Background(), rt.tasks)
	if len(w.starts) != 2 || len(rt.sets) != 1 || !strings.Contains(rt.sets[0], "T-0001 status=todo assignee= | wrapi lane: no free driver") ||
		e.St.Int("wrapi/fastfail", 0) != 0 {
		t.Fatalf("no free driver: starts %v sets %v", startDrivers(w), rt.sets)
	}
}

// A run whose log ends in a wait (its driver refuses) is stopped and moved to
// the next driver in the same tick; it counts as an attempt, not a fast failure.
func TestLaneStallSwitchesDriver(t *testing.T) {
	e, _, rt, w := laneEngine(t, plan.Result{}, task("T-0001", "doing", "P1", "autopilot research"))
	rt.tasks[0].Assignee = "wrapi"
	now := time.Now().Unix()
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "mercury", Attempt: 1, Started: now - 30, Status: "active", Dir: "/o/1"})
	w.runs = []WrapiRun{{ID: "r1", Driver: "mercury", Status: "running"}}
	w.logs["r1"] = []string{"09:40:01 step 3 run go test ./...", "09:40:09 step 3 FAIL: TestX failed"}
	e.laneTick(context.Background(), rt.tasks)
	if len(w.stopped) != 0 || len(w.starts) != 0 {
		t.Fatalf("an error in the work is no stall: stopped %v", w.stopped)
	}
	w.logs["r1"] = append(w.logs["r1"], `09:40:30 step 4 waiting 30s: Post "http://127.0.0.1:8787/v1/ask": dial tcp 127.0.0.1:8787: connect: connection refused`)
	e.laneTick(context.Background(), rt.tasks)
	if len(w.stopped) != 0 {
		t.Fatalf("a wait for the local wrapi serve is no stall (patience handles it): stopped %v", w.stopped)
	}
	w.logs["r1"] = append(w.logs["r1"], "09:41:00 step 4 waiting 1m4s: mercury: rate limited (429)", "")
	e.laneTick(context.Background(), rt.tasks)
	if !slices.Equal(w.stopped, []string{"r1"}) || !slices.Equal(startDrivers(w), []string{"ecosia"}) {
		t.Fatalf("stall: stopped %v starts %v", w.stopped, startDrivers(w))
	}
	rows := e.laneRuns()
	if rows[0].Status != "failed" || rows[1].Attempt != 2 || rows[1].Driver != "ecosia" || e.St.Int("wrapi/fastfail", 0) != 0 ||
		e.counts()["mercury"].err != 1 {
		t.Fatalf("rows %+v fastfail %d", rows, e.St.Int("wrapi/fastfail", 0))
	}
	// pool runs fail over inside wrapi: never stopped by the lane
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "pool", Attempt: 1, Started: now - 30, Status: "active", Dir: "/o/1"})
	w.stopped = nil
	e.laneTick(context.Background(), rt.tasks)
	if len(w.stopped) != 0 {
		t.Fatalf("stopped a pool run: %v", w.stopped)
	}
}

// Ratings and counts belong to one site: a spec is refused by the CLI path and
// skipped by the lane.
func TestRateOnlySites(t *testing.T) {
	e, _, rt, w := laneEngine(t, at("HIGH", 0, 0.1, 0.5), task("T-0001", "doing", "P1", "autopilot research"))
	rt.tasks[0].Assignee = "wrapi"
	for _, d := range []string{"pool", "auto", "auto:code", "a,b"} {
		if _, err := e.Rate(d, "quality", 5, "x"); err == nil || !strings.Contains(err.Error(), "not one site") {
			t.Errorf("Rate(%q) = %v", d, err)
		}
	}
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "pool", Attempt: 1, Started: time.Now().Add(-10 * time.Minute).Unix(), Status: "active", Dir: "/o/1"})
	w.runs = []WrapiRun{{ID: "r1", Status: "done", Driver: "pool"}}
	e.laneTick(context.Background(), rt.tasks)
	if r := e.Ratings(); len(r) != 0 {
		t.Errorf("ratings %+v", r)
	}
	if sets := strings.Join(rt.sets, "\n"); !strings.Contains(sets, "wrapi rate SITE ") {
		t.Errorf("hint: %s", sets)
	}
	if _, err := e.Rate("mercury", "quality", 5, "x"); err != nil {
		t.Error(err)
	}
}

// A failed run goes on on the next driver with its id and dir: once per tick,
// and nothing of the first driver is booked on the second.
func TestLaneMoveKeepsProgress(t *testing.T) {
	ctx := context.Background()
	e, _, rt, w := laneEngine(t, plan.Result{}, task("T-0001", "doing", "P1", "autopilot research"))
	rt.tasks[0].Assignee = "wrapi"
	dir := filepath.Join(e.Cfg.Wrapi.OutDir, "T-0001", "1-1")
	seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "mercury", Attempt: 1, Started: time.Now().Add(-10 * time.Minute).Unix(), Status: "active", Dir: dir})
	w.runs = []WrapiRun{{ID: "r1", Driver: "mercury", Status: "failed", Text: "rate limited"}}
	w.logs["r1"] = []string{"12-28 00:10:00 1 waiting 30s: mercury: rate limited (429)"}
	w.events["r1"] = []WrapiEvent{{Type: "wait", Time: time.Now()}}
	e.laneTick(ctx, rt.tasks)
	rows := e.laneRuns()
	if !slices.Equal(w.resumed, []string{"r1"}) || len(w.prepared) != 0 || len(rows) != 2 || rows[0].Status != "failed" ||
		rows[1].Run != "r1" || rows[1].Dir != dir || rows[1].Driver != "ecosia" || rows[1].Attempt != 2 || rows[1].Status != "active" {
		t.Fatalf("resumed %v prepared %v rows %+v", w.resumed, w.prepared, rows)
	}
	if es := e.LaneErrors(9, ""); len(es) != 1 || e.counts()["mercury"].err != 1 {
		t.Fatalf("errors %+v counts %+v", es, e.counts())
	}
	if gone, err := e.Clean(ctx, "T-0001"); err != nil || len(gone) != 0 {
		t.Fatalf("cleaned the dir of an active run: %v %v", gone, err)
	}

	// A tick right after the move may still see the old status.
	e.laneTick(ctx, rt.tasks)
	if len(w.resumed) != 1 {
		t.Fatalf("the old status burned an attempt: %v", w.resumed)
	}

	// It runs on the new driver: the wait before the move is no stall.
	w.runs = []WrapiRun{{ID: "r1", Driver: "ecosia", Status: "running"}}
	w.logs["r1"] = append(w.logs["r1"], "12-28 00:11:00 1 moved from mercury to ecosia")
	w.events["r1"] = append(w.events["r1"], WrapiEvent{Type: "move", OK: true, Time: time.Now()})
	e.laneTick(ctx, rt.tasks)
	if len(w.stopped) != 0 || len(w.resumed) != 1 {
		t.Fatalf("stopped %v resumed %v", w.stopped, w.resumed)
	}
	w.runs[0].Status = "done"
	e.laneTick(ctx, rt.tasks)
	if es := e.LaneErrors(9, "ecosia"); len(es) != 0 || e.counts()["ecosia"].err != 0 {
		t.Fatalf("mercury's errors booked on ecosia: %+v", es)
	}
	if gone, err := e.Clean(ctx, "T-0001"); err != nil || len(gone) != 1 || len(w.removed) != 1 {
		t.Fatalf("shared dir: gone %v removed %v %v", gone, w.removed, err)
	}
	for _, r := range e.laneRuns() {
		if r.Dir != "" {
			t.Errorf("row keeps a removed dir: %+v", r)
		}
	}
}

// A run that can't be resumed, or is gone, starts afresh in a new dir.
func TestLaneMoveFallsBack(t *testing.T) {
	for name, gone := range map[string]bool{"refused": false, "vanished": true} {
		e, _, rt, w := laneEngine(t, plan.Result{}, task("T-0001", "doing", "P1", "autopilot research"))
		rt.tasks[0].Assignee = "wrapi"
		seedRun(t, e, laneRun{Task: "T-0001", Run: "r1", Driver: "mercury", Attempt: 1, Started: time.Now().Add(-10 * time.Minute).Unix(), Status: "active", Dir: "/o/1"})
		if !gone {
			w.runs, w.moveErr = []WrapiRun{{ID: "r1", Driver: "mercury", Status: "failed"}}, errors.New("no")
		}
		e.laneTick(context.Background(), rt.tasks)
		if rows := e.laneRuns(); len(w.resumed) != 0 || len(w.prepared) != 1 || len(rows) != 2 || rows[1].Run != "run-1" || rows[1].Attempt != 2 {
			t.Errorf("%s: resumed %v prepared %d rows %+v", name, w.resumed, len(w.prepared), rows)
		}
	}
}
