package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	armycli "github.com/Szmelc-INC/Agentic/internal/army/cli"
	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
	armytui "github.com/Szmelc-INC/Agentic/internal/army/tui"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
)

const (
	avProviders = iota
	avRoster
	avQuota
	avPlan
	avEvents
	avScan
	avCount
)

var armyViews = [avCount]string{"Providers", "Roster", "Quota", "Plan", "Events", "Scan"}

// armyWorkers holds the ARMY tab's views of the worker roster and the shared
// quota ledger (the one `army take` writes, not the provider ledger), and the
// job planner (army_plan.go). It draws with the renderers of `army tui` and
// reads files only while one of these views is on screen.
type armyWorkers struct {
	view   int
	active bool
	sel    int // roster: index into the filtered workers
	scroll int
	page   int // body height of the last frame
	all    bool
	data   *armyLoadMsg      // nil until the first load landed
	cards  map[string]string // rendered worker cards, dropped on every load
	armyPlan
	scan armyScan // army_scan.go
}

// armyLoadMsg is one read of the config, roster, quota ledger and events.
type armyLoadMsg struct {
	d   armytui.Deps
	st  *quota.State
	evs []quota.Event
	err error // with st set: a warning, the views still work
}

// ScreenTitle implements Addressed: a load may land after a tab switch.
func (armyLoadMsg) ScreenTitle() string { return "ARMY" }

func readArmy() tea.Msg {
	var m armyLoadMsg
	if m.d, m.err = armycli.TUIDeps(); m.err != nil {
		return m
	}
	if m.st, m.err = m.d.View(); m.st == nil {
		return m
	}
	evs, err := quota.ReadEvents(quota.EventsPath(m.d.Cfg.Ledger))
	if m.evs = evs; err != nil {
		m.err = err
	}
	return m
}

func (v *armyWorkers) load() tea.Cmd {
	if !v.active || v.view == avProviders || v.view == avPlan {
		return nil
	}
	if v.view == avScan {
		return readScan
	}
	return readArmy
}

func (v *armyWorkers) loaded(m armyLoadMsg) { v.data, v.cards = &m, map[string]string{} }

func (v *armyWorkers) key(k string) tea.Cmd {
	page := max(1, v.page/2)
	switch k {
	case "left", "[", "h":
		return v.show(v.view + avCount - 1)
	case "right", "]", "l":
		return v.show(v.view + 1)
	case "p":
		v.openAsk()
	case "s":
		return v.askScan()
	case "x":
		v.scan.stop()
	case "a":
		v.all = !v.all
	case "up", "k":
		v.move(-1)
	case "down", "j":
		v.move(1)
	case "home", "g":
		v.sel, v.scroll = 0, 0
	case "end", "G":
		v.move(1 << 20) // clamped when drawn
	case "K", "shift+up":
		v.scroll = max(0, v.scroll-1)
	case "J", "shift+down":
		v.scroll++
	case "pgup":
		v.scroll = max(0, v.scroll-page)
	case "pgdown":
		v.scroll += page
	}
	return nil
}

func (v *armyWorkers) show(view int) tea.Cmd {
	v.view, v.scroll = view%avCount, 0
	return v.load()
}

// move steps the selection in the roster and scrolls elsewhere.
func (v *armyWorkers) move(d int) {
	if v.view == avRoster {
		v.sel, v.scroll = max(0, v.sel+d), 0
		return
	}
	v.scroll = max(0, v.scroll+d)
}

func (v *armyWorkers) strip(s ui.Styles) string {
	parts := []string{s.Header.Render("ARMY") + " "}
	for i, n := range armyViews {
		if i == v.view {
			parts = append(parts, s.Accent.Bold(true).Render("["+n+"]"))
		} else {
			parts = append(parts, s.Silver.Render(" "+n+" "))
		}
	}
	return strings.Join(parts, "")
}

func (v *armyWorkers) render(s ui.Styles, filter string, w, h int) string {
	v.page = h
	switch {
	case v.view == avPlan: // needs neither the loaded files nor a healthy roster
		return v.planView(s, w, h)
	case v.view == avScan:
		return v.scanView(s, filter, w, h)
	case v.data == nil:
		return s.Dim.Render("loading…")
	case v.data.st == nil:
		return s.Danger.Render("army: "+v.data.err.Error()) + "\n" + s.Dim.Render("fix the file, then r reloads")
	}
	warn := ""
	if v.data.err != nil {
		warn = s.Danger.Render("army: "+v.data.err.Error()) + "\n"
		h = max(1, h-1)
	}
	return warn + v.body(s, filter, w, h)
}

func (v *armyWorkers) body(s ui.Styles, filter string, w, h int) string {
	d, st := v.data.d, v.data.d.Styles
	now := d.Now()
	switch v.view {
	case avRoster:
		var ws []roster.Worker
		for _, wk := range d.Roster.Workers {
			if contains(filter, wk.Name, wk.Title, wk.Kind, wk.Tier, wk.Status) {
				ws = append(ws, wk)
			}
		}
		if len(ws) == 0 && filter != "" {
			return s.Dim.Render("no worker matches the filter")
		}
		return armytui.RosterView(st, ws, &v.sel, &v.scroll, v.cards, now, d.Loc, w, h)
	case avQuota:
		var rows []quota.Row
		for _, r := range v.data.st.Rows(d.Roster, "", now, d.Loc) {
			if contains(filter, r.Worker, r.Key, r.Bucket, r.State) {
				rows = append(rows, r)
			}
		}
		// the table's own note names the CLI flag; here the key does it
		table := strings.Replace(d.Status(st, rows, now, v.all), "hidden: --all", "hidden (a: all)", 1)
		return v.window(s.Header.Render("shared quota ledger")+s.Dim.Render("  "+d.Cfg.Ledger)+"\n\n"+table, h)
	}
	var evs []quota.Event
	for _, e := range v.data.evs {
		if contains(filter, e.Worker, e.Key, e.Bucket, e.Op, e.Reason) {
			evs = append(evs, e)
		}
	}
	if len(evs) == 0 && filter != "" {
		return s.Dim.Render("no event matches the filter")
	}
	return v.window(armytui.EventsView(st, evs, d.Loc, w), h)
}

// window cuts txt to h lines at the clamped scroll offset.
func (v *armyWorkers) window(txt string, h int) string {
	lines := strings.Split(strings.TrimRight(txt, "\n"), "\n")
	v.scroll = max(0, min(v.scroll, len(lines)-h))
	return strings.Join(lines[v.scroll:min(len(lines), v.scroll+h)], "\n")
}
