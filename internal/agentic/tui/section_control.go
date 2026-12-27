package tui

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Szmelc-INC/Agentic-101/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic-101/internal/autopilot"
	"github.com/Szmelc-INC/Agentic-101/internal/provider"
)

func init() { RegisterSection(2, func() Section { return &controlSection{open: openAutopilot} }) }

const controlTitle = "Autopilots"

// controlSection is F2: the Claude autopilot (state, mode, cap, workers,
// queue), the regulator (last decision and history sparklines), the budget
// plan the autopilot already reads (claude-budget plan), the WrAPI lane
// (runs, ratings, errors.jsonl tail) and the local lane, with their switches.
// Everything comes from autopilot.Engine, like `agentic autopilot status`.
type controlSection struct {
	env     Env
	open    func() (*autopilot.Engine, error)
	eng     *autopilot.Engine
	err     error
	d       *controlData
	loading bool
	cursor  int
	confirm string
	flash   string
}

type controlData struct {
	View    autopilot.View
	Ratings []autopilot.Rating
	Errors  []autopilot.WrapiError
	Reg     []regPoint
	Review  time.Time // last daily review start (state file review.last)
	RevLine string    // newest log line about a review
}

// regPoint is one `regulate u5=… u7=… running=N Lx→Ly …` log line.
type regPoint struct {
	U5, U7   float64
	From, To int
	Line     string
}

type controlMsg struct {
	d     controlData
	flash string
}

func (controlMsg) ScreenTitle() string { return controlTitle }

func (c *controlSection) Configure(e Env)        { c.env = e }
func (c *controlSection) Title() string          { return controlTitle }
func (c *controlSection) Refresh() time.Duration { return 10 * time.Second }
func (c *controlSection) Keys() []Key {
	return []Key{{"p", "pause/resume"}, {"m", "mode"}, {"+/-", "cap"}, {"g", "regulate now"}, {"↑/↓", "worker"},
		{"x", "kill"}, {"e", "escalate"}, {"w", "lane on/off"}, {"[/]", "lane cap"}, {"t", "tick"}}
}

var regRE = regexp.MustCompile(`regulate u5=([0-9.]+) u7=([0-9.]+) running=\d+ L(\d+)→L(\d+)`)

// regHistory parses the regulator decisions out of autopilot log lines.
func regHistory(lines []string) []regPoint {
	var out []regPoint
	for _, l := range lines {
		m := regRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		u5, _ := strconv.ParseFloat(m[1], 64)
		u7, _ := strconv.ParseFloat(m[2], 64)
		from, _ := strconv.Atoi(m[3])
		to, _ := strconv.Atoi(m[4])
		out = append(out, regPoint{u5, u7, from, to, l})
	}
	return out
}

// do runs act (nil = reload only) and loads a fresh snapshot, off the UI loop.
func (c *controlSection) do(act func(context.Context) (string, error)) tea.Cmd {
	if c.eng == nil && c.err == nil && c.open != nil {
		c.eng, c.err = c.open()
	}
	if c.eng == nil || (act == nil && c.loading) {
		return nil
	}
	c.loading = true
	eng := c.eng
	return func() tea.Msg {
		var m controlMsg
		ctx := context.Background()
		if act != nil {
			var err error
			if m.flash, err = act(ctx); err != nil {
				m.flash = "failed: " + err.Error()
			}
		}
		m.d.View = eng.Look(ctx, 12)
		m.d.Ratings = eng.Ratings()
		m.d.Errors = eng.LaneErrors(3, "")
		tail := eng.St.Tail(600)
		m.d.Reg = regHistory(tail)
		m.d.Review = eng.St.ModTime("review.last")
		for i := len(tail) - 1; i >= 0; i-- {
			if strings.Contains(tail[i], "review") {
				m.d.RevLine = tail[i]
				break
			}
		}
		return m
	}
}

func (c *controlSection) Update(msg tea.Msg, _ *state.Report) (Section, tea.Cmd) {
	switch msg := msg.(type) {
	case RefreshMsg:
		return c, c.do(nil)
	case controlMsg:
		c.loading, c.d = false, &msg.d
		if msg.flash != "" {
			c.flash = msg.flash
		}
		c.cursor = max(0, min(c.cursor, len(msg.d.View.Workers)-1))
	case tea.KeyMsg:
		return c, c.key(msg.String())
	}
	return c, nil
}

func (c *controlSection) key(k string) tea.Cmd {
	if c.eng == nil || c.d == nil {
		return nil
	}
	eng, v := c.eng, c.d.View
	if id := c.confirm; id != "" {
		c.confirm, c.flash = "", ""
		if k != "y" {
			return nil
		}
		return c.do(func(ctx context.Context) (string, error) { return "stopping " + id, eng.StopWorker(ctx, id) })
	}
	c.flash = ""
	var sel *autopilot.Worker
	if c.cursor < len(v.Workers) {
		sel = &v.Workers[c.cursor]
	}
	switch k {
	case "up", "k":
		c.cursor = max(0, c.cursor-1)
	case "down", "j":
		c.cursor = max(0, min(len(v.Workers)-1, c.cursor+1))
	case "x":
		if sel != nil {
			c.confirm = sel.ID
		}
	case "e":
		if sel == nil {
			return nil
		}
		i := slices.Index(autopilot.Efforts, sel.Effort)
		if i < 0 {
			i = slices.Index(autopilot.Efforts, "medium")
		}
		id, next := sel.ID, autopilot.Efforts[min(len(autopilot.Efforts)-1, i+1)]
		return c.do(func(context.Context) (string, error) {
			return "next run of " + id + " at effort " + next, eng.Escalate(id, next, "escalated from agentic tui")
		})
	case "p":
		if v.State == "paused" {
			return c.do(func(ctx context.Context) (string, error) { return "resumed", eng.Resume(ctx) })
		}
		return c.do(func(context.Context) (string, error) { return "paused: running workers finish their task", eng.Pause() })
	case "t":
		return c.do(func(ctx context.Context) (string, error) { return "tick started", eng.Units.Kick(ctx) })
	case "g":
		return c.do(func(ctx context.Context) (string, error) {
			d, err := eng.RegulateNow(ctx)
			return "regulate " + d.String(), err
		})
	case "m":
		next := autopilot.Modes[(slices.Index(autopilot.Modes, v.Mode)+1)%len(autopilot.Modes)]
		return c.do(func(context.Context) (string, error) { return "mode " + next, eng.SetMode(next) })
	case "+", "=":
		return c.do(func(context.Context) (string, error) { return "worker cap raised", eng.SetMax(v.Max + 1) })
	case "-":
		return c.do(func(context.Context) (string, error) { return "worker cap lowered", eng.SetMax(max(0, v.Max-1)) })
	case "w":
		if v.Lane == nil {
			return nil
		}
		on := v.Lane.Stopped
		return c.do(func(context.Context) (string, error) {
			return map[bool]string{true: "WrAPI lane started", false: "WrAPI lane stopped"}[on], eng.SetLane(on)
		})
	case "]":
		return c.do(func(context.Context) (string, error) { return "lane cap raised", eng.SetLaneMax(eng.LaneMax() + 1) })
	case "[":
		return c.do(func(context.Context) (string, error) {
			return "lane cap lowered", eng.SetLaneMax(max(0, eng.LaneMax()-1))
		})
	}
	return nil
}

func (c *controlSection) View(r *state.Report, w, h int) string {
	st := c.env.St
	switch {
	case c.err != nil:
		return st.Danger.Render("autopilot: "+c.err.Error()) + "\n\n" + c.budgetFallback(r, w)
	case c.eng == nil:
		return st.Dim.Render("the autopilot is not set up on this machine: see docs/agentic-autopilot.md") + "\n\n" + c.budgetFallback(r, w)
	case c.d == nil:
		return st.Dim.Render("loading…")
	}
	v := c.d.View
	var b strings.Builder
	b.WriteString(strings.TrimRight(autopilot.RenderBudget(st, c.eng.Cfg, v), "\n") + "\n")
	note := c.flash
	if c.confirm != "" {
		note = st.Danger.Render("kill " + c.confirm + "? y = yes, any other key = no")
	}
	if note != "" {
		b.WriteString(note + "\n")
	}
	b.WriteString(c.regulator(w))
	fmt.Fprintf(&b, "%s %s\n", st.Header.Render("Workers"), st.Dim.Render(fmt.Sprintf("(%d/%d, queue %d)", len(v.Workers), v.Max, len(v.Queue))))
	if len(v.Workers) == 0 {
		b.WriteString(st.Dim.Render("  none running") + "\n")
	}
	for i, wk := range v.Workers {
		mark := "  "
		if i == c.cursor {
			mark = st.Accent.Bold(true).Render("▸ ")
		}
		b.WriteString(mark + autopilot.RenderWorker(st, wk) + "\n")
	}
	for _, q := range v.Queue[:min(3, len(v.Queue))] {
		b.WriteString("  " + autopilot.RenderQueued(st, q) + "\n")
	}
	var verify []string
	for _, q := range v.Queue {
		if slices.Contains(q.Tags, autopilot.TagVerify) {
			verify = append(verify, q.ID)
		}
	}
	rev := "never"
	if !c.d.Review.IsZero() {
		rev = c.d.Review.Local().Format("2006-01-02 15:04")
	}
	fmt.Fprintf(&b, "%s %s  %s %s\n", st.Header.Render("Verify"), st.Dim.Render(fmt.Sprintf("(%d) %s", len(verify), strings.Join(verify, " "))),
		st.Header.Render("Review"), st.Dim.Render(trunc("last "+rev+" · "+orDash(c.d.RevLine), max(20, w-30))))
	if v.Lane != nil {
		b.WriteString(strings.TrimRight(autopilot.RenderLane(st, *v.Lane, 3), "\n") + "\n")
		if len(c.d.Ratings) > 0 {
			for _, l := range strings.Split(strings.TrimRight(autopilot.RenderRatings(c.d.Ratings), "\n"), "\n") {
				b.WriteString("  " + st.Silver.Render(l) + "\n")
			}
		}
		for _, e := range c.d.Errors {
			b.WriteString("  " + st.Danger.Render(trunc(fmt.Sprintf("%s %s %s try %d %s: %s", e.TS, e.Task, e.Driver, e.Attempt, e.Run, e.Error), max(20, w-4))) + "\n")
		}
	}
	if v.Local != nil {
		b.WriteString(strings.TrimRight(autopilot.RenderLocal(st, *v.Local, 3), "\n") + "\n")
	} else if v.Gate != nil {
		b.WriteString(st.Header.Render("GPU gate") + " " + autopilot.RenderGate(st, *v.Gate) + "\n")
	}
	if room := h - strings.Count(b.String(), "\n") - 1; room > 0 && len(v.Log) > 0 {
		b.WriteString(st.Header.Render("Log") + "\n")
		for _, l := range v.Log[max(0, len(v.Log)-room+1):] {
			b.WriteString("  " + autopilot.RenderLog(st, l) + "\n")
		}
	}
	return clip(b.String(), w, h)
}

// regulator is the cybernetics block: the last decision and the history of
// u5, u7 and the ladder level as sparklines.
func (c *controlSection) regulator(w int) string {
	st := c.env.St
	pts := c.d.Reg
	if len(pts) == 0 {
		return st.Header.Render("Regulator") + " " + st.Dim.Render("no `regulate` decisions in the log yet") + "\n"
	}
	n := max(8, min(60, w-24))
	pts = pts[max(0, len(pts)-n):]
	var u5, u7, lv []float64
	for _, p := range pts {
		u5, u7, lv = append(u5, p.U5), append(u7, p.U7), append(lv, float64(p.To))
	}
	last := pts[len(pts)-1]
	line := last.Line
	if i := strings.Index(line, "regulate "); i >= 0 {
		line = line[i+len("regulate "):]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", st.Header.Render("Regulator"), st.Dim.Render(trunc(line, max(20, w-12))))
	fmt.Fprintf(&b, "  u5    %s %s\n", st.Accent.Render(spark(u5, 0, 1)), st.Dim.Render(fmt.Sprintf("%.0f%%", last.U5*100)))
	fmt.Fprintf(&b, "  u7    %s %s\n", st.Silver.Render(spark(u7, 0, 1)), st.Dim.Render(fmt.Sprintf("%.0f%%", last.U7*100)))
	fmt.Fprintf(&b, "  level %s %s\n", st.Silver.Render(spark(lv, 0, float64(len(autopilot.Ladder)-1))), st.Dim.Render(fmt.Sprintf("%d decisions", len(pts))))
	return b.String()
}

// budgetFallback shows the claude provider's windows from the Report when
// there is no autopilot to read the budget plan from.
func (c *controlSection) budgetFallback(r *state.Report, w int) string {
	if r == nil {
		return ""
	}
	gw := 20
	if w < 70 {
		gw = 10
	}
	ss := &statusScreen{env: c.env}
	for _, p := range r.Providers {
		if p.Kind == provider.KindSubscription || p.Provider == "claude" {
			return c.env.St.Header.Render("Budget") + "\n" + ss.provider(p, r.At, gw)
		}
	}
	return c.env.St.Dim.Render("no budget reading yet")
}
