package tui

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/Szmelc-INC/Agentic/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic/internal/autopilot"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
	"github.com/Szmelc-INC/Agentic/internal/provider"
)

func init() {
	RegisterSection(12, func() Section { return &controlSection{open: openAutopilot} })
	RegisterSectionAlias(2, 12)
}

const controlTitle = "Autopilots"

// controlSection is F12 (alias F2): one tab per autopilot. Tab 1, Central, is all of them: the Claude
// budget, the regulator, a table of the lanes and every running worker. Tabs 2 and up are one lane each
// (Claude, WrAPI, local, then the router-kind lanes of the config), all drawn from autopilot.Lane: state,
// guards, workers with model, identity and full worktree path, queue, last results, log, and its switches.
type controlSection struct {
	env     Env
	open    func() (*autopilot.Engine, error)
	eng     *autopilot.Engine
	err     error
	d       *controlData
	loading bool
	tab     int    // 0 = Central, n = lane n-1
	sel     string // jobKey of the selected worker ("" = the first)
	filter  string
	confirm *pending
	flash   string
}

// pending is an action waiting for y. It holds its own target: a reload never retargets it.
type pending struct {
	ask string
	act func(context.Context) (string, error)
}

type controlData struct {
	View    autopilot.View
	Lanes   []autopilot.Lane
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
func (c *controlSection) SetFilter(f string)     { c.filter = f }

// Captures implements Capturer: the digits and tab switch lanes; an open question takes every key.
func (c *controlSection) Captures(k string) bool {
	if c.confirm != nil {
		return true
	}
	return c.eng != nil && (k == "tab" || k == "shift+tab" || len(k) == 1 && k[0] >= '1' && k[0] <= '9')
}

func (c *controlSection) Keys() []Key {
	ks := []Key{{"1-9/tab", "autopilot"}}
	l := c.lane()
	switch {
	case l == nil:
		return append(ks, Key{"p", "pause/resume"}, Key{"m", "mode"}, Key{"+/-", "cap"}, Key{"g", "regulate now"}, Key{"↑/↓", "worker"},
			Key{"x", "kill"}, Key{"e", "escalate"}, Key{"w", "WrAPI on/off"}, Key{"[/]", "WrAPI cap"}, Key{"t", "tick"})
	case l.Key == autopilot.LaneKeyClaude:
		return append(ks, Key{"s", "stop/start"}, Key{"x", "kill"}, Key{"↑/↓", "worker"}, Key{"+/-", "cap"}, Key{"m", "mode"},
			Key{"e", "escalate"}, Key{"g", "regulate now"}, Key{"t", "tick"})
	case !killable(*l):
		return append(ks, Key{"s", "stop/start"}, Key{"t", "tick"})
	}
	return append(ks, Key{"s", "stop/start"}, Key{"x", "kill"}, Key{"↑/↓", "worker"}, Key{"+/-", "cap"}, Key{"t", "tick"})
}

// killable: the lane has separate runs with a live cap (a router run is one request inside the tick).
func killable(l autopilot.Lane) bool {
	return l.Key == autopilot.LaneKeyClaude || l.Key == autopilot.LaneKeyWrapi || l.Key == autopilot.LaneKeyLocal
}

// lane is the lane of the open tab, nil on Central (or before the first load).
func (c *controlSection) lane() *autopilot.Lane {
	if c.d == nil || c.tab < 1 || c.tab > len(c.d.Lanes) {
		return nil
	}
	return &c.d.Lanes[c.tab-1]
}

func (c *controlSection) laneByKey(key string) *autopilot.Lane {
	i := slices.IndexFunc(c.d.Lanes, func(l autopilot.Lane) bool { return l.Key == key })
	if i < 0 {
		return nil
	}
	return &c.d.Lanes[i]
}

// jobs are the workers of the open tab: one lane's, or everybody's on Central.
func (c *controlSection) jobs() []autopilot.LaneJob {
	if l := c.lane(); l != nil {
		return l.Runs
	}
	var out []autopilot.LaneJob
	for _, l := range c.d.Lanes {
		out = append(out, l.Runs...)
	}
	return out
}

func jobKey(j autopilot.LaneJob) string { return j.Lane + "/" + j.Task + "/" + j.Run }

// cursor is the index of the selected worker in js.
func (c *controlSection) cursor(js []autopilot.LaneJob) int {
	return max(0, slices.IndexFunc(js, func(j autopilot.LaneJob) bool { return jobKey(j) == c.sel }))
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
		m.d.View, m.d.Lanes = eng.LookLanes(ctx, 12)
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
		c.tab = min(c.tab, len(msg.d.Lanes))
	case tea.KeyMsg:
		return c, c.key(msg.String())
	}
	return c, nil
}

// ask puts a question; y runs act.
func (c *controlSection) ask(q string, act func(context.Context) (string, error)) tea.Cmd {
	c.confirm = &pending{q, act}
	return nil
}

func (c *controlSection) goTab(i int) {
	if n := len(c.d.Lanes) + 1; i >= n || i < 0 {
		i = (i + n) % n
	}
	c.tab, c.sel, c.flash = i, "", ""
}

func (c *controlSection) key(k string) tea.Cmd {
	if c.eng == nil || c.d == nil {
		return nil
	}
	if p := c.confirm; p != nil {
		c.confirm, c.flash = nil, ""
		if k != "y" {
			return nil
		}
		return c.do(p.act)
	}
	if len(k) == 1 && k[0] >= '1' && k[0] <= '9' {
		if i := int(k[0] - '1'); i <= len(c.d.Lanes) {
			c.goTab(i)
		}
		return nil
	}
	c.flash = ""
	eng, v, js, l := c.eng, c.d.View, c.jobs(), c.lane()
	i := c.cursor(js)
	claude := l == nil || l.Key == autopilot.LaneKeyClaude // Central's pool keys are the Claude pool's
	switch k {
	case "tab", "right":
		c.goTab(c.tab + 1)
	case "shift+tab", "left":
		c.goTab(c.tab - 1)
	case "up", "k":
		if i > 0 {
			c.sel = jobKey(js[i-1])
		}
	case "down", "j":
		if i < len(js)-1 {
			c.sel = jobKey(js[i+1])
		}
	case "x":
		if i < len(js) {
			return c.kill(js[i])
		}
	case "s":
		if l != nil {
			return c.toggle(l)
		}
	case "p":
		if claude {
			return c.toggle(c.laneByKey(autopilot.LaneKeyClaude))
		}
	case "w":
		if l == nil {
			return c.toggle(c.laneByKey(autopilot.LaneKeyWrapi))
		}
	case "+", "=":
		if claude {
			return c.setCap(autopilot.LaneKeyClaude, 1)
		}
		return c.setCap(l.Key, 1)
	case "-":
		if claude {
			return c.setCap(autopilot.LaneKeyClaude, -1)
		}
		return c.setCap(l.Key, -1)
	case "]", "[":
		if l == nil {
			return c.setCap(autopilot.LaneKeyWrapi, map[string]int{"]": 1, "[": -1}[k])
		}
	case "t":
		return c.do(func(ctx context.Context) (string, error) { return "tick started", eng.Units.Kick(ctx) })
	case "e":
		if i >= len(js) || js[i].Lane != autopilot.LaneKeyClaude {
			return nil
		}
		n := slices.Index(autopilot.Efforts, js[i].Effort)
		if n < 0 {
			n = slices.Index(autopilot.Efforts, "medium")
		}
		id, next := js[i].Task, autopilot.Efforts[min(len(autopilot.Efforts)-1, n+1)]
		return c.do(func(context.Context) (string, error) {
			return "next run of " + id + " at effort " + next, eng.Escalate(id, next, "escalated from agentic tui")
		})
	case "g":
		if claude {
			return c.do(func(ctx context.Context) (string, error) {
				d, err := eng.RegulateNow(ctx)
				return "regulate " + d.String(), err
			})
		}
	case "m":
		if claude {
			next := autopilot.Modes[(slices.Index(autopilot.Modes, v.Mode)+1)%len(autopilot.Modes)]
			return c.do(func(context.Context) (string, error) { return "mode " + next, eng.SetMode(next) })
		}
	}
	return nil
}

func (c *controlSection) kill(j autopilot.LaneJob) tea.Cmd {
	eng := c.eng
	then := "the task goes back to the lane's queue and may restart on the next tick (s stops the lane)"
	if autopilot.IsRole(j.Task) {
		then = "this run is dropped, the next one comes on schedule"
	}
	switch j.Lane {
	case autopilot.LaneKeyClaude:
		if !autopilot.IsRole(j.Task) {
			then = "the pool may resume the task on its next tick"
		}
	case autopilot.LaneKeyWrapi, autopilot.LaneKeyLocal:
	default:
		c.flash = "a router run is one request inside the tick: it ends by itself (s stops the lane)"
		return nil
	}
	return c.ask(fmt.Sprintf("kill %s (%s)? %s.", j.Task, j.Run, then), func(ctx context.Context) (string, error) {
		return "stopping " + j.Task, eng.KillRun(ctx, j.Lane, j.Task, j.Run)
	})
}

func (c *controlSection) toggle(l *autopilot.Lane) tea.Cmd {
	if l == nil {
		return nil
	}
	if l.Off() {
		c.flash = l.Title + " is off: " + l.Why
		return nil
	}
	eng, key, title := c.eng, l.Key, l.Title
	on := l.State == "stopped" || l.State == "paused"
	q, done := "stop "+title+"? running workers finish, no new ones start.", title+" stopped"
	if on {
		q, done = "start "+title+"?", title+" started"
	}
	return c.ask(q, func(ctx context.Context) (string, error) { return done, eng.SwitchLane(ctx, key, on) })
}

func (c *controlSection) setCap(key string, d int) tea.Cmd {
	l := c.laneByKey(key)
	if l == nil || !killable(*l) {
		c.flash = "this lane's cap is in autopilot.json"
		return nil
	}
	eng, name, now := c.eng, l.Title, c.eng.LaneMax // read when it runs: quick presses add up
	switch key {
	case autopilot.LaneKeyClaude:
		name, now = "worker", eng.MaxWorkers
	case autopilot.LaneKeyLocal:
		now = eng.LocalMax
		if d > 0 && now() >= 1 {
			c.flash = "one GPU, one run: the local cap stays at 1"
			return nil
		}
	}
	word := map[bool]string{true: "raised", false: "lowered"}[d > 0]
	return c.do(func(context.Context) (string, error) {
		n := max(0, now()+d)
		return fmt.Sprintf("%s cap %s to %d", name, word, n), eng.SetLaneCap(key, n)
	})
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
	top := c.tabStrip(w)
	switch {
	case c.confirm != nil:
		top += st.Danger.Render(c.confirm.ask+" y = yes, any other key = no") + "\n"
	case c.flash != "":
		top += c.flash + "\n"
	}
	room := h - strings.Count(top, "\n")
	if l := c.lane(); l != nil {
		return top + clip(c.laneView(*l, w, room), w, room)
	}
	return top + clip(c.central(w, room), w, room)
}

// tabStrip is the row of tabs; every lane in its provider's color, a lane that is off in grey.
func (c *controlSection) tabStrip(w int) string {
	st := c.env.St
	items := []string{}
	add := func(i int, title string, style func(...string) string) {
		if i == c.tab {
			style = st.Title.Padding(0).Render
		}
		items = append(items, style(fmt.Sprintf("%d %s", i+1, title)))
	}
	add(0, "Central", st.Silver.Render)
	for i, l := range c.d.Lanes {
		style := providerStyle(st, l.Provider)
		if l.Off() {
			style = st.Dim
		}
		add(i+1, l.Title, style.Render)
	}
	return wrapWords(items, "", w)
}

// laneState is a lane's state word, red when it starts nothing.
func laneState(st ui.Styles, l autopilot.Lane) string {
	s := fmt.Sprintf("%-7s", l.State)
	switch l.State {
	case "on", "trickle":
		return st.Accent.Render(s)
	case "off":
		return st.Dim.Render(s)
	}
	return st.Danger.Render(s)
}

func (c *controlSection) central(w, h int) string {
	st, v := c.env.St, c.d.View
	var b strings.Builder
	b.WriteString(strings.TrimRight(autopilot.RenderBudget(st, c.eng.Cfg, v), "\n") + "\n")
	b.WriteString(st.Header.Render("Lanes") + "\n")
	for i, l := range c.d.Lanes {
		why := cmp.Or(l.Why, strings.Join(l.Guards, " · "))
		fmt.Fprintf(&b, "  %d %s %s %d/%d  queue %-3d %s  %s\n", i+2, providerStyle(st, l.Provider).Bold(true).Render(fmt.Sprintf("%-10s", l.Title)),
			laneState(st, l), len(l.Runs), l.Max, len(l.Queue), st.Silver.Render(l.Model), st.Dim.Render(why))
	}
	c.workers(&b, w, false)
	var verify []string
	for _, q := range v.Queue {
		if slices.Contains(q.Tags, autopilot.TagVerify) {
			verify = append(verify, q.ID)
		}
	}
	rev := "never"
	if !c.d.Review.IsZero() {
		rev = c.d.Review.In(v.At.Location()).Format("2006-01-02 15:04")
	}
	fmt.Fprintf(&b, "%s %s  %s %s\n", st.Header.Render("Verify"), st.Dim.Render(fmt.Sprintf("(%d) %s", len(verify), strings.Join(verify, " "))),
		st.Header.Render("Review"), st.Dim.Render(trunc("last "+rev+" · "+orDash(c.d.RevLine), max(20, w-30))))
	b.WriteString(c.regulator(w)) // below the workers: a short terminal cuts this first
	c.logTail(&b, v.Log, h)
	return b.String()
}

func (c *controlSection) laneView(l autopilot.Lane, w, h int) string {
	st, v := c.env.St, c.d.View
	own := st // the lane's rows in its provider's color
	own.Accent = providerStyle(st, l.Provider)
	own.Header = own.Accent.Bold(true)
	var b strings.Builder
	if l.Key == autopilot.LaneKeyClaude {
		b.WriteString(strings.TrimRight(autopilot.RenderBudget(st, c.eng.Cfg, v), "\n") + "\n" + c.regulator(w))
	} else {
		fmt.Fprintf(&b, "%s %s %s\n", own.Header.Render(l.Title), laneState(st, l), st.Dim.Render(l.Why))
		fmt.Fprintf(&b, "  model %s  runs %d/%d  queue %d\n", st.Silver.Render(l.Model), len(l.Runs), l.Max, len(l.Queue))
	}
	if len(l.Guards) > 0 {
		var gs []string
		for _, g := range l.Guards {
			gs = append(gs, st.Dim.Render(g))
		}
		b.WriteString(own.Header.Render("Guards") + "\n" + wrapWords(gs, "  ", w))
	}
	if g := v.Gate; l.Key == autopilot.LaneKeyLocal && g != nil {
		b.WriteString("  GPU gate: " + autopilot.RenderGate(st, *g) + "\n")
	}
	c.workers(&b, w, true)

	var q []string
	for _, it := range l.Queue {
		if contains(c.filter, it.ID, it.Title, it.Prio) {
			q = append(q, "  "+autopilot.RenderQueued(own, it))
		}
	}
	var last []string
	for _, r := range l.Last {
		if contains(c.filter, r.Task, r.Title, r.Status) {
			style := st.Danger
			if r.Status == "done" || r.Status == "ended" || r.Status == "todo" || r.Status == "doing" {
				style = st.Silver
			}
			last = append(last, fmt.Sprintf("  %s  %s  %s  %s  %s", st.Dim.Render(r.At.In(v.At.Location()).Format("01-02 15:04")),
				own.Accent.Render(fmt.Sprintf("%-7s", r.Task)), style.Render(fmt.Sprintf("%-8s", r.Status)), trunc(r.Title, 40), st.Dim.Render(r.Info)))
		}
	}
	room := max(8, h-strings.Count(b.String(), "\n")-2) // queue and results share it, the log takes the rest
	c.list(&b, own, "Queue", q, max(2, room/3))
	c.list(&b, own, "Last results", last, max(2, room/3))
	if l.Key == autopilot.LaneKeyWrapi {
		if len(c.d.Ratings) > 0 {
			b.WriteString(own.Header.Render("Drivers") + "\n")
			for _, line := range strings.Split(strings.TrimRight(autopilot.RenderRatings(c.d.Ratings), "\n"), "\n") {
				b.WriteString("  " + st.Silver.Render(line) + "\n")
			}
		}
		for _, e := range c.d.Errors {
			b.WriteString("  " + st.Danger.Render(trunc(fmt.Sprintf("%s %s %s try %d %s: %s", e.TS, e.Task, e.Driver, e.Attempt, e.Run, e.Line()), max(20, w-4))) + "\n")
		}
	}
	c.logTail(&b, l.Log, h)
	return b.String()
}

// list writes a titled list of at most n rows.
func (c *controlSection) list(b *strings.Builder, st ui.Styles, title string, rows []string, n int) {
	fmt.Fprintf(b, "%s %s\n", st.Header.Render(title), st.Dim.Render(fmt.Sprintf("(%d)", len(rows))))
	for _, r := range rows[:min(n, len(rows))] {
		b.WriteString(r + "\n")
	}
}

// logTail fills the lines left of h with the newest log lines.
func (c *controlSection) logTail(b *strings.Builder, log []string, h int) {
	if room := h - strings.Count(b.String(), "\n") - 1; room > 0 && len(log) > 0 {
		b.WriteString(c.env.St.Header.Render("Log") + "\n")
		for _, l := range log[max(0, len(log)-room):] {
			b.WriteString("  " + autopilot.RenderLog(c.env.St, l) + "\n")
		}
	}
}

// workers writes the running workers of the open tab: id, time, title; provider, model, identity; the
// full worktree path (wrapped, never cut). all: every directory and the last log line too.
func (c *controlSection) workers(b *strings.Builder, w int, all bool) {
	st, js := c.env.St, c.jobs()
	fmt.Fprintf(b, "%s %s\n", st.Header.Render("Workers"), st.Dim.Render(fmt.Sprintf("(%d)", len(js))))
	if len(js) == 0 {
		b.WriteString(st.Dim.Render("  none running") + "\n")
	}
	cur := c.cursor(js)
	for i, j := range js {
		mark, own := "  ", providerStyle(st, j.Provider)
		if i == cur {
			mark = own.Bold(true).Render("▸ ")
		}
		status := j.Status
		if status == "paused" {
			status = st.Danger.Render(status)
		}
		fmt.Fprintf(b, "%s%s  %3d min  run %d  %s  %s\n", mark, own.Bold(true).Render(fmt.Sprintf("%-7s", j.Task)), j.Minutes, j.Attempt, status, j.Title)
		who := []string{own.Render(canonProvider(j.Provider)), j.Model}
		for _, x := range []string{j.Effort, j.Identity, j.Run} {
			if x != "" {
				who = append(who, x)
			}
		}
		b.WriteString("    " + strings.Join(who, " · ") + "\n")
		dirs := j.Dirs
		if !all {
			dirs = dirs[:min(1, len(dirs))]
		}
		for _, d := range dirs {
			for _, line := range strings.Split(ansi.Hardwrap(d, max(20, w-4), true), "\n") {
				b.WriteString("    " + st.Silver.Render(line) + "\n")
			}
		}
		if all && j.LastLog != "" {
			b.WriteString("    " + st.Dim.Render(j.LastLog) + "\n")
		}
	}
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
