package autopilot

// The local lane: queue tasks tagged with one of local_lane.tags run on one
// local model (local_lane.model, served by the one wrapi driver
// local_lane.driver) while the GPU quiet gate is open (see
// internal/gpugate). It keeps itself busy whenever the gate is open and
// tasks wait: one run at a time (one GPU), its own cap, outside the Claude
// budget.
//
// Gate closed (a Steam game runs, notifications paused, override off): no
// new runs; running ones are stopped resumably (status paused) and resumed
// when it opens. The gate's watcher calls LocalSync at once; every tick
// does the same as a backstop.
//
// Isolation is the WrAPI lane's: a fresh dir or worktree (branch
// local/<ID>-<attempt> from origin/main), no network for commands, never a
// push, merge, tag or done; a finished run goes back to Claude tagged
// `verify`. The lane may take private tasks: then the run gets no helpers
// (--depth 0), so nothing of it leaves the machine. Retries stay on the same
// driver (never a web site); after `attempts` runs Claude takes the task.
//
// One model at a time: another program's model in use on the GPU closes the
// gate for the lane too (local_lane.yield, see local_yield.go).
//
// Self-heal (Sernik toggles DND, games and the lane often): pauses happen at
// once, resumes and new starts only after the gate stayed open resume_after
// (a flap churns nothing); resume keeps the run's context, never a restart. A
// run that ended or was stopped outside the lane is never paused or resumed:
// reconcile books it (done, or failed → retry). A resume that never gets the
// run running again is retried resume_tries times, then the run fails. Stall
// watchdog: `stall` of open-gate time without new agent lines in progress.md
// (the lane's own lines and the harness step count do not count: a looping
// model steps without progress) → stop, fail, notify, retry or hand to Claude.
//
// Every run dir has progress.md, append-only: the brief makes the agent add
// one paragraph per step, and the lane adds one per lifecycle event (start,
// pause, resume, end).
//
// State, under <state_dir>/local/: runs.tsv (as the WrAPI lane's; status
// active paused done failed fastfail handed dropped), max, stopped, fastfail,
// open-since (first pass that saw the gate open), and per run: resumed.<run>
// (when last resumed), resumes.<run> (resumes not yet seen running), paused.<run> (when the lane paused it),
// foreign (the other model seen last, its expiry, when that last moved),
// seen/check/idle.<run> (stall clock: agent progress size, last look, open s).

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

	"github.com/Szmelc-INC/Agentic/internal/gpugate"
)

// TagLocalDone marks a task the local lane did (the daily review spot-checks these).
const TagLocalDone = "via-local-done"

const localResumeGrace = 180 // s: a resumed run may still look stopped this long

// localStopGrace: `wrapi agent stop` only asks (the run's process polls for it
// and may wait out a reply), so a run the lane paused may still list as
// running this long; only after it is a running paused run "resumed outside".
const localStopGrace = 300

func hasAny(tags, want []string) bool {
	return slices.ContainsFunc(tags, func(g string) bool { return slices.Contains(want, g) })
}

// takes reports whether a queue task belongs to the local lane: one of the
// exact lane tags, private only if the lane may, not claimed by someone else,
// not mid-run on Claude.
func (l Local) takes(t Task) bool {
	if !l.Enabled || t.Status == "doing" || (private(t) && !l.Private) || !hasAny(t.Tags, l.Tags) {
		return false
	}
	return t.Assignee == "" || t.Assignee == l.Assignee
}

func (e *Engine) localOn() bool { return e.Cfg.Local.Enabled && e.Local != nil }

// GateState is the GPU gate now; without a gate the lane stays shut.
func (e *Engine) GateState(ctx context.Context) gpugate.State {
	if e.Gate == nil {
		return gpugate.State{Open: false, Reason: "no gate", Source: "none"}
	}
	return e.Gate(ctx)
}

// LocalMax is the lane cap: state file, else config.
func (e *Engine) LocalMax() int { return int(e.St.Int("local/max", int64(e.Cfg.Local.Max))) }

// progress appends one paragraph to a run's progress.md (ATOMIC: append, never rewrite).
func progress(dir, format string, a ...any) {
	if dir == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "progress.md"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "\n%s lane: %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
}

// LocalSync pauses or resumes the lane's runs to match the gate, at once (the
// gate's watcher calls it on every change).
func (e *Engine) LocalSync(ctx context.Context) error {
	if !e.localOn() {
		return nil
	}
	if err := e.St.Init(); err != nil {
		return err
	}
	release, _, err := e.St.lock("local/lock", true)
	if err != nil {
		return err
	}
	defer release()
	tasks, _ := e.Tasks.List(ctx)
	rows := e.localSync(ctx, e.runsAt("local"), e.localGate(ctx, true), tasks)
	return e.saveRunsAt("local", rows)
}

// localSync follows the gate. Closed → pause the lane's running runs at once.
// Open for resume_after (debounce: a flapping gate never churns the GPU) →
// resume paused runs whose task is still the lane's, with `resume` (the run
// keeps its context; never a restart). A run that ended or was stopped outside
// the lane is never paused or resumed: it stays active and reconcile books it.
func (e *Engine) localSync(ctx context.Context, rows []laneRun, g gpugate.State, tasks []Task) []laneRun {
	settled := e.localSettled(g)
	byID := map[string]Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	var listed map[string]string // run → harness status, read once when needed; nil map value "?" = unknown
	status := func(run string) string {
		if listed == nil {
			listed = map[string]string{}
			list, err := e.Local.Runs(ctx)
			if err != nil {
				e.St.Log("local ps FAILED: %v", err)
				listed[""] = "?"
			}
			for _, x := range list {
				listed[x.ID] = x.Status
			}
		}
		if listed[""] == "?" {
			return "?"
		}
		return listed[run]
	}
	now := e.St.Now().Unix()
	for i, r := range rows {
		switch {
		case !g.Open && r.Status == "active":
			s := status(r.Run)
			resumed := now-e.St.Int("local/resumed."+r.Run, 0) < localResumeGrace
			switch {
			case s == "interrupted": // not running anyway: resume it when the gate opens
			case s == "running" || s == "queued" || s == "?" || (s == "stopped" && resumed) || (s == "" && now-r.Started < 300):
				if err := e.Local.Stop(ctx, r.Run); err != nil {
					e.St.Log("local stop FAILED %s run=%s: %v", r.Task, r.Run, err)
					continue // still active: the next pass tries again
				}
			default: // done, failed, stopped outside the lane, vanished: reconcile books it, never resumed
				continue
			}
			rows[i].Status = "paused"
			_ = e.St.Remove("local/check." + r.Run) // paused time is no stall
			_ = e.St.Put("local/paused."+r.Run, now)
			progress(r.Dir, "paused, GPU gate closed (%s); resumes when it opens", g.Reason)
			e.St.Log("local pause %s run=%s (gate: %s)", r.Task, r.Run, g.Reason)
		case g.Open && r.Status == "paused":
			switch s := status(r.Run); {
			case s == "done" || s == "failed": // finished just before: reconcile books it
				rows[i].Status = "active"
				continue
			case s == "running" || s == "queued":
				if now-e.St.Int("local/paused."+r.Run, 0) < localStopGrace {
					continue // the lane's own stop is still landing: neither adopt nor resume
				}
				rows[i].Status = "active" // resumed outside the lane: adopt it as it is
				_ = e.St.Put("local/check."+r.Run, now)
				progress(r.Dir, "running again (resumed outside the lane)")
				e.St.Log("local adopt-resume %s run=%s", r.Task, r.Run)
				continue
			}
			if !settled {
				continue // debounce: the gate must stay open resume_after first
			}
			if t, ok := byID[r.Task]; ok && !e.localOwned(t) {
				rows[i].Status = "dropped"
				progress(r.Dir, "not resumed: the task changed meanwhile (%s)", t.Status)
				_ = e.Tasks.Log(ctx, r.Task, fmt.Sprintf("local %s paused, task changed meanwhile (%s): not resumed", r.Run, t.Status))
				continue
			}
			n := e.St.Int("local/resumes."+r.Run, 0) + 1
			if n > int64(e.Cfg.Local.ResumeTries) { // resumes that never got it running: reconcile fails it
				rows[i].Status = "active"
				_ = e.St.Remove("local/resumed." + r.Run)
				e.St.Log("local resume GAVE UP %s run=%s after %d tries", r.Task, r.Run, n-1)
				continue
			}
			_ = e.St.Put("local/resumes."+r.Run, n)
			if err := e.Local.Resume(ctx, r.Run); err != nil {
				e.St.Log("local resume FAILED %s run=%s (try %d): %v", r.Task, r.Run, n, err)
				continue // stays paused: the next pass tries again, up to resume_tries
			}
			rows[i].Status = "active"
			_ = e.St.Put("local/resumed."+r.Run, now)
			_ = e.St.Put("local/check."+r.Run, now)
			progress(r.Dir, "resumed, GPU gate open")
			e.St.Log("local resume %s run=%s", r.Task, r.Run)
		}
	}
	return rows
}

// localSettled reports whether the gate has been open for resume_after. The
// watcher's Since is the truth; a live reading (no watcher) has Since = now,
// so the lane keeps its own first-seen-open time too.
func (e *Engine) localSettled(g gpugate.State) bool {
	now := e.St.Now()
	if !g.Open {
		_ = e.St.Remove("local/open-since")
		return false
	}
	since := time.Unix(e.St.Int("local/open-since", 0), 0)
	if !e.St.Has("local/open-since") {
		_ = e.St.Put("local/open-since", now.Unix())
		since = now
	}
	if g.Source != "live" && !g.Since.IsZero() {
		since = g.Since
	}
	return now.Sub(since) >= e.Cfg.Local.resumeAfter()
}

// agentProgress is the size of what the agent wrote to progress.md; blank
// lines and the lane's own paragraphs ("HH:MM:SS lane: …") do not count (-1: no file).
func agentProgress(dir string) int64 {
	b, err := os.ReadFile(filepath.Join(dir, "progress.md"))
	if err != nil {
		return -1
	}
	var n int64
	for _, ln := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(ln) == "" || len(ln) > 8 && ln[2] == ':' && ln[5] == ':' && strings.HasPrefix(ln[8:], " lane: ") {
			continue // blank lines and the lane's own paragraphs
		}
		n += int64(len(ln)) + 1
	}
	return n
}

// localTickCap bounds the open-gate time one look may add to a stall clock
// (ticks come every minute; a suspend or a stopped timer is no stall).
const localTickCap = 300

// localIdle advances a running run's stall clock by the open-gate time since
// the last look (pauses drop the last look) and returns it; new agent lines in
// progress.md reset it.
func (e *Engine) localIdle(r laneRun, now int64) int64 {
	p := agentProgress(r.Dir)
	idle, last := e.St.Int("local/idle."+r.Run, 0), e.St.Int("local/check."+r.Run, 0)
	switch {
	case p != e.St.Int("local/seen."+r.Run, -2):
		idle = 0
	case last > 0:
		idle += min(max(now-last, 0), localTickCap)
	}
	_ = e.St.Put("local/seen."+r.Run, p)
	_ = e.St.Put("local/check."+r.Run, now)
	_ = e.St.Put("local/idle."+r.Run, idle)
	return idle
}

// localForget drops a run's per-run state (it ended).
func (e *Engine) localForget(run string) {
	_ = e.St.Remove("local/resumed."+run, "local/resumes."+run, "local/paused."+run, "local/seen."+run, "local/check."+run, "local/idle."+run)
}

func (e *Engine) localOwned(t Task) bool {
	return t.Status == "doing" && t.Assignee == e.Cfg.Local.Assignee
}

// localTick is the lane's part of a tick: follow the gate, reconcile ended
// runs, then start new ones up to the cap while the gate is open.
func (e *Engine) localTick(ctx context.Context, tasks []Task) {
	if !e.localOn() {
		return
	}
	release, _, err := e.St.lock("local/lock", true)
	if err != nil {
		e.St.Log("local lock FAILED: %v", err)
		return
	}
	defer release()
	g := e.localGate(ctx, true)
	rows := e.localSync(ctx, e.runsAt("local"), g, tasks)
	settled := e.localSettled(g)
	ended := map[string]bool{}
	if g.Open {
		rows, ended = e.localReconcile(ctx, rows, tasks, settled)
	}
	held := func(id string) bool {
		return slices.ContainsFunc(rows, func(r laneRun) bool { return r.Task == id && (r.Status == "active" || r.Status == "paused") })
	}
	for _, t := range tasks { // a claim without a run on record goes back to the queue
		if t.Kind == "task" && t.Status == "doing" && t.Assignee == e.Cfg.Local.Assignee && !held(t.ID) && !ended[t.ID] {
			_ = e.Tasks.Set(ctx, t.ID, []string{"status=todo", "assignee="}, "local lane: no run on record → back to the queue")
		}
	}
	// One run per driver, like one ollama model at a time: every local run is on
	// local_lane.driver, so local/max above 1 never starts a second one.
	slots := min(e.LocalMax(), 1)
	for _, r := range rows {
		if r.Status == "active" || r.Status == "paused" {
			slots-- // a paused run keeps its slot: the GPU is its when the gate opens
		}
	}
	if settled && !e.St.Has("local/stopped") { // debounced like resumes: a flap starts nothing
		for _, it := range e.Cfg.LocalQueue(tasks, e.St.scores()) {
			if slots <= 0 {
				break
			}
			if held(it.ID) {
				continue
			}
			attempt := 1
			if c := cycle(rows, it.ID); len(c) > 0 {
				attempt = c[len(c)-1].Attempt + 1
			}
			if rows, err = e.localStart(ctx, rows, it.Task, attempt); err != nil {
				break
			}
			slots--
		}
	}
	if err := e.saveRunsAt("local", rows); err != nil {
		e.St.Log("local runs.tsv FAILED: %v", err)
	}
}

// readOnboard returns the owner's onboarding brief at path, trimmed; a
// missing or unreadable file is no onboarding, never a failed start.
func readOnboard(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// localStart prepares a fresh workspace and starts one run.
func (e *Engine) localStart(ctx context.Context, rows []laneRun, t Task, attempt int) ([]laneRun, error) {
	l, now := e.Cfg.Local, e.St.Now()
	ws := Workspace{Dir: filepath.Join(l.OutDir, t.ID, fmt.Sprintf("%d-%d", attempt, now.Unix()))}
	text, err := e.Tasks.Show(ctx, t.ID)
	var brief string
	var ro []string
	if err == nil {
		body, repo := taskBody(text)
		body, ro = roDirs(body)
		if repo != "" {
			ws.Repo = expand(repo)
			ws.Branch = fmt.Sprintf("local/%s-%d", t.ID, attempt)
			ws.Dir = filepath.Join(l.Worktree, fmt.Sprintf("%s-%d", t.ID, attempt))
			if slices.ContainsFunc(rows, func(r laneRun) bool { return r.Branch == ws.Branch }) {
				ws.Branch += fmt.Sprintf("-%d", now.Unix())
				ws.Dir += fmt.Sprintf("-%d", now.Unix())
			}
		}
		title, onboard := t.Title, readOnboard(l.Onboard)
		if !private(t) { // the run may hand parts to web helpers: no private paths in the brief
			h := home()
			title, body = strings.ReplaceAll(title, h, "~"), strings.ReplaceAll(body, h, "~")
			onboard = strings.ReplaceAll(onboard, h, "~")
		}
		ws.Files = map[string]string{"progress.md": fmt.Sprintf("# %s — %s\n\nLocal lane, model %s, attempt %d, started %s.\n",
			t.ID, t.Title, l.Model, attempt, now.Format(time.DateTime))}
		onboardFile := ""
		if onboard != "" { // a file, not brief text: the harness caps one message (wrapi agent: 8000 chars)
			// Internal text: a dir that ignores itself keeps it out of `git add -A` in a repo worktree.
			onboardFile = ".lane/ONBOARD.md"
			ws.Files[onboardFile] = onboard + "\n"
			ws.Files[".lane/.gitignore"] = "*\n"
		}
		brief, err = e.Cfg.Prompt("local", PromptData{ID: t.ID, Title: title, Body: body, Repo: repo != "",
			Model: l.Model, Private: private(t), Onboard: onboardFile})
	}
	run := ""
	if err == nil {
		err = e.Local.Prepare(ctx, ws)
	}
	if err == nil {
		run, err = e.Local.Start(ctx, LocalStart{Dir: ws.Dir, Driver: l.Driver, Model: l.Model, Brief: brief, Steps: l.Steps,
			Timeout: l.Timeout, Patience: l.Patience, Private: private(t), RO: ro})
	}
	if err != nil {
		e.St.Log("local start FAILED %s: %v", t.ID, err)
		e.localFastFailure(ctx, t.ID)
		return rows, err
	}
	rows = append(rows, laneRun{Task: t.ID, Run: run, Driver: l.Driver, Attempt: attempt, Started: now.Unix(), Status: "active",
		Dir: ws.Dir, Branch: ws.Branch, Repo: ws.Repo})
	progress(ws.Dir, "run %s started on %s (driver %s)", run, l.Model, l.Driver)
	_ = e.Tasks.Set(ctx, t.ID, []string{"status=doing", "assignee=" + l.Assignee},
		fmt.Sprintf("local %s on %s (attempt %d)", run, l.Model, attempt))
	e.St.Log("local spawn %s run=%s model=%s attempt=%d", t.ID, run, l.Model, attempt)
	return rows, nil
}

// localReconcile handles the active runs that ended or stalled; ended has
// their tasks. Retries start only once the gate has settled.
func (e *Engine) localReconcile(ctx context.Context, rows []laneRun, tasks []Task, settled bool) ([]laneRun, map[string]bool) {
	ended := map[string]bool{}
	if !slices.ContainsFunc(rows, func(r laneRun) bool { return r.Status == "active" }) {
		return rows, ended
	}
	list, err := e.Local.Runs(ctx)
	if err != nil {
		e.St.Log("local ps FAILED: %v", err)
		for _, r := range rows {
			ended[r.Task] = ended[r.Task] || r.Status == "active"
		}
		return rows, ended
	}
	byID := map[string]Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	runs := map[string]WrapiRun{}
	for _, r := range list {
		runs[r.ID] = r
	}
	now := e.St.Now().Unix()
	for i := 0; i < len(rows); i++ { // retries append rows
		r := rows[i]
		if r.Status != "active" {
			continue
		}
		x, ok := runs[r.Run]
		resumed := now-e.St.Int("local/resumed."+r.Run, 0) < localResumeGrace
		switch {
		case !ok && now-r.Started < 300:
			continue
		case !ok:
			x = WrapiRun{ID: r.Run, Status: "failed", Text: "run vanished from the harness's run list"}
		case x.Status == "done":
			rows[i], ended[r.Task] = e.localDone(ctx, r, x, byID[r.Task]), true
			continue
		case x.Status == "stopped" && resumed:
			continue // the resume is on its way
		case x.Status == "stopped" && e.St.Int("local/resumes."+r.Run, 0) > 0 &&
			e.St.Int("local/resumes."+r.Run, 0) < int64(e.Cfg.Local.ResumeTries):
			rows[i].Status = "paused" // our resume did not take: the next settled pass tries again
			_ = e.St.Remove("local/check." + r.Run)
			continue
		case x.Status == "interrupted": // a reboot or crash, not the task: go on, up to resume_tries
			if !settled {
				continue
			}
			if n := e.St.Int("local/resumes."+r.Run, 0) + 1; n <= int64(e.Cfg.Local.ResumeTries) {
				_ = e.St.Put("local/resumes."+r.Run, n)
				if err := e.Local.Resume(ctx, r.Run); err == nil {
					_ = e.St.Put("local/resumed."+r.Run, now)
					_ = e.St.Put("local/check."+r.Run, now)
					progress(r.Dir, "resumed after an interruption")
					e.St.Log("local resume %s run=%s (interrupted)", r.Task, r.Run)
					continue
				}
			}
		case x.Status == "running" || x.Status == "queued":
			if x.Status == "running" {
				_ = e.St.Remove("local/resumes." + r.Run) // it runs again: the resume worked
			}
			lim := e.Cfg.Local.stallS()
			if lim <= 0 {
				continue
			}
			idle := e.localIdle(r, now)
			if idle < lim {
				continue
			}
			if err := e.Local.Stop(ctx, r.Run); err != nil {
				e.St.Log("local stop FAILED %s run=%s (stalled): %v", r.Task, r.Run, err)
				continue // the next pass tries again
			}
			x = WrapiRun{ID: r.Run, Status: "stalled", Text: fmt.Sprintf("stalled: no new agent lines in progress.md for %d min of open-gate time (harness step %d)", idle/60, x.Step)}
			e.notify(ctx, "warn", "autopilot: local run stalled → stopped", "task|"+r.Task, "run|"+r.Run,
				"why|"+x.Text, "next|retry or Claude (attempt "+fmt.Sprint(r.Attempt)+"/"+fmt.Sprint(e.Cfg.Local.Attempts)+")")
		case x.Status != "failed" && x.Status != "stopped":
			continue // anything new: leave it
		}
		if x.Status == "stopped" && x.Text == "" {
			x.Text = "stopped outside the lane"
			if n := e.St.Int("local/resumes."+r.Run, 0); n > 0 {
				x.Text = fmt.Sprintf("stopped again after %d resume(s)", n)
			}
		}
		rows, ended[r.Task] = e.localFail(ctx, rows, i, x, byID[r.Task], settled), true
	}
	return rows, ended
}

func (e *Engine) localDone(ctx context.Context, r laneRun, x WrapiRun, t Task) laneRun {
	r.Status = "done"
	_ = e.St.Put("local/fastfail", 0)
	e.localForget(r.Run)
	mins := float64(e.St.Now().Unix()-r.Started) / 60
	progress(r.Dir, "run %s done after %.0f min: %s", r.Run, mins, clip(x.Text, 300))
	e.St.Log("local done %s run=%s after %.0f min", r.Task, r.Run, mins)
	where := "out: " + r.Dir
	if !e.localOwned(t) {
		_ = e.Tasks.Log(ctx, r.Task, fmt.Sprintf("local %s done, but the task changed meanwhile (%s): left as is — %s", r.Run, cmp.Or(t.Status, "gone"), where))
		return r
	}
	tags := []string{e.Cfg.Tag, TagVerify, TagLocalDone}
	if r.Branch != "" {
		where = fmt.Sprintf("worktree: %s (branch %s, uncommitted: git -C %s diff)", r.Dir, r.Branch, r.Dir)
		tags = append(tags, TagVerifyDiff)
	}
	_ = e.Tasks.Log(ctx, r.Task, fmt.Sprintf("local %s done on %s: %s — %s (progress.md there)", r.Run, e.Cfg.Local.Model, clip(x.Text, 300), where))
	_ = e.Tasks.Set(ctx, r.Task, []string{"status=todo", "assignee=", "tags=" + strings.Join(e.localRetag(t.Tags, tags...), ",")},
		fmt.Sprintf("local done → Claude verifies, then: %s local clean %s", e.Cfg.Self, r.Task))
	return r
}

// localFail books a failed (or stalled) run, then retries it on the same
// driver (the lane has one) or hands the task to Claude. Unsettled gate: the
// task goes back to the queue and the next settled tick starts the retry.
func (e *Engine) localFail(ctx context.Context, rows []laneRun, i int, x WrapiRun, t Task, settled bool) []laneRun {
	r := rows[i]
	next := r.Attempt + 1
	e.localForget(r.Run)
	if x.Status != "stalled" && !declined(x) && e.St.Now().Unix()-r.Started < laneFastS {
		rows[i].Status, next = "fastfail", r.Attempt // the model server, not the task: not an attempt
		e.localFastFailure(ctx, r.Task)
	} else {
		rows[i].Status = "failed"
		_ = e.St.Put("local/fastfail", 0)
	}
	why := clip(cmp.Or(x.Text, x.Status), 200)
	progress(r.Dir, "run %s %s: %s", r.Run, rows[i].Status, why)
	e.St.Log("local %s %s run=%s attempt=%d: %s", rows[i].Status, r.Task, r.Run, r.Attempt, why)
	if !e.localOwned(t) {
		_ = e.Tasks.Log(ctx, r.Task, fmt.Sprintf("local %s failed (%s); the task changed meanwhile (%s): no retry", r.Run, why, cmp.Or(t.Status, "gone")))
		return rows
	}
	if next <= e.Cfg.Local.Attempts {
		if settled && !e.St.Has("local/stopped") {
			var err error
			if rows, err = e.localStart(ctx, rows, t, next); err == nil {
				return rows
			}
		}
		_ = e.Tasks.Set(ctx, r.Task, []string{"status=todo", "assignee="}, "local lane: "+why+" → back to the queue")
		return rows
	}
	rows[i].Status = "handed"
	_ = e.Tasks.Set(ctx, r.Task, []string{"status=todo", "assignee=", "tags=" + strings.Join(e.localRetag(t.Tags, e.Cfg.Tag), ",")},
		fmt.Sprintf("lane: local failed %d× → claude (last: %s)", r.Attempt, why))
	e.St.Log("lane: local failed %d× → claude (%s)", r.Attempt, r.Task)
	return rows
}

// localFastFailure counts a run that died at once; enough in a row stop the lane.
func (e *Engine) localFastFailure(ctx context.Context, id string) {
	n := e.St.Int("local/fastfail", 0) + 1
	_ = e.St.Put("local/fastfail", n)
	if n >= laneFastStop && !e.St.Has("local/stopped") {
		_ = e.St.Touch("local/stopped")
		e.St.Log("local lane: %d fast failures → stopped", n)
		e.notify(ctx, "fail", "autopilot: local lane stopped, runs die at once", "last|"+id,
			"check|ollama ps; wrapi drivers; wrapi agent ps", "resume|"+e.Cfg.Self+" local start")
	}
}

// localRetag drops the local lane tags and adds add (each once).
func (e *Engine) localRetag(tags []string, add ...string) []string {
	var out []string
	for _, g := range append(slices.Clone(tags), add...) {
		if !slices.Contains(e.Cfg.Local.Tags, g) && !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

// LocalView is the local lane part of `status`.
type LocalView struct {
	Enabled bool          `json:"enabled"`
	Stopped bool          `json:"stopped"`
	Max     int           `json:"max"`
	Model   string        `json:"model"`
	Gate    gpugate.State `json:"gate"`
	Runs    []LocalWorker `json:"runs"`
	Queue   []Queued      `json:"queue"`
}

// LocalWorker is one active or paused local run.
type LocalWorker struct {
	ID      string `json:"id"`
	Run     string `json:"run"`
	Status  string `json:"status"` // active, paused
	Attempt int    `json:"attempt"`
	Minutes int    `json:"minutes"`
	Dir     string `json:"dir"`
	Title   string `json:"title,omitempty"`
}

func (e *Engine) localView(ctx context.Context, tasks []Task) *LocalView {
	if !e.Cfg.Local.Enabled {
		return nil
	}
	v := &LocalView{Enabled: e.localOn(), Stopped: e.St.Has("local/stopped"), Max: e.LocalMax(), Model: e.Cfg.Local.Model,
		Gate: e.localGate(ctx, false), Runs: []LocalWorker{}, Queue: []Queued{}}
	title := map[string]string{}
	for _, t := range tasks {
		title[t.ID] = t.Title
	}
	now := e.St.Now().Unix()
	rows := e.runsAt("local")
	for _, r := range rows {
		if r.Status == "active" || r.Status == "paused" {
			v.Runs = append(v.Runs, LocalWorker{ID: r.Task, Run: r.Run, Status: r.Status, Attempt: r.Attempt,
				Minutes: int(now-r.Started) / 60, Dir: r.Dir, Title: cmp.Or(title[r.Task], r.Task)})
		}
	}
	for _, it := range e.Cfg.LocalQueue(tasks, e.St.scores()) {
		if !slices.ContainsFunc(rows, func(r laneRun) bool { return r.Task == it.ID && (r.Status == "active" || r.Status == "paused") }) {
			v.Queue = append(v.Queue, Queued{Item: it})
		}
	}
	return v
}

// LocalStatus is the view of `autopilot local status`.
func (e *Engine) LocalStatus(ctx context.Context) (*LocalView, error) {
	tasks, err := e.Tasks.List(ctx)
	v := e.localView(ctx, tasks)
	if v == nil {
		return nil, errors.New("local lane disabled (local_lane.enabled in the config)")
	}
	return v, err
}

// SetLocal stops or restarts spawning on the lane (restart clears its fast-failure count).
func (e *Engine) SetLocal(on bool) error {
	if err := e.St.Init(); err != nil {
		return err
	}
	if on {
		e.St.Log("local lane on by %s", who())
		return e.St.Remove("local/stopped", "local/fastfail")
	}
	e.St.Log("local lane stopped by %s", who())
	return e.St.Touch("local/stopped")
}

// LocalToggle is `local start|stop`: SetLocal, and on start a clean slate —
// the resume and stall counters of the lane's runs go, the lane re-syncs with
// the gate at once and a tick follows (it books dead runs and starts new ones).
func (e *Engine) LocalToggle(ctx context.Context, on bool) error {
	if err := e.SetLocal(on); err != nil || !on || !e.localOn() {
		return err
	}
	for _, r := range e.runsAt("local") {
		if r.Status == "active" || r.Status == "paused" {
			_ = e.St.Remove("local/resumes."+r.Run, "local/idle."+r.Run, "local/seen."+r.Run, "local/check."+r.Run)
		}
	}
	if err := e.LocalSync(ctx); err != nil {
		return err
	}
	if e.Units != nil {
		if err := e.Units.Kick(ctx); err != nil {
			e.St.Log("local start: kick FAILED: %v", err)
		}
	}
	return nil
}

// SetLocalMax sets the lane cap.
func (e *Engine) SetLocalMax(n int) error {
	if n < 0 {
		return errors.New("max must be >= 0")
	}
	if err := e.St.Init(); err != nil {
		return err
	}
	e.St.Log("local max %d by %s", n, who())
	return e.St.Put("local/max", n)
}

// LocalClean removes the workspaces of a task's ended local runs, after the
// review. Branches stay; dirs outside out_dir / worktree_dir are never touched.
func (e *Engine) LocalClean(ctx context.Context, id string) ([]string, error) {
	if e.Local == nil {
		return nil, errors.New("local lane disabled")
	}
	release, _, err := e.St.lock("local/lock", true)
	if err != nil {
		return nil, err
	}
	defer release()
	rows := e.runsAt("local")
	var gone []string
	var errs []error
	for i, r := range rows {
		if r.Task != id || r.Status == "active" || r.Status == "paused" || r.Dir == "" {
			continue
		}
		if !under(r.Dir, e.Cfg.Local.OutDir) && !under(r.Dir, e.Cfg.Local.Worktree) {
			errs = append(errs, fmt.Errorf("%s: not under out_dir or worktree_dir, left alone", r.Dir))
			continue
		}
		if err := e.Local.Remove(ctx, Workspace{Dir: r.Dir, Repo: r.Repo, Branch: r.Branch}); err != nil {
			errs = append(errs, err)
			continue
		}
		gone = append(gone, r.Dir)
		rows[i].Dir = ""
	}
	if len(gone) > 0 {
		_ = os.Remove(filepath.Join(e.Cfg.Local.OutDir, id))
		e.St.Log("local clean %s: %d dirs by %s", id, len(gone), who())
	}
	return gone, errors.Join(append(errs, e.saveRunsAt("local", rows))...)
}

// roDirs takes the `ro: PATH[,PATH…]` lines out of a task body: directories a
// local run may read (never write). Missing dirs are dropped.
func roDirs(body string) (string, []string) {
	var keep []string
	var dirs []string
	for _, ln := range strings.Split(body, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(ln), "ro:")
		if !ok {
			keep = append(keep, ln)
			continue
		}
		for _, d := range strings.Split(v, ",") {
			if d = expand(strings.TrimSpace(d)); filepath.IsAbs(d) && !slices.Contains(dirs, d) {
				if fi, err := os.Stat(d); err == nil && fi.IsDir() {
					dirs = append(dirs, d)
				}
			}
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n")), dirs
}

// LocalAdopt books a run started elsewhere (the interim runner) as the lane's
// active run of id, so the lane follows it: pause/resume on the gate, verify on
// the end. The task is claimed for the lane.
func (e *Engine) LocalAdopt(ctx context.Context, id, run, dir string) error {
	if !e.localOn() {
		return errors.New("local lane disabled (local_lane.enabled in the config)")
	}
	if !taskID.MatchString(id) || run == "" {
		return errors.New("want a task id and a run id")
	}
	if err := e.St.Init(); err != nil {
		return err
	}
	release, _, err := e.St.lock("local/lock", true)
	if err != nil {
		return err
	}
	defer release()
	rows := e.runsAt("local")
	if slices.ContainsFunc(rows, func(r laneRun) bool { return r.Run == run }) {
		return fmt.Errorf("run %s is already the lane's", run)
	}
	attempt := 1
	if c := cycle(rows, id); len(c) > 0 {
		attempt = c[len(c)-1].Attempt + 1
	}
	rows = append(rows, laneRun{Task: id, Run: run, Driver: e.Cfg.Local.Driver, Attempt: attempt, Started: e.St.Now().Unix(),
		Status: "active", Dir: dir})
	if err := e.saveRunsAt("local", rows); err != nil {
		return err
	}
	progress(dir, "run %s adopted by the autopilot local lane", run)
	e.St.Log("local adopt %s run=%s by %s", id, run, who())
	return e.Tasks.Set(ctx, id, []string{"status=doing", "assignee=" + e.Cfg.Local.Assignee}, "local lane adopted run "+run)
}
