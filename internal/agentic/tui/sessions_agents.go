package tui

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Szmelc-INC/Agentic/internal/agentsess"
)

// The Sessions tab opens on every agent's sessions (agentsess); `b` flips to
// the .sessions/ boards of the project. Discovery runs in the background
// when the tab becomes visible (again after agentsStale) or on `R`.

const agentsStale = time.Minute

// discoverAgents is replaced in tests.
var discoverAgents = func() ([]agentsess.Session, error) { return agentsess.Discover(agentsess.Options{}) }

// harnessCycle is the order `t` steps through ("" = all).
var harnessCycle = append(append([]string{""}, agentsess.Names()...), agentsess.KindCentrala, agentsess.KindAutopilot)

type agentsMsg struct {
	list []agentsess.Session
	err  error
}

func (agentsMsg) ScreenTitle() string { return "Sessions" }

type agentsRanMsg struct{ err error }

func (agentsRanMsg) ScreenTitle() string { return "Sessions" }

type agentsView struct {
	list    []agentsess.Session
	err     error
	at      time.Time
	loading bool
	cursor  int
	harness string // "" = all
	confirm string // key of a live session the user was warned about
	flash   string
	flashE  bool
	opener  agentsess.Opener
	detach  func(*exec.Cmd) error
	now     func() time.Time
}

func (s *sessionsScreen) SetActive(active bool) tea.Cmd {
	a := &s.ag
	if !active || a.loading || (!a.at.IsZero() && a.clock().Sub(a.at) < agentsStale) {
		return nil
	}
	return s.loadAgents()
}

func (s *sessionsScreen) loadAgents() tea.Cmd {
	s.ag.loading = true
	return func() tea.Msg {
		l, err := discoverAgents()
		return agentsMsg{l, err}
	}
}

func (a *agentsView) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (s *sessionsScreen) agentsVisible() []agentsess.Session {
	a := &s.ag
	var out []agentsess.Session
	for _, ss := range a.list {
		if a.harness != "" && ss.Harness != a.harness && ss.Kind != a.harness {
			continue
		}
		if ss.Match(s.filter) {
			out = append(out, ss)
		}
	}
	return out
}

func (s *sessionsScreen) agentsKeys() []Key {
	return []Key{{"enter", "resume (new window)"}, {"o", "resume here"}, {"t", "harness"}, {"R", "rescan"},
		{"b", "boards"}, {"↑/↓ j/k", "select"}}
}

func (s *sessionsScreen) agentsUpdate(msg tea.Msg) (Screen, tea.Cmd) {
	a := &s.ag
	switch msg := msg.(type) {
	case agentsMsg:
		a.list, a.err, a.loading, a.at = msg.list, msg.err, false, a.clock()
		if n := len(s.agentsVisible()); a.cursor >= n {
			a.cursor = max(0, n-1)
		}
	case agentsRanMsg:
		if msg.err != nil {
			a.flash, a.flashE = msg.err.Error(), true
		}
		return s, s.loadAgents()
	case tea.KeyMsg:
		vis := s.agentsVisible()
		page := max(1, s.height-4)
		last := max(0, len(vis)-1)
		switch msg.String() {
		case "up", "k":
			a.cursor = max(0, a.cursor-1)
		case "down", "j":
			a.cursor = min(last, a.cursor+1)
		case "pgup":
			a.cursor = max(0, a.cursor-page)
		case "pgdown":
			a.cursor = min(last, a.cursor+page)
		case "home", "g":
			a.cursor = 0
		case "end", "G":
			a.cursor = last
		case "t":
			for i, h := range harnessCycle {
				if h == a.harness {
					a.harness = harnessCycle[(i+1)%len(harnessCycle)]
					break
				}
			}
			a.cursor, a.confirm = 0, ""
		case "R": // r is the core's report refresh
			if !a.loading {
				return s, s.loadAgents()
			}
		case "enter", "o":
			if a.cursor < len(vis) {
				return s, s.openAgent(vis[a.cursor], msg.String() == "o")
			}
		}
		if k := msg.String(); k != "enter" && k != "o" {
			a.confirm = ""
		}
	}
	return s, nil
}

// openAgent resumes ss in its harness. A live session is only opened after a
// second enter (a second window next to the running one; nothing is stopped).
func (s *sessionsScreen) openAgent(ss agentsess.Session, here bool) tea.Cmd {
	a := &s.ag
	a.flash, a.flashE = "", false
	if ss.Running(a.clock()) && a.confirm != ss.Key() && !(ss.Harness == agentsess.Wrapi || ss.Harness == agentsess.Local) {
		a.confirm = ss.Key()
		a.flash, a.flashE = ss.Label()+" "+ss.ID+" looks live: press again to open it in a second window", true
		return nil
	}
	a.confirm = ""
	o := a.opener
	if here {
		o.Mode = agentsess.ModeHere
	}
	c, mode, err := o.Command(ss)
	if err != nil {
		a.flash, a.flashE = err.Error(), true
		return nil
	}
	if mode == agentsess.ModeHere {
		return tea.ExecProcess(c, func(err error) tea.Msg { return agentsRanMsg{err} })
	}
	detach := a.detach
	if detach == nil {
		detach = agentsess.Detach
	}
	if err := detach(c); err != nil {
		a.flash, a.flashE = err.Error(), true
		return nil
	}
	a.flash = "opened " + ss.Key() + " in a new " + mode + " window"
	return nil
}

func (s *sessionsScreen) agentsView(w, h int) string {
	st, a := s.env.St, &s.ag
	if a.list == nil {
		if a.loading || a.at.IsZero() {
			return st.Dim.Render("scanning agent sessions…")
		}
		msg := "no agent sessions found"
		if a.err != nil {
			msg += ": " + a.err.Error()
		}
		return st.Dim.Render(msg)
	}
	var b strings.Builder
	// header: per-harness counts in their colors, the harness filter, the flash
	counts := map[string]int{}
	for _, ss := range a.list {
		counts[ss.Harness]++
	}
	var parts []string
	for _, n := range agentsess.Names() {
		if c := counts[n]; c > 0 {
			parts = append(parts, providerStyle(st, n).Render(n)+" "+itoa(c))
		}
	}
	head := "  " + strings.Join(parts, st.Dim.Render(" · "))
	if a.harness != "" {
		head += st.Dim.Render("   harness: ") + providerStyle(st, a.harness).Render(a.harness)
	}
	if a.loading {
		head += st.Dim.Render("   rescanning…")
	}
	b.WriteString(trunc(head, w) + "\n")
	vis := s.agentsVisible()
	if len(vis) == 0 {
		b.WriteString(st.Dim.Render("  no session matches") + "\n")
		b.WriteString(s.agentsFlash(w))
		return b.String()
	}
	now := a.clock()
	home, _ := os.UserHomeDir()
	tw := max(16, (w-40)*3/5)
	cw := max(10, w-40-tw)
	rows := make([][]string, len(vis))
	for i, ss := range vis {
		live := ""
		if ss.Running(now) {
			live = st.Accent.Bold(true).Render("●")
		}
		cwd := ss.Cwd
		if home != "" && strings.HasPrefix(cwd, home) {
			cwd = "~" + cwd[len(home):]
		}
		rows[i] = []string{providerStyle(st, ss.Harness).Render(ss.Label()), ago(ss.Updated, now), live,
			trunc(ss.Title, tw), st.Dim.Render(trunc(cwd, cw))}
	}
	lines := strings.Split(strings.TrimRight(st.Table([]string{"HARNESS", "UPDATED", "", "TITLE", "CWD"}, rows, nil), "\n"), "\n")
	thead, body := lines[:2], lines[2:]
	room := max(1, h-5) // counts + table header 2 + position + flash
	top := 0
	if a.cursor >= room {
		top = a.cursor - room + 1
	}
	end := min(len(body), top+room)
	b.WriteString("  " + thead[0] + "\n  " + thead[1] + "\n")
	for i := top; i < end; i++ {
		mark := "  "
		if i == a.cursor {
			mark = st.Accent.Bold(true).Render("▸ ")
		}
		b.WriteString(mark + body[i] + "\n")
	}
	pos := fmt.Sprintf("  %d/%d", a.cursor+1, len(vis))
	if a.cursor < len(vis) {
		pos += "  " + vis[a.cursor].Key()
	}
	b.WriteString(st.Dim.Render(trunc(pos, w)) + "\n")
	b.WriteString(s.agentsFlash(w))
	return strings.TrimRight(b.String(), "\n")
}

func (s *sessionsScreen) agentsFlash(w int) string {
	a := &s.ag
	switch {
	case a.flash == "":
		return ""
	case a.flashE:
		return s.env.St.Danger.Render(trunc("  "+a.flash, w))
	}
	return s.env.St.Accent.Render(trunc("  "+a.flash, w))
}
