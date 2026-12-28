package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Szmelc-INC/Agentic/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic/internal/army"
	"github.com/Szmelc-INC/Agentic/internal/provider"
)

func init() { RegisterScreen(50, func() Screen { return &armyScreen{store: army.Store{}} }) }

// armyScreen is the ARMY tab. Its first view, providers, shows every provider's windows and state, the work
// queue derived from the session boards, and the newest ledger error.
// Each fresh Report is merged into the ledger, like `agentic army status`.
// The other views (army_workers.go) are those of `army tui`.
type armyScreen struct {
	env     Env
	store   army.Store
	filter  string
	lastErr army.LastError
	ledgErr string
	workers armyWorkers // the roster, quota, plan and events views
}

func (a *armyScreen) Configure(e Env)    { a.env = e }
func (a *armyScreen) SetFilter(f string) { a.filter, a.workers.sel, a.workers.scroll = f, 0, 0 }
func (a *armyScreen) Title() string      { return "ARMY" }
func (a *armyScreen) Keys() []Key {
	if a.workers.ask != nil {
		return []Key{{"enter", "size the job"}, {"esc", "cancel"}}
	}
	if a.workers.scan.consent != nil {
		return []Key{{"y", "start the scan"}, {"space", "disk on/off"}, {"↑/↓", "disk"}, {"esc", "cancel"}}
	}
	ks := []Key{{"←/→", "view"}, {"p", "plan a job"}, {"s", "scan"}}
	if a.workers.scan.run != nil {
		ks = append(ks, Key{"x", "stop"})
	}
	switch a.workers.view {
	case avRoster:
		ks = append(ks, Key{"↑/↓", "worker"}, Key{"J/K", "scroll card"})
	case avQuota:
		ks = append(ks, Key{"↑/↓", "scroll"}, Key{"a", "all limits"})
	case avPlan:
		ks = append(ks, Key{"↑/↓", "scroll"}, Key{"a", "all"})
	case avScan:
		ks = append(ks, Key{"↑/↓", "scroll"}, Key{"a", "every path"}, Key{"/", "filter"})
	case avEvents:
		ks = append(ks, Key{"↑/↓", "scroll"})
	default:
		return append(ks, Key{"r", "re-probe all providers"}, Key{"/", "filter providers"})
	}
	return ks
}

// Captures: the open path prompt and the scan's consent question take every
// key (q, digits, / …).
func (a *armyScreen) Captures(string) bool {
	return a.workers.ask != nil || a.workers.scan.consent != nil
}

// SetActive: showing the tab reloads the open workers view.
func (a *armyScreen) SetActive(on bool) tea.Cmd {
	a.workers.active = on
	return a.workers.load()
}

func (a *armyScreen) Update(msg tea.Msg, r *state.Report) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case ReportMsg:
		if r != nil && len(r.Providers) > 0 {
			l, err := a.store.Update(r.Providers)
			a.ledgErr = ""
			if err != nil {
				a.ledgErr = "ledger: " + err.Error()
			}
			a.lastErr = l.LastError()
		}
		return a, a.workers.load()
	case armyLoadMsg:
		a.workers.loaded(msg)
	case armyPlanMsg:
		a.workers.planned(msg)
	case armyScanPlanMsg, armyScanCacheMsg, armyScanTickMsg, armyScanDoneMsg:
		return a, a.workers.scanMsg(msg)
	case tea.KeyMsg:
		if a.workers.ask != nil {
			return a, a.workers.askKey(msg)
		}
		if a.workers.scan.consent != nil {
			return a, a.workers.consentKey(msg.String())
		}
		return a, a.workers.key(msg.String())
	}
	return a, nil
}

func (a *armyScreen) View(r *state.Report, w, h int) string {
	s := a.env.St
	var b strings.Builder
	b.WriteString(a.workers.strip(s) + "\n\n")
	if a.workers.view != avProviders {
		return clip(b.String()+a.workers.render(s, a.filter, w, max(1, h-2)), w, h)
	}
	if r == nil {
		return b.String() + s.Dim.Render("loading…")
	}
	rows := [][]string{}
	for _, p := range r.Providers {
		if !contains(a.filter, p.Provider, p.Kind, p.State) {
			continue
		}
		names, used, resets := []string{}, []string{}, []string{}
		for _, win := range p.Windows {
			names = append(names, win.Name)
			if win.Used < 0 || win.Origin != provider.OriginMeasured && win.Origin != provider.OriginEstimated {
				used = append(used, "?")
			} else {
				used = append(used, fmt.Sprintf("%.0f", win.Used*100))
			}
			if !win.ResetAt.IsZero() {
				resets = append(resets, win.ResetAt.Local().Format("15:04"))
			}
		}
		rows = append(rows, []string{providerStyle(s, p.Provider).Render(p.Provider), p.Kind, orDash(strings.Join(names, " / ")),
			orDash(strings.Join(used, "/")), orDash(firstOf(resets)), a.state(p.State), p.Source})
	}
	b.WriteString(s.Table([]string{"PROVIDER", "KIND", "WINDOW", "USED%", "RESETS", "STATE", "SOURCE"}, rows,
		map[int]bool{3: true}))
	for _, p := range r.Providers {
		if p.Err != "" && contains(a.filter, p.Provider) {
			b.WriteString(s.Danger.Render("  "+p.Provider+": "+p.Err) + "\n")
		}
	}
	q := army.FromSessions(r.Sessions)
	fmt.Fprintf(&b, "\n%s %d waiting  %d gated  %d running", s.Header.Render("queue"), len(q.Waiting), len(q.Gated), len(q.Running))
	if a.lastErr.Provider != "" {
		fmt.Fprintf(&b, "  %s", s.Dim.Render(fmt.Sprintf("last error: %s %s (%s)", a.lastErr.Provider,
			trunc(a.lastErr.Error, 60), ago(a.lastErr.At, r.At))))
	}
	b.WriteString("\n")
	for _, it := range q.Running {
		fmt.Fprintf(&b, "  %s %s %s\n", s.Accent.Render("▶ "+orDash(it.Runner)), it.ID, s.Silver.Render(trunc(it.Task.Task, 60)))
	}
	for _, it := range q.Waiting {
		fmt.Fprintf(&b, "  %s %s %s\n", s.Dim.Render("· "+orDash(it.Runner)), it.ID, trunc(it.Task.Task, 60))
	}
	if a.ledgErr != "" {
		b.WriteString(s.Danger.Render(a.ledgErr) + "\n")
	}
	return clip(b.String(), w, h)
}

func (a *armyScreen) state(st string) string {
	switch st {
	case provider.StateOK:
		return a.env.St.Accent.Render(st)
	case provider.StateDown, provider.StateLimited:
		return a.env.St.Danger.Render(st)
	}
	return a.env.St.Silver.Render(st)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func firstOf(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return xs[0]
}
