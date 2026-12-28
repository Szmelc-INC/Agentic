package autopilot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/gpugate"
)

type fakeLocal struct {
	prepared []Workspace
	starts   []LocalStart
	runs     []WrapiRun
	stops    []string
	resumes  []string
	// live: Stop/Resume change the listed status (stopped/running);
	// resumeErr fails every resume; resumeNoop: resume "works" but the run stays stopped.
	live       bool
	resumeErr  error
	resumeNoop bool
	stopLag    bool // Stop only asks: the run still lists as running until land()
}

func (f *fakeLocal) set(id, status string) {
	for i := range f.runs {
		if f.runs[i].ID == id {
			f.runs[i].Status = status
		}
	}
}

func (f *fakeLocal) Prepare(_ context.Context, w Workspace) error {
	f.prepared = append(f.prepared, w)
	if err := os.MkdirAll(w.Dir, 0o755); err != nil {
		return err
	}
	for n, s := range w.Files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(w.Dir, n)), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(w.Dir, n), []byte(s), 0o644); err != nil {
			return err
		}
	}
	return nil
}
func (f *fakeLocal) Start(_ context.Context, s LocalStart) (string, error) {
	f.starts = append(f.starts, s)
	id := fmt.Sprintf("new-%d", len(f.starts))
	if f.live {
		f.runs = append(f.runs, WrapiRun{ID: id, Status: "running"})
	}
	return id, nil
}
func (f *fakeLocal) Runs(context.Context) ([]WrapiRun, error) { return f.runs, nil }
func (f *fakeLocal) Stop(_ context.Context, id string) error {
	f.stops = append(f.stops, id)
	if f.live && !f.stopLag {
		f.set(id, "stopped")
	}
	return nil
}
func (f *fakeLocal) Resume(_ context.Context, id string) error {
	f.resumes = append(f.resumes, id)
	if f.resumeErr != nil {
		return f.resumeErr
	}
	if f.live && !f.resumeNoop {
		f.set(id, "running")
	}
	return nil
}
func (f *fakeLocal) Remove(_ context.Context, w Workspace) error { return os.RemoveAll(w.Dir) }

// gateSwitch is a test gate; since is when it last changed (zero: long ago).
type gateSwitch struct {
	open  bool
	since time.Time
}

func (g *gateSwitch) state(context.Context) gpugate.State {
	since := g.since
	if since.IsZero() {
		since = time.Unix(1, 0)
	}
	if g.open {
		return gpugate.State{Open: true, Since: since, Source: "watcher"}
	}
	return gpugate.State{Open: false, Reason: "game:70", Since: since, Source: "watcher"}
}

func localEngine(t *testing.T, p plan.Result, tasks ...Task) (*Engine, *fakeUnits, *recTasks, *fakeLocal, *gateSwitch) {
	t.Helper()
	e, u := engine(t, p)
	e.Cfg.Local.Enabled = true
	e.Cfg.Local.OutDir, e.Cfg.Local.Worktree = t.TempDir(), t.TempDir()
	e.Cfg.Local.Onboard = "" // never the owner's real file
	rt := &recTasks{tasks: tasks, shows: map[string]string{}}
	l, g := &fakeLocal{}, &gateSwitch{}
	e.Tasks, e.Local, e.Gate = rt, l, g.state
	return e, u, rt, l, g
}

func TestLocalConfig(t *testing.T) {
	l := DefaultConfig().Local
	if l.Enabled || l.Max != 1 || l.Model != "srchmnmichael/Qwen3.8-Uncensored:q4_K_M" || l.Driver != "ollama-uncensored" || !l.Private ||
		!slices.Equal(l.Tags, []string{"via-local", "local"}) || l.Assignee != "local" || l.Harness != "wrapi" ||
		l.stallS() != 2700 || l.resumeAfter() != time.Minute || l.ResumeTries != 3 {
		t.Fatalf("defaults: %+v", l)
	}
	f := filepath.Join(t.TempDir(), "autopilot.json")
	for bad, want := range map[string]string{
		`{"local_lane": {"enabled": true, "driver": "pool"}}`:            "one local driver",
		`{"local_lane": {"enabled": true, "driver": "a,b"}}`:             "one local driver",
		`{"local_lane": {"enabled": true, "driver": "auto:code"}}`:       "one local driver",
		`{"local_lane": {"enabled": true, "harness": "szajs-code"}}`:     "harness",
		`{"local_lane": {"enabled": true, "gate": "rel/gpu-gate.json"}}`: "absolute",
		`{"local_lane": {"enabled": true, "resume_tries": 0}}`:           "resume_tries",
		`{"local_lane": {"enabled": true, "stall": "soon"}}`:             "stall",
	} {
		_ = os.WriteFile(f, []byte(bad), 0o644)
		if _, err := LoadConfig(f); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	_ = os.WriteFile(f, []byte(`{"local_lane": {"enabled": true, "model": "qwen3.8:27b", "driver": "ollama-qwen38"}}`), 0o644)
	if c, err := LoadConfig(f); err != nil || c.Local.Model != "qwen3.8:27b" || c.Local.Max != 1 {
		t.Fatalf("partial: %+v %v", c.Local, err)
	}
}

func TestLocalQueueSplit(t *testing.T) {
	c := DefaultConfig()
	c.Wrapi.Enabled, c.Local.Enabled = true, true
	priv := task("T-0003", "todo", "P1", "autopilot local")
	priv.Vis = "private"
	privResearch := task("T-0005", "todo", "P1", "autopilot research")
	privResearch.Vis = "private"
	tasks := []Task{
		task("T-0001", "todo", "P1", "autopilot via-local research"), // local beats wrapi
		task("T-0002", "todo", "P1", "autopilot research"),
		priv,
		task("T-0004", "todo", "P1", "autopilot"),
		privResearch, // never WrAPI; not local-tagged → Claude
		task("T-0006", "doing", "P1", "autopilot local"), // mid-run on Claude
	}
	ids := func(items []Item) (out []string) {
		for _, i := range items {
			out = append(out, i.ID)
		}
		return
	}
	if got := ids(c.LocalQueue(tasks, nil)); !slices.Equal(got, []string{"T-0001", "T-0003"}) {
		t.Errorf("local queue %v", got)
	}
	if got := ids(c.LaneQueue(tasks, nil)); !slices.Equal(got, []string{"T-0002"}) {
		t.Errorf("wrapi queue %v", got)
	}
	if got := ids(c.Rank(tasks, nil, false)); !slices.Equal(got, []string{"T-0006", "T-0004", "T-0005"}) {
		t.Errorf("claude queue %v", got)
	}
	c.Local.Private = false
	if got := ids(c.LocalQueue(tasks, nil)); !slices.Equal(got, []string{"T-0001"}) {
		t.Errorf("no private: local queue %v", got)
	}
}

// Closed gate: no spawn, and the local task does not fall back to Claude.
// Open gate: one run (max 1), one driver, private → no helpers.
func TestLocalGateSpawn(t *testing.T) {
	priv := task("T-0002", "todo", "P1", "autopilot local")
	priv.Vis = "private"
	e, u, rt, l, g := localEngine(t, plan.Result{Agents: 3, Tier: "HIGH", Src: "live"},
		task("T-0001", "todo", "P0", "autopilot via-local"), priv)
	rt.shows["T-0001"] = "---\nid: T-0001\n---\nSummarise the logs.\nrepo: \n## Log\n- x"
	e.Cfg.Local.Onboard = filepath.Join(t.TempDir(), "ONBOARD.md")
	if err := os.WriteFile(e.Cfg.Local.Onboard, []byte("# ONBOARD\nBoard at "+home()+"/board\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	claude := func() (out []string) {
		for _, j := range u.jobs {
			if !IsRole(j.ID) {
				out = append(out, j.ID)
			}
		}
		return
	}
	if len(l.starts) != 0 || len(claude()) != 0 {
		t.Fatalf("closed gate: local %d, claude %v", len(l.starts), claude())
	}
	g.open = true
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.starts) != 1 || len(claude()) != 0 {
		t.Fatalf("open gate: local %d (want 1, max 1), claude %v", len(l.starts), claude())
	}
	s := l.starts[0]
	if s.Driver != "ollama-uncensored" || s.Private || !strings.Contains(s.Brief, "progress.md") || !strings.Contains(s.Brief, "@delegate") {
		t.Fatalf("start %+v", s)
	}
	if !strings.HasPrefix(s.Brief, "First read .lane/ONBOARD.md") || strings.Contains(s.Brief, "Board at") {
		t.Fatalf("brief must name the onboarding file, not inline it: %q", s.Brief)
	}
	if b, err := os.ReadFile(filepath.Join(s.Dir, ".lane/ONBOARD.md")); err != nil || string(b) != "# ONBOARD\nBoard at ~/board\n" {
		t.Fatalf("ONBOARD.md (home path must become ~ for a run with helpers) %q %v", b, err)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "progress.md"))
	if err != nil || !strings.Contains(string(b), "T-0001") || !strings.Contains(string(b), "run new-1 started") {
		t.Fatalf("progress.md %q %v", b, err)
	}
	if !slices.ContainsFunc(rt.sets, func(x string) bool { return strings.HasPrefix(x, "T-0001 status=doing assignee=local") }) {
		t.Fatalf("claim: %q", rt.sets)
	}
	// One run per driver (one model at a time): a higher cap starts no second run.
	e.Cfg.Local.Max = 2
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.starts) != 1 {
		t.Fatalf("a second run on the one local driver: %+v", l.starts)
	}
	// The first run ended: the private one gets its turn, no helpers.
	rows := e.runsAt("local")
	rows[0].Status = "done"
	for i := range rt.tasks {
		if rt.tasks[i].ID == "T-0001" {
			rt.tasks[i].Status = "done"
		}
	}
	if err := e.saveRunsAt("local", rows); err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.starts) != 2 || !l.starts[1].Private || strings.Contains(l.starts[1].Brief, "@delegate") {
		t.Fatalf("private start %+v", l.starts[1:])
	}
	if b, _ := os.ReadFile(filepath.Join(l.starts[1].Dir, ".lane/ONBOARD.md")); !strings.Contains(string(b), "Board at "+home()+"/board") {
		t.Fatalf("private run: onboarding keeps real paths: %q", b)
	}
	// A missing onboarding file is no onboarding, never a failed start.
	if readOnboard(filepath.Join(t.TempDir(), "nope.md")) != "" || readOnboard("") != "" {
		t.Fatal("missing onboarding file")
	}
}

func TestLocalPauseResume(t *testing.T) {
	doing := task("T-0001", "doing", "P1", "autopilot via-local")
	doing.Assignee = "local"
	e, _, rt, l, g := localEngine(t, plan.Result{Agents: 1, Tier: "HIGH", Src: "live"}, doing,
		task("T-0002", "todo", "P1", "autopilot via-local"))
	dir := filepath.Join(e.Cfg.Local.OutDir, "T-0001", "1-1")
	_ = os.MkdirAll(dir, 0o755)
	now := time.Now().Unix()
	if err := e.saveRunsAt("local", []laneRun{{Task: "T-0001", Run: "loc-7", Driver: "ollama-uncensored", Attempt: 1, Started: now - 600, Status: "active", Dir: dir}}); err != nil {
		t.Fatal(err)
	}
	l.runs = []WrapiRun{{ID: "loc-7", Status: "running"}}
	ctx := context.Background()
	// The watcher's hook: gate closed → paused at once.
	if err := e.LocalSync(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.stops, []string{"loc-7"}) || e.runsAt("local")[0].Status != "paused" {
		t.Fatalf("pause: stops %v rows %+v", l.stops, e.runsAt("local"))
	}
	l.runs = []WrapiRun{{ID: "loc-7", Status: "stopped"}}
	if err := e.Tick(ctx); err != nil { // closed: nothing else happens, the claim stays
		t.Fatal(err)
	}
	if len(l.starts) != 0 || len(rt.sets) != 0 || len(l.stops) != 1 {
		t.Fatalf("closed tick: starts %d sets %q stops %v", len(l.starts), rt.sets, l.stops)
	}
	// Open: resumed, the paused run keeps the only slot, a still-"stopped" listing is not a failure.
	g.open = true
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	rows := e.runsAt("local")
	if !slices.Equal(l.resumes, []string{"loc-7"}) || rows[0].Status != "active" || len(l.starts) != 0 || len(rows) != 1 {
		t.Fatalf("resume: resumes %v starts %d rows %+v", l.resumes, len(l.starts), rows)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "progress.md"))
	if !strings.Contains(string(b), "paused, GPU gate closed (game:70)") || !strings.Contains(string(b), "resumed") {
		t.Fatalf("progress.md: %q", b)
	}
	// Done → back to Claude for a review, lane tags gone.
	l.runs = []WrapiRun{{ID: "loc-7", Status: "done", Text: "DONE: a.md — summary"}}
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rt.sets, func(x string) bool {
		return strings.HasPrefix(x, "T-0001 status=todo assignee= tags=autopilot,verify,via-local-done ")
	}) {
		t.Fatalf("done: %q", rt.sets)
	}
	if len(l.starts) != 1 || l.starts[0].Dir == dir { // the slot is free: next task
		t.Fatalf("next start: %+v", l.starts)
	}
}

func TestLocalFailRetriesSameDriverThenClaude(t *testing.T) {
	doing := task("T-0001", "doing", "P1", "autopilot via-local research")
	doing.Assignee = "local"
	e, _, rt, l, g := localEngine(t, plan.Result{Agents: 1, Tier: "HIGH", Src: "live"}, doing)
	g.open = true
	now := time.Now().Unix()
	_ = e.saveRunsAt("local", []laneRun{{Task: "T-0001", Run: "loc-1", Driver: "ollama-uncensored", Attempt: 1, Started: now - 900, Status: "active"}})
	l.runs = []WrapiRun{{ID: "loc-1", Status: "failed", Text: "model server down"}}
	ctx := context.Background()
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.starts) != 1 || l.starts[0].Driver != "ollama-uncensored" {
		t.Fatalf("retry: %+v", l.starts)
	}
	rows := e.runsAt("local")
	rows[len(rows)-1].Started = now - 900
	_ = e.saveRunsAt("local", rows)
	l.runs = []WrapiRun{{ID: "loc-1", Status: "failed"}, {ID: "new-1", Status: "failed"}}
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.starts) != 1 || !slices.ContainsFunc(rt.sets, func(x string) bool {
		return strings.Contains(x, "tags=autopilot,research") && strings.Contains(x, "local failed 2× → claude")
	}) {
		t.Fatalf("hand to claude: starts %d sets %q", len(l.starts), rt.sets)
	}
}

func TestCLILocalStartArgs(t *testing.T) {
	c := CLILocal{Cmd: "wrapi", Addr: "127.0.0.1:8799"}
	got := strings.Join(c.StartArgs(LocalStart{Dir: "/d", Driver: "ollama-lane", Steps: 0, Timeout: "4h", Patience: "10m", Private: true}), " ")
	got = strings.Join(c.StartArgs(LocalStart{Dir: "/d", Driver: "ollama-lane", Steps: 0, Timeout: "4h", Patience: "10m", Private: true,
		RO: []string{"/a", "/b"}}), " ")
	want := "agent start --addr 127.0.0.1:8799 --json --no-color --steps 0 --timeout 4h --patience 10m --driver ollama-lane --depth 0 --ro /a --ro /b -C /d -"
	if got != want {
		t.Fatalf("argv\n got %s\nwant %s", got, want)
	}
	if strings.Contains(strings.Join(CLILocal{Cmd: "wrapi"}.StartArgs(LocalStart{Driver: "x"}), " "), "--depth") {
		t.Fatal("--depth 0 on a public task")
	}
	for _, d := range []string{"pool", "auto", "auto:code", "a,b", ""} {
		if _, err := c.Start(context.Background(), LocalStart{Driver: d}); err == nil {
			t.Errorf("driver %q accepted", d)
		}
	}
}

func TestRoDirsAndAdopt(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	body, ro := roDirs("Do it.\nro: " + d1 + ", " + d2 + ",/nope/x\nend")
	if body != "Do it.\nend" || !slices.Equal(ro, []string{d1, d2}) {
		t.Fatalf("roDirs %q %v", body, ro)
	}
	e, _, rt, l, g := localEngine(t, plan.Result{Agents: 1, Tier: "HIGH", Src: "live"})
	dir := t.TempDir()
	if err := e.LocalAdopt(context.Background(), "T-0290", "agent-1", dir); err != nil {
		t.Fatal(err)
	}
	if err := e.LocalAdopt(context.Background(), "T-0290", "agent-1", dir); err == nil {
		t.Fatal("adopted twice")
	}
	rows := e.runsAt("local")
	if len(rows) != 1 || rows[0].Status != "active" || rows[0].Dir != dir || !strings.HasPrefix(rt.sets[0], "T-0290 status=doing assignee=local") {
		t.Fatalf("adopt: %+v %q", rows, rt.sets)
	}
	if err := e.LocalSync(context.Background()); err != nil || !slices.Equal(l.stops, []string{"agent-1"}) || g.open {
		t.Fatalf("adopted run not paused on a closed gate: %v %v", err, l.stops)
	}
}

// The onboarding file is internal: in a repo worktree git must not see it.
func TestPrepareHidesLaneDir(t *testing.T) {
	ctx, repo, origin := context.Background(), t.TempDir(), t.TempDir()
	git := func(dir string, a ...string) string {
		t.Helper()
		b, err := run(ctx, nil, "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, a...)...)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	git(origin, "init", "-q", "-b", "main")
	git(origin, "commit", "-q", "--allow-empty", "-m", "x")
	git(repo, "clone", "-q", origin, ".")
	ws := Workspace{Dir: filepath.Join(t.TempDir(), "w"), Repo: repo, Branch: "local/x", Files: map[string]string{
		"progress.md": "p", ".lane/ONBOARD.md": "secret", ".lane/.gitignore": "*\n", "../escape.md": "e"}}
	if err := (CLIWrapi{}).Prepare(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(ws.Dir, ".lane/ONBOARD.md")); err != nil || string(b) != "secret" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, "..", "escape.md")); err == nil {
		t.Fatal("a file name escaped the run dir")
	}
	if st := git(ws.Dir, "status", "--porcelain", "-uall"); strings.Contains(st, ".lane") || !strings.Contains(st, "progress.md") {
		t.Fatalf("git status: %q", st)
	}
}

// A task the model declines at once is an attempt, not a sign that the model
// server is down: it goes to Claude and never stops the lane.
func TestLocalDeclinedIsAnAttempt(t *testing.T) {
	doing := task("T-0001", "doing", "P1", "autopilot via-local research")
	doing.Assignee = "local"
	e, _, rt, l, g := localEngine(t, plan.Result{Agents: 1, Tier: "HIGH", Src: "live"}, doing)
	g.open = true
	_ = e.St.Put("local/fastfail", laneFastStop-1)
	_ = e.saveRunsAt("local", []laneRun{{Task: "T-0001", Run: "loc-1", Driver: "ollama-uncensored", Attempt: e.Cfg.Local.Attempts,
		Started: time.Now().Unix() - 5, Status: "active"}})
	l.runs = []WrapiRun{{ID: "loc-1", Status: "failed", Text: "the model declined the task: I can't help with that."}}
	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.St.Has("local/stopped") || e.St.Int("local/fastfail", 0) != 0 || len(l.starts) != 0 ||
		!slices.ContainsFunc(rt.sets, func(x string) bool { return strings.Contains(x, "→ claude") }) {
		t.Fatalf("stopped %v, fastfail %d, starts %d, sets %q", e.St.Has("local/stopped"), e.St.Int("local/fastfail", 0), len(l.starts), rt.sets)
	}
}
