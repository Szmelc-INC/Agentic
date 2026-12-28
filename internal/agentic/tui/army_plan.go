package tui

import (
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	armycli "github.com/Szmelc-INC/Agentic/internal/army/cli"
	"github.com/Szmelc-INC/Agentic/internal/army/plan"
	armytui "github.com/Szmelc-INC/Agentic/internal/army/tui"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
)

// armyPlan is the state of the ARMY tab's Plan view: `army plan` behind a
// path prompt. Only the prompt starts a plan, never a refresh: measuring
// reads every file of the job.
type armyPlan struct {
	ask  *textinput.Model // the open path prompt
	line string           // the last submitted line
	seq  int              // the newest plan; results of older ones are dropped
	busy bool
	res  *armyPlanMsg
}

// armyPlanMsg is one finished plan (or why there is none).
type armyPlanMsg struct {
	seq int
	d   armytui.Deps
	p   plan.Plan
	err error
}

// ScreenTitle implements Addressed: a plan may land after a tab switch.
func (armyPlanMsg) ScreenTitle() string { return "ARMY" }

// openAsk shows the Plan view with the prompt, prefilled with the last line.
func (v *armyWorkers) openAsk() {
	in := newPrompt(v.line)
	v.view, v.scroll, v.ask = avPlan, 0, &in
}

func (v *armyWorkers) askKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		v.ask = nil
		return nil
	case "enter":
		line := strings.TrimSpace(v.ask.Value())
		v.ask = nil
		if line == "" {
			return nil
		}
		v.line, v.busy, v.scroll = line, true, 0
		v.seq++
		seq := v.seq
		return func() tea.Msg { return makePlan(seq, line) }
	}
	in, c := v.ask.Update(msg)
	v.ask = &in
	return c
}

// makePlan reads the config and roster afresh, so a file fixed meanwhile counts.
func makePlan(seq int, line string) armyPlanMsg {
	m := armyPlanMsg{seq: seq}
	if m.d, m.err = armycli.TUIDeps(); m.err != nil {
		return m
	}
	run, err := armytui.PlanJob(m.d, strings.Fields(line))
	if err != nil {
		m.err = err
		return m
	}
	m.p, m.err = run()
	return m
}

func (v *armyWorkers) planned(m armyPlanMsg) {
	if m.seq == v.seq {
		v.busy, v.res, v.scroll = false, &m, 0
	}
}

func (v *armyWorkers) planView(s ui.Styles, w, h int) string {
	head := ""
	switch {
	case v.ask != nil:
		const label = "plan: "
		v.ask.Width = max(1, w-len(label)-1) // one cell for the cursor at the end
		head = s.Accent.Render(label) + v.ask.View() + "\n" + s.Dim.Render(trunc(armytui.PlanUsage, w)) + "\n\n"
	case v.line != "":
		head = s.Dim.Render(trunc("plan "+v.line, w)) + "\n\n"
	}
	return head + v.window(v.planBody(s), max(1, h-strings.Count(head, "\n")))
}

func (v *armyWorkers) planBody(s ui.Styles) string {
	switch {
	case v.busy:
		return s.Dim.Render("planning…")
	case v.res == nil:
		return s.Header.Render("no plan yet") + "\n\n" +
			"Press " + s.Highlight.Render("p") + " and give a path, e.g.\n\n" +
			s.Silver.Render("  ~/data/chunks --lang pl --levels 2\n  items.jsonl --lines --deadline 12h\n  notes/ --private") + "\n\n" +
			s.Dim.Render("Measures the items, sizes every worker and recommends who does what.")
	case v.res.err != nil:
		return s.Danger.Render("plan: " + v.res.err.Error())
	}
	// the renderer's own notes name the CLI flag; here the key does it
	return strings.NewReplacer("not recommended: --all", "not recommended (a: all)", "skipped: --all says why", "skipped (a: why)").
		Replace(v.res.d.PlanText(v.res.d.Styles, v.res.p, v.all))
}
