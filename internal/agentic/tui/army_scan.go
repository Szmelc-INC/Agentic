package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Szmelc-INC/Agentic/internal/army/scan"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
)

// armyScan is the state of the ARMY tab's Scan view. Disks are walked only
// after `y` on the consent question; opening the view, `r` and the periodic
// refresh just read the cached results.
type armyScan struct {
	cache   *scan.Cache // nil until read
	err     string
	note    string // how the last scan ended
	asking  bool   // the plan for the question is being made
	consent *scanConsent
	run     *scanRun

	text    string // the rendered results, valid for textFor
	textFor scanTextKey
}

type scanTextKey struct {
	cache  *scan.Cache
	all    bool
	filter string
}

// results renders the cache once per change: a frame may not sort thousands
// of findings again.
func (a *armyScan) results(s ui.Styles, filter string, all bool) string {
	if k := (scanTextKey{a.cache, all, filter}); k != a.textFor {
		t := a.cache.Text(s, all, func(it scan.Item) bool { return contains(filter, it.Kind, it.Name, it.Path, it.Note) })
		a.text, a.textFor = strings.ReplaceAll(t, " more: --all", " more (a: every path)"), k
	}
	return a.text
}

// scanConsent is the open question: which disks, how long.
type scanConsent struct {
	plan scan.Plan
	off  map[string]bool
	cur  int
}

func (c *scanConsent) selected() scan.Plan {
	return c.plan.With(func(r scan.Root) bool { return !c.off[r.Path] })
}

type scanRun struct {
	plan   scan.Plan
	p      scan.Progress
	start  time.Time
	cancel context.CancelFunc
}

// scanHost is replaced in tests.
var scanHost scan.Host

type (
	armyScanPlanMsg struct {
		plan scan.Plan
		err  error
	}
	armyScanCacheMsg struct {
		c   scan.Cache
		err error
	}
	armyScanTickMsg struct{ run *scanRun }
	armyScanDoneMsg struct {
		run *scanRun
		err error
	}
)

// ScreenTitle implements Addressed: a scan goes on after a tab switch.
func (armyScanPlanMsg) ScreenTitle() string  { return "ARMY" }
func (armyScanCacheMsg) ScreenTitle() string { return "ARMY" }
func (armyScanTickMsg) ScreenTitle() string  { return "ARMY" }
func (armyScanDoneMsg) ScreenTitle() string  { return "ARMY" }

func readScan() tea.Msg {
	c, err := scan.Load(scan.CachePath())
	return armyScanCacheMsg{c, err}
}

// askScan opens the Scan view and prepares the consent question.
func (v *armyWorkers) askScan() tea.Cmd {
	v.view, v.scroll = avScan, 0
	if v.scan.run != nil || v.scan.asking {
		return readScan
	}
	v.scan.asking, v.scan.note = true, ""
	return func() tea.Msg {
		c, _ := scan.Load(scan.CachePath()) // only for the estimates
		p, err := scanHost.MakePlan(nil, c)
		return armyScanPlanMsg{p, err}
	}
}

func (s *armyScan) stop() {
	if s.run != nil {
		s.run.cancel()
	}
}

func scanTick(r *scanRun) tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return armyScanTickMsg{r} })
}

func (v *armyWorkers) scanMsg(msg tea.Msg) tea.Cmd {
	s := &v.scan
	switch msg := msg.(type) {
	case armyScanPlanMsg:
		s.asking = false
		switch {
		case msg.err != nil:
			s.note = "scan: " + msg.err.Error()
		case v.view == avScan && v.ask == nil: // else the user moved on
			s.consent = &scanConsent{plan: msg.plan, off: map[string]bool{}}
		}
		return readScan
	case armyScanCacheMsg:
		s.cache, s.err = &msg.c, ""
		if msg.err != nil {
			s.err = "scan results: " + msg.err.Error()
		}
	case armyScanTickMsg:
		if s.run != nil && s.run == msg.run {
			return scanTick(msg.run)
		}
	case armyScanDoneMsg:
		if s.run != msg.run {
			return nil
		}
		took := scan.Duration(time.Since(s.run.start))
		n, of := s.run.p.Root.Load(), len(s.run.plan.Roots)
		s.run.cancel()
		s.run = nil
		switch {
		case msg.err == nil:
			s.note = fmt.Sprintf("scan finished in %s", took)
		case errors.Is(msg.err, context.Canceled):
			s.note = fmt.Sprintf("scan stopped after %s: %d of %d disks done, the rest keeps its older results", took, n, of)
		default:
			s.note = "scan: " + msg.err.Error()
		}
		return readScan
	}
	return nil
}

// consentKey: only y starts, and only what is ticked.
func (v *armyWorkers) consentKey(k string) tea.Cmd {
	c := v.scan.consent
	switch k {
	case "up", "k":
		c.cur = max(0, c.cur-1)
	case "down", "j":
		c.cur = min(len(c.plan.Roots)-1, c.cur+1)
	case " ":
		p := c.plan.Roots[c.cur].Path
		c.off[p] = !c.off[p]
	case "esc", "n", "q":
		v.scan.consent = nil
	case "y":
		plan := c.selected()
		if len(plan.Roots) == 0 {
			return nil
		}
		v.scan.consent, v.scroll = nil, 0
		return v.startScan(plan)
	}
	return nil
}

func (v *armyWorkers) startScan(plan scan.Plan) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	r := &scanRun{plan: plan, start: time.Now(), cancel: cancel}
	v.scan.run = r
	path := scan.CachePath()
	return tea.Batch(func() tea.Msg {
		return armyScanDoneMsg{r, scan.Run(ctx, plan, &r.p, func(res scan.RootResult) error { return scan.Save(path, res) })}
	}, scanTick(r))
}

func (v *armyWorkers) scanView(s ui.Styles, filter string, w, h int) string {
	if v.scan.consent != nil {
		return v.scan.consent.view(s, w, h)
	}
	head := ""
	switch r := v.scan.run; {
	case v.scan.asking:
		head = s.Dim.Render("looking up the mounted disks…") + "\n\n"
	case r != nil:
		i := min(int(r.p.Root.Load()), len(r.plan.Roots)-1)
		head = s.Accent.Render(fmt.Sprintf("scanning %d/%d %s", i+1, len(r.plan.Roots), scan.Clean(r.plan.Roots[i].Path))) +
			fmt.Sprintf("  %d entries  %d found  %s of %s", r.p.Entries.Load(), r.p.Found.Load(), scan.Duration(time.Since(r.start)), r.plan.ETAText()) + "\n" +
			s.Dim.Render(trunc(scan.Clean(r.p.Dir()), max(1, w))) + "\n\n"
	case v.scan.note != "":
		head = s.Silver.Render(v.scan.note) + "\n\n"
	}
	if v.scan.err != "" {
		head = s.Danger.Render(v.scan.err) + "\n" + head
	}
	body := ""
	switch {
	case v.scan.cache == nil:
		body = s.Dim.Render("loading…")
	case len(v.scan.cache.Roots) == 0:
		body = s.Header.Render("no scan yet") + "\n\nPress " + s.Highlight.Render("s") +
			" to look for AI tools, harnesses, models, sessions and key names on every mounted disk.\n" +
			s.Dim.Render("It lists the disks and the expected time first and starts only after y.")
	default:
		body = v.scan.results(s, filter, v.all)
	}
	return head + v.window(body, max(1, h-strings.Count(head, "\n")))
}

// view keeps the question on top, so a long list of disks cannot push it out.
func (c *scanConsent) view(s ui.Styles, w, h int) string {
	sel := c.selected()
	q := "Nothing is selected."
	if len(sel.Roots) > 0 {
		q = fmt.Sprintf("Scan these %d disks now? Expected: %s.", len(sel.Roots), sel.ETAText())
	}
	head := s.Accent.Bold(true).Render(q) + "  " + s.Highlight.Render("y") + " start  " + s.Highlight.Render("esc") + " cancel\n"
	for _, l := range scan.Promise {
		head += s.Dim.Render(l) + "\n"
	}
	head += "\n"
	rows := [][]string{}
	for i, r := range c.plan.Roots {
		box, cur := "[x]", " "
		if c.off[r.Path] {
			box = "[ ]"
		}
		if i == c.cur {
			cur = "▶"
		}
		rows = append(rows, append([]string{cur + box}, r.Row()...))
	}
	lines := strings.Split(strings.TrimRight(s.Table(append([]string{""}, scan.RowHead...), rows, map[int]bool{3: true, 4: true}), "\n"), "\n")
	hdr := len(lines) - len(rows)
	room := max(1, h-strings.Count(head, "\n")-hdr)
	from := max(0, min(c.cur-room+1, len(rows)-room))
	body := append(append([]string{}, lines[:hdr]...), lines[hdr+from:min(len(lines), hdr+from+room)]...)
	return head + strings.Join(body, "\n")
}
