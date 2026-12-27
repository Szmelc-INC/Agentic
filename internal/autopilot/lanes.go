package autopilot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/centrala"
)

// This file is the lane contract of the dashboards: every autopilot (the Claude pool, the WrAPI and
// local lanes, each router-kind lane) as one uniform Lane, plus the switches a human flips on it
// (SwitchLane, SetLaneCap, KillRun). A new lane kind plugs in here and shows up in every UI.

// Keys of the built-in lanes; a router-kind lane is keyed by Router.ID ("router", "router-glm").
const (
	LaneKeyClaude = "claude"
	LaneKeyWrapi  = "wrapi"
	LaneKeyLocal  = "local"
)

const (
	meterTimeout = 3 * time.Second // one router usage reading
	runsTimeout  = 8 * time.Second // one `wrapi agent ps`
	laneLast     = 8               // results kept per lane
	laneLogKeep  = 60              // log lines kept per lane
)

// Lane is one autopilot.
type Lane struct {
	Key      string       `json:"key"`
	Title    string       `json:"title"`
	Provider string       `json:"provider"` // claude, wrapi, ollama, zai, google, router, …
	Model    string       `json:"model"`
	State    string       `json:"state"` // on, off (config), stopped, hold, …; the Claude pool: View.State
	Why      string       `json:"why,omitempty"`
	Guards   []string     `json:"guards"`
	Max      int          `json:"max"`
	Runs     []LaneJob    `json:"runs"`
	Queue    []Queued     `json:"queue"`
	Last     []LaneResult `json:"last"`
	Log      []string     `json:"log"`
}

// Off reports a lane the config leaves out.
func (l Lane) Off() bool { return l.State == "off" }

// LaneJob is one running (or paused) worker.
type LaneJob struct {
	Lane     string   `json:"lane"`
	Provider string   `json:"provider"`
	Task     string   `json:"task"`
	Title    string   `json:"title,omitempty"`
	Run      string   `json:"run"`                // systemd unit, or agent id of the harness
	Identity string   `json:"identity,omitempty"` // who the worker is (Skajnet), when its dir says so
	Model    string   `json:"model"`
	Effort   string   `json:"effort,omitempty"`
	Status   string   `json:"status"`
	Attempt  int      `json:"attempt"`
	Minutes  int      `json:"minutes"`
	Dirs     []string `json:"dirs"` // absolute: worktrees first, then the session's workspace
	LastLog  string   `json:"last_log,omitempty"`
}

// LaneResult is one ended run.
type LaneResult struct {
	Task   string    `json:"task"`
	Title  string    `json:"title,omitempty"`
	Status string    `json:"status"`
	At     time.Time `json:"at"` // of the end; WrAPI and local runs: of the start
	Info   string    `json:"info,omitempty"`
}

// LookLanes is Look plus every lane, from one task listing. It also asks the
// harness for its runs and the router for its meter, each under a short timeout.
func (e *Engine) LookLanes(ctx context.Context, logLines int) (View, []Lane) {
	v, lanes, _, _ := e.LookLanesTasks(ctx, logLines)
	return v, lanes
}

// LookLanesTasks is LookLanes plus the task listing it was built from (and
// that listing's error), so a caller needs no second `sz ls`.
func (e *Engine) LookLanesTasks(ctx context.Context, logLines int) (View, []Lane, []Task, error) {
	v, tasks, err := e.look(ctx, logLines)
	b := &laneBook{e: e, tasks: tasks, byID: map[string]Task{}, log: e.St.Since(v.At.Add(-7 * 24 * time.Hour))}
	for _, t := range tasks {
		b.byID[t.ID] = t
	}
	out := []Lane{b.claude(v), b.wrapi(ctx, v), b.local(ctx, v)}
	return v, append(out, b.routers(ctx, v)...), tasks, err
}

type laneBook struct {
	e     *Engine
	tasks []Task
	byID  map[string]Task
	log   []string // the last week, oldest first
}

func (b *laneBook) title(id string) string { return cmp.Or(b.byID[id].Title, id) }

// event is a log line without its stamp ("" for a broken line).
func event(line string) string {
	if len(line) <= len(time.DateTime) {
		return ""
	}
	return line[len(time.DateTime)+1:]
}

func (b *laneBook) at(line string) time.Time {
	t, _ := time.ParseInLocation(time.DateTime, line[:len(time.DateTime)], b.e.St.Now().Location())
	return t
}

// laneOfEvent is the lane key an event belongs to (LaneKeyClaude when no other lane claims it).
func (c Config) laneOfEvent(ev string) string {
	word, _, _ := strings.Cut(strings.TrimPrefix(ev, "lane: "), " ")
	if word == LaneKeyWrapi || word == LaneKeyLocal {
		return word
	}
	for _, r := range c.Routers() {
		if word == r.ID() {
			return word
		}
	}
	return LaneKeyClaude
}

func (b *laneBook) logOf(key string) []string {
	var out []string
	for i := len(b.log) - 1; i >= 0 && len(out) < laneLogKeep; i-- {
		ev := event(b.log[i])
		if ev != "" && !strings.HasPrefix(ev, "tick ") && b.e.Cfg.laneOfEvent(ev) == key {
			out = append(out, b.log[i])
		}
	}
	slices.Reverse(out)
	return out
}

func fastGuard(n int64, stop int) string { return fmt.Sprintf("fast failures %d/%d", n, stop) }

func (b *laneBook) claude(v View) Lane {
	e, l := b.e, b.e.Cfg.Limits
	pc := func(f float64) string { return fmt.Sprintf("%.4g%%", f*100) }
	ln := Lane{Key: LaneKeyClaude, Title: "Claude", Provider: "claude", Model: cmp.Or(v.Model, e.Cfg.Models.Normal), State: v.State,
		Max: v.Max, Runs: []LaneJob{}, Queue: v.Queue, Log: b.logOf(LaneKeyClaude), Guards: []string{
			fmt.Sprintf("5h spawn stop %s, hold %s, kill %s", pc(l.Spawn5), pc(l.Hold5), pc(l.Kill5)),
			fmt.Sprintf("7d hold %s, kill %s", pc(l.Hold7), pc(l.Kill7)),
			fastGuard(e.St.Int("fastfail", 0), 2)}}
	for _, w := range v.Workers {
		ln.Runs = append(ln.Runs, LaneJob{Lane: ln.Key, Provider: ln.Provider, Task: w.ID, Title: cmp.Or(w.Title, w.ID), Run: w.Unit,
			Model: cmp.Or(e.St.Get("runs/"+w.ID+".model"), b.spawnedModel(w.ID), "?"), Effort: w.Effort, Status: "active",
			Attempt: int(w.Run), Minutes: w.Minutes, Dirs: e.workerDirs(w.ID), LastLog: w.LastLog})
	}
	for i := len(b.log) - 1; i >= 0 && len(ln.Last) < laneLast; i-- {
		rest, ok := strings.CutPrefix(event(b.log[i]), "ended ")
		if !ok {
			continue
		}
		id, info, _ := strings.Cut(rest, " ")
		status := "ended" // a role has no task
		if !IsRole(id) {
			status = cmp.Or(b.byID[id].Status, "gone")
		}
		if strings.Contains(info, "(fast failure") {
			status = "fastfail"
		}
		ln.Last = append(ln.Last, LaneResult{Task: id, Title: b.title(id), Status: status, At: b.at(b.log[i]), Info: info})
	}
	return ln
}

// spawnedModel is the model of the newest `spawn ID model=…` line (workers started before runs/ID.model existed).
func (b *laneBook) spawnedModel(id string) string {
	for i := len(b.log) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(event(b.log[i]), "spawn "+id+" model="); ok {
			m, _, _ := strings.Cut(rest, " ")
			return m
		}
	}
	return ""
}

// workerDirs is where a Claude worker works: its git worktrees (config
// "worktrees"), then the centrala workspace its session runs in.
func (e *Engine) workerDirs(id string) []string {
	out := []string{}
	ms, _ := filepath.Glob(strings.ReplaceAll(e.Cfg.Worktrees, "{ID}", id))
	for _, m := range ms {
		if _, err := os.Stat(filepath.Join(m, ".git")); err == nil { // the parent also holds logs and binaries
			out = append(out, m)
		}
	}
	ws, _ := filepath.Glob(filepath.Join(centrala.DefaultRoot().WSDir(), "*-"+unitOf(id)))
	if len(ws) > 0 {
		out = append(out, slices.Max(ws)) // names start with the date
	}
	return out
}

// dirIdentity names the character a run was given: the identity pack or the onboarding brief in its dir.
func dirIdentity(dir string) string {
	for _, f := range []string{".lane/ONBOARD.md", "SOUL.md", "AGENTS.md"} {
		if b, err := os.ReadFile(filepath.Join(dir, f)); dir != "" && err == nil && strings.Contains(string(b), "Skajnet") {
			return "Skajnet"
		}
	}
	return ""
}

// harnessRuns lists the harness's runs by id, only when a row needs them.
func harnessRuns(ctx context.Context, rows []laneRun, list func(context.Context) ([]WrapiRun, error)) (map[string]WrapiRun, error) {
	if !slices.ContainsFunc(rows, laneRun.open) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, runsTimeout)
	defer cancel()
	rs, err := list(ctx)
	out := map[string]WrapiRun{}
	for _, r := range rs {
		out[r.ID] = r
	}
	return out, err
}

// open reports a run that still holds its task.
func (r laneRun) open() bool { return r.Status == "active" || r.Status == "paused" }

func (b *laneBook) job(ln Lane, r laneRun, x WrapiRun) LaneJob {
	j := LaneJob{Lane: ln.Key, Provider: ln.Provider, Task: r.Task, Title: b.title(r.Task), Run: r.Run, Identity: dirIdentity(r.Dir),
		Model: ln.Model, Status: r.Status, Attempt: r.Attempt, Minutes: int(b.e.St.Now().Unix()-r.Started) / 60, Dirs: []string{}}
	if r.Dir != "" {
		j.Dirs = append(j.Dirs, r.Dir)
	}
	if r.Status == "active" && x.Status != "" {
		j.Status = x.Status
	}
	if x.Step > 0 {
		j.LastLog = fmt.Sprintf("step %d", x.Step)
	}
	return j
}

func (b *laneBook) results(rows []laneRun) []LaneResult {
	out := []LaneResult{}
	for i := len(rows) - 1; i >= 0 && len(out) < laneLast; i-- {
		if r := rows[i]; !r.open() {
			out = append(out, LaneResult{Task: r.Task, Title: b.title(r.Task), Status: r.Status, At: time.Unix(r.Started, 0),
				Info: strings.TrimSpace(fmt.Sprintf("try %d on %s  %s", r.Attempt, r.Driver, r.Dir))})
		}
	}
	return out
}

func laneState(enabled, backend, stopped bool) (string, string) {
	switch {
	case !enabled:
		return "off", "not enabled in autopilot.json"
	case !backend:
		return "off", "no backend"
	case stopped:
		return "stopped", ""
	}
	return "on", ""
}

func (b *laneBook) wrapi(ctx context.Context, v View) Lane {
	e, c := b.e, b.e.Cfg.Wrapi
	ln := Lane{Key: LaneKeyWrapi, Title: "WrAPI", Provider: "wrapi", Model: c.Driver, Max: e.LaneMax(), Runs: []LaneJob{}, Queue: []Queued{},
		Log: b.logOf(LaneKeyWrapi), Guards: []string{"one run per driver", fmt.Sprintf("min score %.4g", c.MinScore),
			fmt.Sprintf("%d attempts, then Claude", c.Attempts), "timeout " + c.Timeout, fastGuard(e.St.Int("wrapi/fastfail", 0), laneFastStop)}}
	ln.State, ln.Why = laneState(c.Enabled, e.Wrapi != nil, e.St.Has("wrapi/stopped"))
	rows := e.laneRuns()
	ln.Last = b.results(rows)
	if v.Lane != nil {
		ln.Queue = v.Lane.Queue
	}
	if ln.Off() {
		return ln
	}
	runs, err := harnessRuns(ctx, rows, e.Wrapi.Runs)
	if err != nil {
		ln.Why = "wrapi agent ps: " + err.Error()
	}
	for _, r := range rows {
		if r.open() {
			j := b.job(ln, r, runs[r.Run])
			j.Model = r.driverOf(runs[r.Run])
			ln.Runs = append(ln.Runs, j)
		}
	}
	return ln
}

func (b *laneBook) local(ctx context.Context, v View) Lane {
	e, c := b.e, b.e.Cfg.Local
	ln := Lane{Key: LaneKeyLocal, Title: "Local", Provider: "ollama", Model: c.Model, Max: e.LocalMax(), Runs: []LaneJob{}, Queue: []Queued{},
		Log: b.logOf(LaneKeyLocal), Guards: []string{"GPU quiet gate", "one run at a time", "stall " + c.Stall, "resume after " + c.ResumeAfter,
			fmt.Sprintf("%d attempts, then Claude", c.Attempts), fastGuard(e.St.Int("local/fastfail", 0), laneFastStop)}}
	ln.State, ln.Why = laneState(c.Enabled, e.Local != nil, e.St.Has("local/stopped"))
	rows := e.runsAt("local")
	ln.Last = b.results(rows)
	if v.Local != nil {
		ln.Queue = v.Local.Queue
		if g := v.Local.Gate; ln.State == "on" && !g.Open {
			ln.State, ln.Why = "hold", "GPU gate closed: "+g.Reason
		}
	}
	if ln.Off() {
		return ln
	}
	runs, err := harnessRuns(ctx, rows, e.Local.Runs)
	if err != nil {
		ln.Why = "wrapi agent ps: " + err.Error()
	}
	for _, r := range rows {
		if r.open() {
			ln.Runs = append(ln.Runs, b.job(ln, r, runs[r.Run]))
		}
	}
	return ln
}

type meter struct {
	u   RouterUsage
	err error
}

func (b *laneBook) routers(ctx context.Context, v View) []Lane {
	e := b.e
	meters := map[string]meter{} // one reading per router URL
	read := func(r Router) meter {
		key := r.URL
		if r.Kind != "" {
			key = r.ID()
		}
		m, ok := meters[key]
		if !ok {
			ctx, cancel := context.WithTimeout(ctx, meterTimeout)
			defer cancel()
			m.u, m.err = e.RouterMeter(ctx, r)
			meters[key] = m
		}
		return m
	}
	var out []Lane
	for _, r := range e.Cfg.Routers() {
		ln := Lane{Key: r.ID(), Title: cmp.Or(routerTitles[r.Name], r.Name), Provider: cmp.Or(r.Provider, "router"), Model: r.Model, Max: r.Max,
			Runs: []LaneJob{}, Queue: []Queued{}, Last: []LaneResult{}, Log: b.logOf(r.ID())}
		ln.State, ln.Why = laneState(r.Enabled, e.Router != nil, e.St.Has(r.key("stopped")))
		if !ln.Off() {
			m := read(r)
			if verdict, why := e.routerVerdict(r, m.u, m.err); ln.State == "on" && verdict != "ok" {
				ln.State, ln.Why = "hold", why
			}
			ln.Guards = append(ln.Guards, fmt.Sprintf("hold %.4g%%, kill %.4g%% of the provider's limits", r.Hold*100, r.Kill*100))
			if row, ok := m.u.Row(r.Provider); ok && m.err == nil {
				today := fmt.Sprintf("today %d", row.Today.Requests)
				if r.MaxDaily > 0 {
					today += fmt.Sprintf("/%d", r.MaxDaily)
				}
				ln.Guards = append(ln.Guards, fmt.Sprintf("%s requests, %d errors, used %.0f%%", today, row.Today.Errors, row.Used()*100))
			}
			ln.Guards = append(ln.Guards, "timeout "+r.Timeout)
		}
		for _, t := range b.tasks { // runs are synchronous in the tick: the claim is the only trace
			if t.Kind == "task" && t.Status == "doing" && t.Assignee == r.Assignee {
				j := LaneJob{Lane: ln.Key, Provider: ln.Provider, Task: t.ID, Title: t.Title, Run: ln.Key, Model: r.Model, Status: "active",
					Attempt: 1, Dirs: []string{filepath.Join(r.OutDir, t.ID)}}
				if at, err := time.ParseInLocation("2006-01-02 15:04", t.Updated, v.At.Location()); err == nil {
					j.Minutes = max(0, int(v.At.Sub(at).Minutes()))
				}
				ln.Runs = append(ln.Runs, j)
			}
		}
		if r.Enabled {
			for _, it := range e.Cfg.rank(b.tasks, e.St.scores(), false, r.lane()) {
				ln.Queue = append(ln.Queue, Queued{Item: it})
			}
		}
		for i := len(b.log) - 1; i >= 0 && len(ln.Last) < laneLast; i-- {
			f := strings.SplitN(event(b.log[i]), " ", 4) // "<lane> done ID via M → path", "<lane> failed ID: why"
			if len(f) < 4 || f[0] != ln.Key || (f[1] != "done" && f[1] != "failed") {
				continue
			}
			id := strings.TrimSuffix(f[2], ":")
			ln.Last = append(ln.Last, LaneResult{Task: id, Title: b.title(id), Status: f[1], At: b.at(b.log[i]), Info: f[3]})
		}
		out = append(out, ln)
	}
	return out
}

// routerTitles are tab names that are not just the lane's name.
var routerTitles = map[string]string{"": "Router", "glm": "GLM", "zai": "GLM", "gemini": "Gemini", "zcode": "ZCode", "wrapi": "WrAPI chat", "ollama-cloud": "Ollama cloud", "codex": "Codex", "groq": "Groq", "openrouter": "OpenRouter"}

// errLane is for a key no lane has.
func errLane(key string) error { return fmt.Errorf("no lane %q", key) }

func (c Config) routerByID(key string) (Router, bool) {
	for _, r := range c.Routers() {
		if r.ID() == key {
			return r, true
		}
	}
	return Router{}, false
}

// SwitchLane lets a lane start runs, or stops that; running workers finish.
func (e *Engine) SwitchLane(ctx context.Context, key string, on bool) error {
	switch key {
	case LaneKeyClaude:
		if on {
			return e.Resume(ctx)
		}
		return e.Pause()
	case LaneKeyWrapi:
		return e.SetLane(on)
	case LaneKeyLocal:
		return e.LocalToggle(ctx, on)
	}
	r, ok := e.Cfg.routerByID(key)
	if !ok {
		return errLane(key)
	}
	e.St.Log("%s lane %s by %s", r.ID(), map[bool]string{true: "on", false: "stopped"}[on], who())
	return e.SetRouter(r, on)
}

// SetLaneCap sets how many runs a lane may have at once (router lanes: config only).
func (e *Engine) SetLaneCap(key string, n int) error {
	switch key {
	case LaneKeyClaude:
		return e.SetMax(n)
	case LaneKeyWrapi:
		return e.SetLaneMax(n)
	case LaneKeyLocal:
		return e.SetLocalMax(n)
	}
	return fmt.Errorf("lane %q has no live cap", key)
}

// KillRun stops one run for good. A Claude worker's task stays claimed and its next run resumes it (see
// Ended); a WrAPI or local run ends as "killed": no rating, no failure, no attempt used, and its task
// goes back to the queue. run guards against a kill that lands on the task's next run.
func (e *Engine) KillRun(ctx context.Context, key, task, run string) error {
	switch key {
	case LaneKeyClaude:
		return e.StopWorker(ctx, task)
	case LaneKeyWrapi:
		if e.Wrapi == nil {
			return errors.New("wrapi lane disabled")
		}
		return e.killLaneRun(ctx, key, run, e.Wrapi.Runs, e.Wrapi.Stop, e.owned)
	case LaneKeyLocal:
		if e.Local == nil {
			return errors.New("local lane disabled")
		}
		return e.killLaneRun(ctx, key, run, e.Local.Runs, e.Local.Stop, e.localOwned)
	}
	return fmt.Errorf("lane %q: a run is one request inside the tick, it can't be killed (stop the lane instead)", key)
}

func (e *Engine) killLaneRun(ctx context.Context, lane, run string, list func(context.Context) ([]WrapiRun, error),
	stop func(context.Context, string) error, owned func(Task) bool) error {
	release, _, err := e.St.lock(lane+"/lock", true) // the tick books runs under it
	if err != nil {
		return err
	}
	defer release()
	rows := e.runsAt(lane)
	i := slices.IndexFunc(rows, func(r laneRun) bool { return r.Run == run && r.open() })
	if i < 0 {
		return fmt.Errorf("%s is not running any more", run)
	}
	r := rows[i]
	// The harness knows better than the row: an active run may have finished, a paused one may run again.
	runs, _ := harnessRuns(ctx, rows, list)
	switch x := runs[run]; x.Status {
	case "done":
		return fmt.Errorf("%s has finished already: the lane books the result on its next tick (a stopped lane: once started)", run)
	case "stopped", "failed", "interrupted": // nothing runs, only the row would retry or resume it
	default: // running, queued, or unknown
		if err := stop(ctx, run); err != nil {
			return err
		}
	}
	rows[i].Status = "killed"
	if err := e.saveRunsAt(lane, rows); err != nil {
		return err
	}
	if lane == LaneKeyLocal {
		e.localForget(run)
		progress(r.Dir, "run %s killed by %s", run, who())
	}
	e.St.Log("%s killed %s run=%s by %s", lane, r.Task, run, who())
	if IsRole(r.Task) {
		return nil
	}
	tasks, err := e.Tasks.List(ctx)
	if err != nil {
		return fmt.Errorf("killed, but the task list failed (the next tick releases %s): %w", r.Task, err)
	}
	if j := slices.IndexFunc(tasks, func(t Task) bool { return t.ID == r.Task }); j >= 0 && owned(tasks[j]) {
		return e.Tasks.Set(ctx, r.Task, []string{"status=todo", "assignee="}, fmt.Sprintf("%s %s killed by %s → back to the queue", lane, run, who()))
	}
	return nil
}
