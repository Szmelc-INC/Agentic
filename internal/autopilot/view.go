package autopilot

import (
	"context"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/gpugate"
)

// Worker is one running worker.
type Worker struct {
	ID      string `json:"id"`
	Unit    string `json:"unit"`
	Minutes int    `json:"minutes"`
	Run     int64  `json:"run"` // 1 = first run of this task
	Effort  string `json:"effort"`
	Title   string `json:"title,omitempty"`
	LastLog string `json:"last_log,omitempty"`
}

// Queued is one queue row.
type Queued struct {
	Item
	WaitsFor string `json:"waits_for,omitempty"` // unit the task is parked on
}

// View is everything `status` and the TUI tab show.
type View struct {
	At       time.Time      `json:"at"`
	State    string         `json:"state"` // on, paused, hold, drain, trickle
	Mode     string         `json:"mode"`
	Live     string         `json:"live_mode"`
	Model    string         `json:"model"`
	Effort   string         `json:"effort"`
	Max      int            `json:"max_workers"`
	Timer    bool           `json:"timer"`
	Trickle  bool           `json:"trickle"`
	Until    *time.Time     `json:"until,omitempty"`
	Plan     *plan.Result   `json:"plan,omitempty"`
	Pace     *Pace          `json:"pace,omitempty"`
	LastTick string         `json:"last_tick"`
	Review   *ReviewRecord  `json:"last_review,omitempty"`
	Workers  []Worker       `json:"workers"`
	Queue    []Queued       `json:"queue"`
	Lane     *LaneView      `json:"wrapi_lane,omitempty"`
	Local    *LocalView     `json:"local_lane,omitempty"`
	Gate     *gpugate.State `json:"gpu_gate,omitempty"`
	Log      []string       `json:"log"`
	Day      Summary        `json:"last_24h"`
	Errors   []string       `json:"errors,omitempty"`
}

// Look gathers a View without changing anything.
func (e *Engine) Look(ctx context.Context, logLines int) View {
	v, _, _ := e.look(ctx, logLines)
	return v
}

// look is Look plus the task listing it was made from.
func (e *Engine) look(ctx context.Context, logLines int) (View, []Task, error) {
	now := e.St.Now()
	v := View{At: now, State: "on", Mode: e.Mode(), Max: e.MaxWorkers(), Trickle: !e.St.Has("trickle-off"),
		Timer: e.Units.Active(ctx, e.Cfg.Timer), LastTick: e.St.Get("last-tick"), Log: e.St.Tail(logLines),
		Workers: []Worker{}, Queue: []Queued{}}
	if u := e.St.Int("until", 0); u > 0 {
		t := time.Unix(u, 0)
		v.Until = &t
	}
	if r, ok := e.St.LastReview(); ok {
		v.Review = &r
	}
	if pc, ok := e.lastPace(); ok && e.Cfg.Limits.AutoPace && now.Sub(time.Unix(pc.At, 0)) < 2*time.Hour {
		v.Pace = &pc
	}
	running := e.Units.Running(ctx)
	if p, err := e.plan(ctx, false); err != nil {
		v.Errors = append(v.Errors, "budget: "+err.Error())
	} else {
		v.Plan = &p
		v.Live = e.Cfg.liveMode(v.Mode, p)
		v.Effort = effortFor(v.Live, p.Tier)
		v.Model = e.Cfg.modelFor(v.Live, v.Effort)
		if p.U5 >= e.Cfg.Limits.Spawn5 {
			v.State = "drain"
			if e.tricklePhase(p, running) {
				v.State = "trickle"
			}
		}
	}
	if e.St.Has("hold") {
		v.State = "hold"
	}
	if e.St.Has("stopped") {
		v.State = "paused"
	}
	tasks, listErr := e.Tasks.List(ctx)
	if listErr != nil {
		v.Errors = append(v.Errors, "tasks: "+listErr.Error())
	}
	title, status := map[string]string{}, map[string]string{}
	for _, t := range tasks {
		title[t.ID], status[t.ID] = t.Title, t.Status
	}
	v.Day = summarize(e.St.Since(now.Add(-24*time.Hour)), status)
	busy := map[string]bool{}
	for _, w := range e.workers(running) {
		w.Title = title[w.ID]
		if !IsRole(w.ID) {
			w.LastLog = strings.TrimSpace(e.Tasks.LastLog(ctx, w.ID))
		}
		busy[w.ID] = true
		v.Workers = append(v.Workers, w)
	}
	for _, it := range e.Cfg.Rank(tasks, e.St.scores(), false) {
		if !busy[it.ID] {
			v.Queue = append(v.Queue, Queued{Item: it, WaitsFor: e.St.Get("runs/" + it.ID + ".wait")})
		}
	}
	v.Lane = e.laneView(tasks)
	v.Local = e.localView(ctx, tasks)
	if v.Local != nil {
		v.Gate = &v.Local.Gate
	} else if e.Gate != nil {
		g := e.Gate(ctx)
		v.Gate = &g
	}
	return v, tasks, listErr
}

// Workers lists the running workers, without titles and log lines.
func (e *Engine) Workers(ctx context.Context) []Worker { return e.workers(e.Units.Running(ctx)) }

func (e *Engine) workers(running []string) []Worker {
	now := e.St.Now().Unix()
	var out []Worker
	for _, u := range running {
		id := idOf(u)
		out = append(out, Worker{ID: id, Unit: u, Run: e.St.Int("runs/"+id, 0) + 1, Effort: e.St.Get("runs/" + id + ".eff"),
			Minutes: int(now-e.St.Int("runs/"+id+".start", now)) / 60})
	}
	return out
}

// Summary counts the events of the last 24 hours of the log.
type Summary struct {
	Ended    int      `json:"ended"`
	Done     int      `json:"done"`    // ended tasks now done
	Blocked  int      `json:"blocked"` // ended tasks now blocked
	FastFail int      `json:"fast_failures"`
	FastIDs  []string `json:"fast_failed,omitempty"`
	Stops    int      `json:"stops"`
	Holds    int      `json:"holds"`
	Kills    int      `json:"kills"`
	Failed   int      `json:"failed"` // FAILED lines (spawn, wrapi, notify …)
}

// summarize counts log lines (already limited to the window); status maps a
// task id to its current status.
func summarize(lines []string, status map[string]string) Summary {
	s := Summary{}
	seen, fastSeen := map[string]bool{}, map[string]bool{}
	for _, l := range lines {
		if len(l) <= len(time.DateTime) {
			continue
		}
		ev := l[len(time.DateTime)+1:]
		switch {
		case strings.HasPrefix(ev, "ended "):
			s.Ended++
			id, _, _ := strings.Cut(strings.TrimPrefix(ev, "ended "), " ")
			if strings.Contains(ev, "(fast failure") {
				s.FastFail++
				if !fastSeen[id] {
					fastSeen[id] = true
					s.FastIDs = append(s.FastIDs, id)
				}
			}
			if !IsRole(id) && !seen[id] {
				seen[id] = true
				switch status[id] {
				case "done":
					s.Done++
				case "blocked":
					s.Blocked++
				}
			}
		case strings.HasPrefix(ev, "HOLD "):
			s.Holds++
		case strings.HasPrefix(ev, "KILL u5="):
			s.Kills++
		case strings.HasSuffix(ev, "fast failures → stopped"):
			s.Stops++
		}
		if strings.Contains(ev, "FAILED") {
			s.Failed++
		}
	}
	return s
}
