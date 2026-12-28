package autopilot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/provider"
	"github.com/Szmelc-INC/Agentic/internal/zcode"
)

type fakeZcode struct {
	st   provider.Status
	edit func(dir string) // what the model does in the worktree
	err  error
	opts []zcode.RunOptions
}

func (f *fakeZcode) Key(context.Context, Router) (string, error)     { return "sekret", nil }
func (f *fakeZcode) Status(context.Context) (provider.Status, error) { return f.st, nil }
func (f *fakeZcode) Run(_ context.Context, _ Router, o zcode.RunOptions) (*zcode.Result, error) {
	f.opts = append(f.opts, o)
	if f.edit != nil {
		f.edit(o.Workspace)
	}
	return &zcode.Result{OK: f.err == nil, Response: "done, @someone ``` sekret"}, f.err
}

func plain(used ...float64) provider.Status {
	st := provider.Status{State: provider.StateOK}
	for i, u := range used {
		st.Windows = append(st.Windows, provider.Window{Name: []string{"5h", "7d"}[i], Used: u})
	}
	return st
}

// zcodeEngine is an engine with one zcode lane, a repo with a bare origin and a fake gh.
func zcodeEngine(t *testing.T) (e *Engine, rt *recTasks, z *fakeZcode, origin, ghLog string) {
	t.Helper()
	tmp := t.TempDir()
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t", "PATH": tmp + "/bin:" + os.Getenv("PATH")} {
		t.Setenv(k, v)
	}
	repo := filepath.Join(tmp, "repo")
	origin, ghLog = filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "gh.log")
	_ = os.MkdirAll(tmp+"/bin", 0o755)
	_ = os.WriteFile(tmp+"/bin/gh", []byte("#!/bin/sh\n{ echo \"$@\"; cat; } >'"+ghLog+"'\necho https://example.test/pull/7\n"), 0o755)
	for _, a := range [][]string{{"init", "-q", "--bare", origin}, {"init", "-q", "-b", "main", repo}, {"-C", repo, "commit", "-q", "--allow-empty", "-m", "one"},
		{"-C", repo, "remote", "add", "origin", origin}, {"-C", repo, "push", "-q", "origin", "main"}} {
		if b, err := exec.Command("git", a...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", a, b)
		}
	}
	e, _ = engine(t, plan.Result{})
	task := Task{ID: "T-0021", Kind: "task", Status: "todo", Title: "add a file", Tags: []string{"autopilot", "autopilot-zcode"}}
	rt = &recTasks{tasks: []Task{task}, shows: map[string]string{"T-0021": "---\nid: T-0021\n---\nWrite new.txt\nrepo: " + repo + "\n\n## Log\n"}}
	z = &fakeZcode{st: plain(0.1, 0.2), edit: func(d string) { _ = os.WriteFile(d+"/new.txt", []byte("x\n"), 0o644) }}
	base := e.Cfg.Router
	base.OutDir = filepath.Join(tmp, "lane", "out")
	e.Tasks, e.Zcode, e.Router = rt, z, HTTPRouter{}
	e.Cfg.Router.Enabled = false
	e.Cfg.Providers = []Router{Router{Name: "zcode", Kind: KindZcode, Enabled: true, AuthCmd: []string{"key"}}.inherit(base)}
	return e, rt, z, origin, ghLog
}

func TestZcodeConfig(t *testing.T) {
	f := filepath.Join(t.TempDir(), "autopilot.json")
	load := func(s string) (Config, error) { _ = os.WriteFile(f, []byte(s), 0o644); return LoadConfig(f) }
	for bad, want := range map[string]string{
		`{"provider_lanes": [{"name": "zcode", "kind": "zcod", "provider": "zai"}]}`:           "kind",
		`{"provider_lanes": [{"name": "zcode", "kind": "zcode", "model": "zai-api/GLM-5.3"}]}`: "meter sees no other",
	} {
		if _, err := load(bad); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	c, err := load(`{"provider_lanes": [{"name": "zcode", "kind": "zcode"}, {"name": "wrapi", "provider": "wrapi"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if z := c.Providers[0]; z.Enabled || z.Model != zcode.DefaultModel || z.Provider != "zai" || z.Timeout != "45m" || z.Cmd != "zcode" || len(z.AuthCmd) != 0 {
		t.Fatalf("zcode defaults: %+v", z)
	}
	if w := c.Providers[1]; w.Model != "wrapi/pool" {
		t.Fatalf("wrapi model: %q", w.Model)
	}
}

func TestZcodeGuard(t *testing.T) {
	e, _, z, _, _ := zcodeEngine(t)
	r := e.Cfg.Providers[0]
	limited := plain(1, 0.2)
	limited.State = provider.StateLimited
	lean := plain(0.5, 0.3)
	lean.State = provider.StateLean
	for name, c := range map[string]struct {
		st   provider.Status
		want string
		why  string
	}{
		"ok":         {plain(0.1, 0.2), "ok", ""},
		"lean":       {lean, "ok", ""},
		"unknown":    {plain(0.1, -1), "hold", "unknown usage"},
		"no windows": {plain(), "hold", "unknown usage"},
		"limited":    {limited, "hold", "limited"},
		"spent":      {plain(0.99, 0.2), "hold", "used 99%"}, // never kill: the window resets by itself
	} {
		z.st = c.st
		if v, why := e.RouterGuard(context.Background(), r); v != c.want || !strings.Contains(why, c.why) {
			t.Errorf("%s: %s %q", name, v, why)
		}
	}
	z.st = plain(0.1, 0.2)
	r.MaxDaily = 1
	_ = e.St.Init()
	_ = e.St.Put(r.key("today"), e.St.Now().Format("2006-01-02")+" 1")
	if v, why := e.RouterGuard(context.Background(), r); v != "hold" || !strings.Contains(why, "max_daily") {
		t.Errorf("max_daily: %s %q", v, why)
	}
	r.AuthCmd, r.MaxDaily = nil, 0
	if v, why := e.RouterGuard(context.Background(), r); v != "hold" || !strings.Contains(why, "no GLM auth") {
		t.Errorf("no auth: %s %q", v, why)
	}
	// the wrapi chat lane waits for the wrapi agent lane
	_ = e.saveRuns([]laneRun{{Task: "T-1", Run: "a", Status: "active"}})
	if v, why := e.routerVerdict(Router{Name: "wrapi", Provider: "wrapi", Hold: 0.9, Kill: 0.98}, RouterUsage{Providers: []ProviderUsage{{Name: "wrapi"}}}, nil); v != "hold" {
		t.Errorf("wrapi while the agent lane runs: %s %q", v, why)
	}
}

func TestZcodeRunOpensDraftPR(t *testing.T) {
	e, rt, z, origin, ghLog := zcodeEngine(t)
	if err := e.AgentTick(context.Background(), e.Cfg.Providers[0]); err != nil {
		t.Fatal(err)
	}
	last := rt.sets[len(rt.sets)-1]
	if !strings.Contains(last, "status=todo assignee= tags=autopilot,verify,verify-diff,via-router-done") {
		t.Fatalf("sets: %v", rt.sets)
	}
	if len(rt.logs) != 1 || !strings.Contains(rt.logs[0], "https://example.test/pull/7") {
		t.Fatalf("logs: %v", rt.logs)
	}
	b, _ := os.ReadFile(ghLog)
	gh := string(b)
	if !strings.Contains(gh, "--draft") || strings.Contains(gh, "sekret") || !strings.Contains(gh, "````text\ndone, @someone ``` ***\n````") {
		t.Fatalf("gh: %s", gh)
	}
	out, err := exec.Command("git", "-C", origin, "log", "--all", "--name-only", "--format=%s").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "T-0021: add a file [skip ci]\n\nnew.txt") {
		t.Fatalf("origin: %v %s", err, out)
	}
	o := z.opts[0]
	if o.APIKey != "sekret" || slices.Contains(o.AllowTools, "Bash") || !slices.Contains(o.DenyTools, "Bash") || strings.Contains(o.Prompt, "repo:") {
		t.Fatalf("options: %+v", o)
	}
	if e.zcodeToday(e.Cfg.Providers[0]) != 1 {
		t.Fatal("run not counted")
	}
}

func TestZcodeRunFailures(t *testing.T) {
	for name, c := range map[string]struct {
		prep func(*Engine, *recTasks, *fakeZcode)
		want string
	}{
		"nothing changed": {func(_ *Engine, _ *recTasks, z *fakeZcode) { z.edit = nil }, "changed nothing"},
		"turn failed":     {func(_ *Engine, _ *recTasks, z *fakeZcode) { z.err = errors.New("401 for sekret") }, "401 for ***"},
		"no repo":         {func(_ *Engine, rt *recTasks, _ *fakeZcode) { rt.shows["T-0021"] = "text" }, "no `repo:` line"},
		"workflow": {func(_ *Engine, _ *recTasks, z *fakeZcode) {
			z.edit = func(d string) { _ = os.MkdirAll(d+"/.github", 0o755); _ = os.WriteFile(d+"/.github/x.yml", nil, 0o644) }
		}, "touches .github/x.yml"},
		"nested git": {func(_ *Engine, _ *recTasks, z *fakeZcode) {
			z.edit = func(d string) { _ = os.MkdirAll(d+"/sub/.git", 0o755) }
		}, "nested sub/.git"},
		"orphan": {func(e *Engine, rt *recTasks, _ *fakeZcode) {
			rt.tasks[0].Status, rt.tasks[0].Assignee = "doing", "router-zcode"
		}, "the run died"},
	} {
		t.Run(name, func(t *testing.T) {
			e, rt, z, origin, ghLog := zcodeEngine(t)
			c.prep(e, rt, z)
			if err := e.AgentTick(context.Background(), e.Cfg.Providers[0]); err != nil {
				t.Fatal(err)
			}
			last := rt.sets[len(rt.sets)-1]
			if !strings.Contains(last, c.want) || !strings.Contains(last, "tags=autopilot,via-router-failed") {
				t.Fatalf("sets: %v", rt.sets)
			}
			if out, _ := exec.Command("git", "-C", origin, "branch").Output(); strings.Count(string(out), "\n") != 1 {
				t.Fatalf("pushed: %s", out)
			}
			if _, err := os.Stat(ghLog); err == nil {
				t.Fatal("gh was called")
			}
		})
	}
}

// The agent lane gets its own unit and never runs in the common pass.
func TestZcodeUnit(t *testing.T) {
	e, _, z, _, _ := zcodeEngine(t)
	e.routerKick(context.Background())
	u := e.Units.(*fakeUnits)
	if len(u.detached) != 1 || !slices.Equal(u.detached[0], []string{RouterUnit + "-zcode", "router", "tick", "--lane", "zcode"}) {
		t.Fatalf("detached: %v", u.detached)
	}
	if err := e.RouterTick(context.Background()); err != nil || len(z.opts) != 0 {
		t.Fatalf("the common pass ran the agent: %v", err)
	}
	release, err := e.lockLane(e.Cfg.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := e.RouterRunNow(context.Background(), e.Cfg.Providers[0], Task{ID: "T-0021"}); err == nil || !strings.Contains(err.Error(), "a run is active") {
		t.Fatalf("second run: %v", err)
	}
}
