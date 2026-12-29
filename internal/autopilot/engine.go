package autopilot

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/gpugate"
	"github.com/Szmelc-INC/Agentic/internal/gpulease"
)

// Engine makes the scheduling decisions; all effects go through the contracts.
type Engine struct {
	Cfg    Config
	St     State
	Tasks  TaskSource
	Budget Budget
	Units  Units
	Notify Notifier
	Wrapi  WrapiAgents                               // the WrAPI lane; nil = off
	Local  LocalAgents                               // the local lane; nil = off
	Router RouterAPI                                 // the router lane; nil = off
	Zcode  ZcodeAPI                                  // agent runs of zcode-kind lanes; nil = the lanes hold
	Gate   func(context.Context) gpugate.State       // the GPU quiet gate; nil = closed
	Loaded func(context.Context) ([]GPUModel, error) // models ollama holds on the GPU; nil = the lane yields to leases only
	Leases func() []gpulease.Entry                   // who uses or waits for the GPU; nil = nobody
	Env    func(string) string                       // AP_MODE and AP_MAX beat the state files
	Facts  func(time.Time) PaceFacts                 // measured ratio and promo for limits.auto_pace; nil = off
}

func (e *Engine) getenv(k string) string {
	if e.Env == nil {
		return ""
	}
	return e.Env(k)
}

// Mode is the configured mode: $AP_MODE, state file, config.
func (e *Engine) Mode() string {
	for _, m := range []string{e.getenv("AP_MODE"), e.St.Get("mode")} {
		if ValidMode(m) {
			return m
		}
	}
	return e.Cfg.Mode
}

// MaxWorkers is the worker cap: $AP_MAX, state file, config.
func (e *Engine) MaxWorkers() int {
	var n int
	if _, err := fmt.Sscanf(e.getenv("AP_MAX"), "%d", &n); err == nil && n >= 0 {
		return n
	}
	return int(e.St.Int("max", int64(e.Cfg.MaxWorkers)))
}

// notify tells the human. A chat outage must not stop the scheduler, but it
// must not go unnoticed either: failures land in the log.
func (e *Engine) notify(ctx context.Context, level, title string, fields ...string) {
	if err := e.Notify.Notify(ctx, level, title, fields...); err != nil {
		e.St.Log("notify FAILED (%s): %v", title, err)
	}
}

func unitOf(id string) string { return "ap-" + strings.ToLower(id) }

// idOf is the inverse of unitOf for a full unit name.
func idOf(unit string) string {
	id := strings.TrimSuffix(strings.TrimPrefix(unit, "ap-"), ".service")
	if IsRole(id) {
		return id
	}
	return strings.ToUpper(id)
}

func (e *Engine) alive(ctx context.Context, id string) bool {
	return e.Units.Active(ctx, unitOf(id)+".service")
}

// tricklePhase: past the spawn stop, every regular worker gone, not switched off.
func (e *Engine) tricklePhase(p plan.Result, running []string) bool {
	return p.U5 >= e.Cfg.Limits.Spawn5 && !e.St.Has("trickle-off") &&
		!slices.ContainsFunc(running, func(u string) bool { return idOf(u) != RoleTrickle })
}

// expireTrickleOff ends `trickle off` at the 5h reset, hold or not. The first
// tick with a live plan stamps the file with the reset time of its window, so
// that low usage alone does not undo a switch made early in a window.
func (e *Engine) expireTrickleOff(p plan.Result) {
	if !e.St.Has("trickle-off") {
		return
	}
	now := e.St.Now().Unix()
	if reset := e.St.Int("trickle-off", 0); reset > 0 {
		if now >= reset {
			_ = e.St.Remove("trickle-off")
			e.St.Log("trickle on again (5h reset)")
		}
		return
	}
	if notOpen := p.U5 <= 0 && p.M5 >= 299; !notOpen && strings.HasPrefix(p.Src, "live") {
		_ = e.St.Put("trickle-off", now+int64(p.M5)*60)
	}
}

// guard enforces the hold and kill limits; true = workers may spawn.
func (e *Engine) guard(ctx context.Context, p plan.Result, running []string) bool {
	e.expireTrickleOff(p)
	l := e.Cfg.Limits
	hold5, kill5 := l.Hold5, l.Kill5
	trickle := e.tricklePhase(p, running)
	if trickle {
		hold5, kill5 = l.TrickleHold5, l.TrickleKill5
	}
	u5, u7 := num(p.U5), num(p.U7)
	held := e.St.Has("hold")
	switch {
	case p.U5 >= kill5 || p.U7 >= l.Kill7:
		_ = e.St.Touch("hold")
		if len(running) > 0 {
			e.St.Log("KILL u5=%s u7=%s: stopping %d workers", u5, u7, len(running))
			if err := e.Units.Stop(ctx, running...); err != nil {
				e.St.Log("KILL failed: %v", err)
			}
		}
		return false
	case p.U5 >= hold5 || p.U7 >= l.Hold7:
		if !held {
			_ = e.St.Touch("hold")
			e.St.Log("HOLD u5=%s u7=%s: workers checkpoint and exit", u5, u7)
		}
		return false
	case !held:
		return true
	case trickle:
		_ = e.St.Remove("hold")
		e.St.Log("TRICKLE u5=%s: regular workers gone, hold lifted", u5)
		return true
	case p.U5 >= l.ResumeBelow5:
		return false // still the same 5h window: wait for the reset
	}
	_ = e.St.Remove("hold", "trickle-off")
	e.St.Log("RESUME u5=%s u7=%s (5h reset)", u5, u7)
	e.notify(ctx, "run", "autopilot resumed after 5h reset", "u7|"+u7)
	return true
}

// rankGate runs the ranker first in every new 5h window and keeps the other
// workers waiting until it ended (at most rank_wait_min); true = go on.
func (e *Engine) rankGate(ctx context.Context, p plan.Result) bool {
	now := e.St.Now()
	started := func(def int64) time.Duration {
		return now.Sub(time.Unix(e.St.Int("runs/ranker.start", def), 0))
	}
	if e.alive(ctx, RoleRanker) {
		if started(now.Unix()) < time.Duration(e.Cfg.Limits.RankWaitMin)*time.Minute {
			e.St.Log("rank gate: ranker running, workers wait")
			return false
		}
		return true
	}
	const none = 0 // the 5h window opens with the first request
	reset := now.Unix() + int64(p.M5)*60
	if p.U5 <= 0 && p.M5 >= 299 {
		reset = none
	}
	last := e.St.Int("rank.for", 0)
	if e.St.Get("rank.for") == "pending" { // it ran before its window opened: adopt that window
		if reset != none {
			_ = e.St.Put("rank.for", reset)
			return true
		}
		if started(0) < 20*time.Minute {
			return true
		}
	} else if d := reset - last; reset != none && last != 0 && max(d, -d) <= 1800 {
		return true // already ranked
	}
	if p.U5 >= e.Cfg.Limits.Spawn5 {
		return true // window mostly used: rank after the next reset
	}
	label := "not started"
	if reset == none {
		_ = e.St.Put("rank.for", "pending")
	} else {
		_ = e.St.Put("rank.for", reset)
		label = time.Unix(reset, 0).Format("15:04")
	}
	e.St.Log("rank gate: new 5h window (reset %s) → ranker first", label)
	e.spawnRole(ctx, RoleRanker)
	return false
}

// spawnRole starts the curator or the ranker (configured mode, not the live one).
// lookback (optional) is the review window for the prompt.
func (e *Engine) spawnRole(ctx context.Context, role string, lookback ...string) bool {
	mode, effort, model := e.Mode(), "medium", e.Cfg.Models.High
	if mode == "ECO" {
		effort = "low"
	}
	if role == RoleRanker || mode == "ECO" {
		model = e.Cfg.Models.Normal
	}
	d := PromptData{Mode: mode, Model: model, Effort: effort}
	if len(lookback) > 0 {
		d.Lookback = lookback[0]
	}
	return e.spawn(ctx, role, role, d)
}

func (e *Engine) spawn(ctx context.Context, id, prompt string, d PromptData) bool {
	d.ID = id
	text, err := e.Cfg.Prompt(prompt, d)
	if err == nil {
		err = e.Units.Spawn(ctx, Job{ID: id, Unit: unitOf(id), Slug: unitOf(id), Model: d.Model, Effort: d.Effort, Prompt: text})
	}
	if err != nil {
		e.St.Log("spawn FAILED %s: %v", id, err)
		return false
	}
	_ = e.St.Put("runs/"+id+".start", e.St.Now().Unix())
	_ = e.St.Put("runs/"+id+".eff", d.Effort)
	_ = e.St.Put("runs/"+id+".model", d.Model)
	e.St.Log("spawn %s model=%s effort=%s", id, d.Model, d.Effort)
	return true
}

// waiting reports whether a task is parked on a job unit that still runs.
func (e *Engine) waiting(ctx context.Context, id string) bool {
	f := "runs/" + id + ".wait"
	u := e.St.Get(f)
	if u == "" {
		return false
	}
	if e.Units.Active(ctx, u) {
		return true
	}
	_ = e.St.Remove(f)
	e.St.Log("job %s of %s finished → resumable", u, id)
	return false
}

func (e *Engine) plan(ctx context.Context, fresh bool) (plan.Result, error) {
	p, err := e.Budget.Plan(ctx, fresh)
	if err != nil && fresh {
		p, err = e.Budget.Plan(ctx, false)
	}
	return p, err
}

// fit checks a run against the 5h window: base (used share plus what the other
// workers are expected to add) and its own cost must stay within Land5. A run
// that does not fit drops to NORMAL/medium, which the spawn stop alone limits;
// a task escalated above medium is not downgraded but waits (ok = false).
func (c Config) fit(base float64, mode, effort string, escalated bool) (string, string, bool) {
	l := c.Limits
	if effort == "low" || effort == "medium" || base+l.RunCost5.of(effort) <= l.Land5 {
		return mode, effort, true
	}
	if escalated {
		return mode, effort, false
	}
	return "NORMAL", "medium", true
}

// Tick is one scheduling pass. A tick that is already running makes this one
// a no-op.
func (e *Engine) Tick(ctx context.Context) error {
	if err := e.St.Init(); err != nil {
		return err
	}
	release, ok, err := e.St.lock("lock", false)
	if err != nil || !ok {
		return err
	}
	defer release()
	now := e.St.Now()
	if until := e.St.Int("until", 0); until > 0 && now.Unix() >= until {
		e.St.Log("until reached → disabling timer")
		err := e.Units.Disable(ctx)
		e.notify(ctx, "ok", "autopilot off: 7d window done", "log|"+e.St.LogPath())
		return err
	}
	if e.St.Has("stopped") {
		return nil
	}
	e.routerKick(ctx) // first: whatever the Claude part below returns, the router lanes go on
	return e.tick(ctx, now)
}

// tick is the part of Tick under its lock: the WrAPI and local lanes, then
// the Claude workers.
func (e *Engine) tick(ctx context.Context, now time.Time) error {
	var err error
	// The lanes first: the Claude budget below (plan, guard, ranker gate, drain) does not limit them.
	// The router lanes are not here: they run synchronously, so they get their own unit (routerKick).
	var tasks []Task
	listed := false
	if wl := e.laneOn() && !e.St.Has("wrapi/stopped"); wl || e.localOn() {
		listed = true
		if tasks, err = e.listTasks(ctx); err == nil {
			if wl {
				e.laneTick(ctx, tasks)
				tasks, err = e.Tasks.List(ctx)
			}
			if err == nil && e.localOn() {
				e.localTick(ctx, tasks)
				tasks, err = e.Tasks.List(ctx)
			}
		}
	}
	p, perr := e.plan(ctx, true)
	if perr != nil {
		e.St.Log("plan failed")
		return nil // the next tick tries again
	}
	if !listed {
		tasks, err = e.listTasks(ctx)
	}
	agents := p.Agents
	if !strings.HasPrefix(p.Src, "live") {
		agents = min(agents, 1)
	}
	running := e.Units.Running(ctx)
	e.Regulate(ctx, p, len(running), false) // may change the cap and mode read below
	if !e.guard(ctx, p, running) || !e.rankGate(ctx, p) {
		return nil
	}
	mode, live := e.Mode(), e.Cfg.liveMode(e.Mode(), p)
	head := fmt.Sprintf("mode=%s→%s budget=%s", mode, live, p.Tier)
	usage := fmt.Sprintf("u5=%s u7=%s running=%d", num(p.U5), num(p.U7), len(running))
	stamp := now.Format(time.DateTime)
	effort := effortFor(live, p.Tier)

	if p.U5 < e.Cfg.Limits.Spawn5 { // a new 5h window (the hold that RESUME clears may never have been set)
		e.clearTrickleCool()
	}
	if p.U5 >= e.Cfg.Limits.Spawn5 { // no regular spawns; trickle once they are all gone
		phase := "drain"
		if e.tricklePhase(p, running) {
			phase = "trickle"
		}
		cool := e.trickleCool(now)
		if phase == "trickle" && !cool.IsZero() {
			phase = "trickle, cooldown until " + cool.Format("15:04")
		}
		_ = e.St.Put("last-tick", fmt.Sprintf("%s %s %s phase=%s", stamp, head, usage, phase))
		if phase == "trickle" && len(running) == 0 && err == nil {
			e.trickle(ctx, p, live, effort, tasks)
		}
		return nil
	}

	// Daily review: its own slot, so a full pool can't starve it; the guard above still applies.
	// On the WrAPI lane (wrapi_lane.roles) it runs there; here only when the lane is off, paused or failed it.
	if every := time.Duration(e.Cfg.Limits.ReviewEveryS) * time.Second; every > 0 && err == nil && !e.reviewOnLane() &&
		!e.alive(ctx, RoleReview) && now.Sub(e.St.ModTime("review.last")) > every {
		_ = e.St.Touch("review.last")
		if e.spawnRole(ctx, RoleReview, e.recordReview(now, "review started")) {
			_ = e.St.Remove("wrapi/review.claude")
		}
	}
	slots := min(agents, e.MaxWorkers()) - len(running)
	line := fmt.Sprintf("%s agents=%d %s slots=%d", head, agents, usage, slots)
	_ = e.St.Put("last-tick", stamp+" "+line)
	if slots <= 0 || err != nil {
		return nil
	}
	e.St.Log("tick %s", line)
	base, deferred := p.U5, false
	for _, u := range running { // on average half of a running worker's cost is still to come
		base += e.Cfg.Limits.RunCost5.of(e.St.Get("runs/"+idOf(u)+".eff")) / 2
	}
	for _, t := range e.Cfg.Rank(tasks, e.St.scores(), false) {
		if slots <= 0 {
			break
		}
		if e.alive(ctx, t.ID) || e.waiting(ctx, t.ID) {
			continue
		}
		if e.St.Int("runs/"+t.ID, 0) >= int64(e.Cfg.Limits.MaxAttempts) {
			_ = e.Tasks.Set(ctx, t.ID, []string{"status=blocked"},
				fmt.Sprintf("autopilot: %d runs without finishing, needs a look", e.Cfg.Limits.MaxAttempts))
			continue
		}
		eff, m := effort, live
		if slices.Contains(t.Tags, TagVerify) && !slices.Contains(t.Tags, TagVerifyDiff) {
			eff, m = "low", "ECO" // checking a WrAPI result that is not a diff: keep it cheap
		}
		o := e.St.Get("runs/" + t.ID + ".effort")
		if o != "" {
			eff = o // escalation wins
		}
		m2, eff2, ok := e.Cfg.fit(base, m, eff, o != "")
		if !ok {
			e.St.Log("defer %s: a %s run does not fit in this 5h window (u5=%s)", t.ID, eff, num(p.U5))
			deferred = true
			continue
		}
		if eff2 != eff {
			e.St.Log("%s: %s → %s, a %s run would pass %s of the 5h window", t.ID, eff, eff2, eff, num(e.Cfg.Limits.Land5))
		}
		m, eff = m2, eff2
		_ = e.Tasks.Set(ctx, t.ID, []string{"status=doing", "assignee=" + e.Cfg.Assignee},
			fmt.Sprintf("autopilot claim (%s/%s)", m, eff))
		e.spawn(ctx, t.ID, "worker", PromptData{Mode: m, Model: e.Cfg.modelFor(m, eff), Effort: eff})
		base += e.Cfg.Limits.RunCost5.of(eff)
		slots--
	}
	// Free slots left = nothing spawnable → let the curator fill the queue (not when tasks only wait for the reset).
	every := time.Duration(e.Cfg.Limits.CuratorEveryS) * time.Second
	if slots > 0 && !deferred && !e.alive(ctx, RoleCurator) && now.Sub(e.St.ModTime("curator.last")) > every {
		_ = e.St.Touch("curator.last")
		e.spawnRole(ctx, RoleCurator)
	}
	return nil
}

// listTasks lists the tasks after moving the answered blocked ones back to todo.
func (e *Engine) listTasks(ctx context.Context) ([]Task, error) {
	tasks, err := e.Tasks.List(ctx)
	if err != nil {
		e.St.Log("task list failed: %v", err) // the guard must still run
	}
	if e.unblockAnswered(ctx, tasks) {
		tasks, err = e.Tasks.List(ctx)
	}
	return tasks, err
}

func (e *Engine) unblockAnswered(ctx context.Context, tasks []Task) bool {
	changed := false
	for _, u := range e.Cfg.answered(tasks) {
		qs := strings.Join(u.questions, " ")
		if e.Tasks.Set(ctx, u.id, []string{"status=todo", "deps=" + strings.Join(u.deps, ",")},
			"autopilot: unblocked, "+qs+" answered (read the answer first: sz show)") == nil {
			e.St.Log("unblock %s (%s answered)", u.id, qs)
			changed = true
		}
	}
	return changed
}

// trickle starts one worker that finishes one small item of the queue.
func (e *Engine) trickle(ctx context.Context, p plan.Result, mode, effort string, tasks []Task) {
	ready := map[string]bool{}
	for _, t := range e.Cfg.Rank(tasks, e.St.scores(), false) {
		ready[t.ID] = !e.waiting(ctx, t.ID)
	}
	var lines, ids []string
	for _, t := range tasks {
		if ready[t.ID] && len(lines) < 25 {
			lines = append(lines, fmt.Sprintf("%s · %s · %s", t.ID, t.Prio, t.Title))
			ids = append(ids, t.ID)
		}
	}
	if len(lines) == 0 {
		e.St.Log("trickle: queue empty")
		return
	}
	e.St.Log("trickle u5=%s mode=%s → one atomic item", num(p.U5), mode)
	_ = e.St.Put("runs/trickle.queue", strings.Join(ids, " "))
	e.spawn(ctx, RoleTrickle, RoleTrickle, PromptData{Mode: mode, Model: e.Cfg.modelFor(mode, effort), Effort: effort,
		U5: num(p.U5), Queue: strings.Join(lines, "\n")})
}

const (
	trickleIdle = 2 * time.Minute  // a trickle run shorter than this that finished no item found nothing to do
	trickleCool = 15 * time.Minute // pause after the first such run; doubles with each further one
)

// trickleCool is the end of the running trickle cooldown (zero = none).
func (e *Engine) trickleCool(now time.Time) time.Time {
	if t := time.Unix(e.St.Int("trickle.cool", 0), 0); t.After(now) {
		return t
	}
	return time.Time{}
}

func (e *Engine) clearTrickleCool() {
	if e.St.Has("trickle.cool") || e.St.Has("trickle.idle") {
		_ = e.St.Remove("trickle.cool", "trickle.idle")
	}
}

// trickleEnded starts or doubles the cooldown after a run of length d that
// did nothing; a run that worked clears it. Without it Ended's kick would
// respawn the next idle run within a second.
func (e *Engine) trickleEnded(ctx context.Context, d time.Duration) {
	if d >= trickleIdle || e.trickleFinished(ctx) {
		e.clearTrickleCool()
		return
	}
	n := e.St.Int("trickle.idle", 0) + 1
	pause := trickleCool << min(n-1, 5) // 15 min … 8 h: longer than any 5h window
	until := e.St.Now().Add(pause)
	_ = e.St.Put("trickle.idle", n)
	_ = e.St.Put("trickle.cool", until.Unix())
	e.St.Log("trickle ended after %ds without a finished item (%d in a row) → cooldown %d min, until %s",
		int(d.Seconds()), n, int(pause.Minutes()), until.Format("15:04"))
}

// trickleFinished reports whether an item offered to the newest trickle run
// is closed now.
func (e *Engine) trickleFinished(ctx context.Context) bool {
	offered := strings.Fields(e.St.Get("runs/trickle.queue"))
	tasks, err := e.Tasks.List(ctx)
	return err == nil && slices.ContainsFunc(tasks, func(t Task) bool {
		return slices.Contains(offered, t.ID) && (t.Status == "done" || t.Status == "blocked" || t.Status == "dropped")
	})
}

// Ended records the end of a worker run (systemd ExecStopPost). Two runs in a
// row that fail within 5 minutes stop the autopilot; a run during a budget
// hold does not count as an attempt, and a short run that left its task done
// or blocked is a result, not a failure, whatever its exit status.
func (e *Engine) Ended(ctx context.Context, id, result string) error {
	if err := e.St.Init(); err != nil {
		return err
	}
	now := e.St.Now().Unix()
	d := now - e.St.Int("runs/"+id+".start", now)
	fast := d < 300 && result != "" && result != "success"
	if fast && !IsRole(id) {
		if st := e.taskStatus(ctx, id); st == "done" || st == "blocked" || st == "dropped" {
			e.St.Log("short run %s (%ds, %s) left the task %s: not a failure", id, d, result, st)
			fast = false
		}
	}
	if id == RoleTrickle && !e.St.Has("hold") {
		e.trickleEnded(ctx, time.Duration(d)*time.Second)
	}
	switch {
	case e.St.Has("hold"):
		e.St.Log("ended %s after %d min (budget hold, not counted)", id, d/60)
		return nil
	case fast:
		n := e.St.Int("fastfail", 0) + 1
		_ = e.St.Put("fastfail", n)
		e.St.Log("ended %s after %ds (fast failure %d)", id, d, n)
		if n >= 2 {
			_ = e.St.Touch("stopped")
			e.St.Log("2 fast failures → stopped")
			e.notify(ctx, "fail", "autopilot stopped: workers die in <5 min", "last|"+id, "logs|journalctl --user -u 'ap-*'")
			return nil
		}
	default:
		_ = e.St.Put("fastfail", 0)
		_ = e.St.Put("runs/"+id, e.St.Int("runs/"+id, 0)+1)
		e.St.Log("ended %s after %d min", id, d/60)
	}
	return e.Units.Kick(ctx)
}

// taskStatus is the status of task id ("" when unknown).
func (e *Engine) taskStatus(ctx context.Context, id string) string {
	tasks, err := e.Tasks.List(ctx)
	if err != nil {
		return ""
	}
	for _, t := range tasks {
		if t.ID == id {
			return t.Status
		}
	}
	return ""
}
