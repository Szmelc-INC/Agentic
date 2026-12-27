// Package tui is `army tui`, modeled on ULTIMATE-TUI: tabs, a status bar with
// key chips, an F1 help overlay rendered by glamour and a `:` command palette.
package tui

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	gansi "github.com/charmbracelet/glamour/ansi"
	gstyles "github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/Szmelc-INC/Agentic/internal/army/config"
	"github.com/Szmelc-INC/Agentic/internal/army/plan"
	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
	"github.com/Szmelc-INC/Agentic/internal/army/ui"

	"github.com/Szmelc-INC/Agentic/internal/selfexe"
)

// Deps is what the TUI needs from the CLI layer (renderers are passed in to
// keep one implementation of every table).
type Deps struct {
	Cfg      config.Config
	Styles   ui.Styles
	Roster   roster.Roster
	Loc      *time.Location
	Now      func() time.Time
	View     func() (*quota.State, error)
	Status   func(ui.Styles, []quota.Row, time.Time, bool) string
	PlanText func(ui.Styles, plan.Plan, bool) string
}

type tab int

const (
	tabRoster tab = iota
	tabLedger
	tabPlan
	tabEvents
	tabCount
)

var tabNames = []string{"roster", "ledger", "plan", "events"}

// commands is the palette registry.
var commands = []struct{ name, args, desc string }{
	{"plan", "PATH… [--lines] [--lang pl] [--levels N] [--deadline 12h] [--private] [--allow-unknown]", "size a job"},
	{"show", "WORKER", "open a worker's card"},
	{"roster", "", "roster tab"},
	{"ledger", "", "ledger tab"},
	{"events", "", "events tab"},
	{"all", "", "toggle untouched limits / skipped workers"},
	{"reload", "", "reload the ledger now"},
	{"help", "", "toggle the help overlay"},
	{"quit", "", "leave"},
}

const helpMD = `# army

Sizes bulk AI jobs to the workers and keeps **one shared quota ledger** (compute/ARMY.md as a tool).

## Keys

| key | action |
|---|---|
| ` + "`tab` / `shift+tab`, `1`-`4`" + ` | switch tab |
| ` + "`↑` `↓` / `k` `j`" + ` | pick a worker (roster) or scroll |
| ` + "`pgup` `pgdn`, `shift+↑` `shift+↓`" + ` | scroll the right pane / page |
| ` + "`p`" + ` | start a plan: opens ` + "`:plan `" + ` |
| ` + "`a`" + ` | all: untouched limits, skipped workers |
| ` + "`r`" + ` | reload the ledger |
| ` + "`:`" + ` | command palette (` + "`tab`" + ` completes) |
| ` + "`F1` / `?`" + ` | this help |
| ` + "`esc`" + ` | close overlay / palette |
| ` + "`q` / `ctrl+c`" + ` | quit |

## Palette

` + "`plan PATH… [flags]`" + ` · ` + "`show WORKER`" + ` · ` + "`roster` `ledger` `events`" + ` · ` + "`all` `reload` `help` `quit`" + `

## Words

- **scarce unit**: the limit that ends the job first (requests/day, tokens/minute, wall-clock).
- **pack**: items per request. Capped at 8 until a bigger pack is proven.
- **quota** in a plan: requests left now and per day, from the ledger.
- **closed**: the provider refused (429); the bucket stays shut until the time shown.

Scripts ask before every call: ` + "`key=$(army take gemini gemini-3.8-flash)`" + `, and report refusals:
` + "`army mark gemini/3 gemini-3.8-flash --retry-after 41s`" + `.
`

type (
	tickMsg time.Time
	loadMsg struct {
		st  *quota.State
		evs []quota.Event
		err error
	}
	planMsg struct {
		p    plan.Plan
		line string
		err  error
	}
)

// Model is the bubbletea model.
type Model struct {
	d       Deps
	s       ui.Styles
	w, h    int
	tab     tab
	sel     int
	scroll  int
	all     bool
	help    bool
	palette bool
	input   textinput.Model
	note    string
	err     error
	st      *quota.State
	evs     []quota.Event
	loaded  time.Time
	plan    *plan.Plan
	planArg string
	busy    bool
	cards   map[string]string // rendered worker cards by name@width
	helpTxt string
	helpW   int
}

// New builds a model.
func New(d Deps) *Model {
	in := textinput.New()
	in.Prompt = ":"
	in.Placeholder = "command (tab completes)"
	in.CharLimit = 400
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Model{d: d, s: d.Styles, input: in, cards: map[string]string{}}
}

// Run starts the TUI.
func Run(m *Model) error {
	_, err := selfexe.Run(m, tea.WithAltScreen())
	return err
}

func (m *Model) load() tea.Cmd {
	view, path := m.d.View, quota.EventsPath(m.d.Cfg.Ledger)
	return func() tea.Msg {
		st, err := view()
		if err != nil {
			return loadMsg{err: err}
		}
		evs, err := quota.ReadEvents(path)
		return loadMsg{st, evs, err}
	}
}

func tick() tea.Cmd { return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) }) }

// Init loads data and starts the clock.
func (m *Model) Init() tea.Cmd { return tea.Batch(m.load(), tick()) }

// Update handles messages.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return m, nil
	case tickMsg:
		cmds := []tea.Cmd{tick()}
		if time.Since(m.loaded) >= 5*time.Second {
			m.loaded = time.Now()
			cmds = append(cmds, m.load())
		}
		return m, tea.Batch(cmds...)
	case loadMsg:
		m.st, m.evs, m.err = msg.st, msg.evs, msg.err
		return m, nil
	case planMsg:
		m.busy = false
		if msg.err != nil {
			m.err = msg.err
			return m, nil
		}
		p := msg.p
		m.plan, m.planArg, m.err, m.tab, m.scroll = &p, msg.line, nil, tabPlan, 0
		m.note = fmt.Sprintf("planned %d items", p.Input.Items)
		return m, nil
	case tea.MouseMsg:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.scroll = max(0, m.scroll-3)
		case tea.MouseButtonWheelDown:
			m.scroll += 3
		}
		return m, nil
	case tea.KeyMsg:
		if m.palette {
			return m.paletteKey(msg)
		}
		return m.navKey(msg)
	}
	return m, nil
}

func (m *Model) navKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "esc":
		m.help, m.note = false, ""
	case "f1", "?":
		m.help = !m.help
	case ":":
		return m, m.openPalette("")
	case "p":
		return m, m.openPalette("plan ")
	case "tab":
		m.tab, m.scroll = (m.tab+1)%tabCount, 0
	case "shift+tab":
		m.tab, m.scroll = (m.tab+tabCount-1)%tabCount, 0
	case "1", "2", "3", "4":
		m.tab, m.scroll = tab(k.String()[0]-'1'), 0
	case "up", "k":
		if m.tab == tabRoster {
			m.sel, m.scroll = max(0, m.sel-1), 0
		} else {
			m.scroll = max(0, m.scroll-1)
		}
	case "down", "j":
		if m.tab == tabRoster {
			m.sel, m.scroll = min(len(m.d.Roster.Workers)-1, m.sel+1), 0
		} else {
			m.scroll++
		}
	case "shift+up", "pgup":
		m.scroll = max(0, m.scroll-max(1, m.h/2))
	case "shift+down", "pgdown":
		m.scroll += max(1, m.h/2)
	case "home", "g":
		m.sel, m.scroll = 0, 0
	case "end", "G":
		if m.tab == tabRoster {
			m.sel = len(m.d.Roster.Workers) - 1
		}
	case "a":
		m.all = !m.all
		m.note = map[bool]string{true: "showing everything", false: "untouched rows hidden"}[m.all]
	case "r":
		m.loaded, m.note = time.Now(), "reloaded"
		return m, m.load()
	}
	return m, nil
}

func (m *Model) openPalette(v string) tea.Cmd {
	m.palette, m.help = true, false
	m.input.SetValue(v)
	m.input.CursorEnd()
	return m.input.Focus()
}

func (m *Model) paletteKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc", "ctrl+c":
		m.palette = false
		m.input.Blur()
		return m, nil
	case "tab":
		f := strings.Fields(m.input.Value())
		if len(f) <= 1 && !strings.HasSuffix(m.input.Value(), " ") {
			if c := matches(m.input.Value()); len(c) > 0 {
				m.input.SetValue(c[0] + " ")
			}
		} else if len(f) >= 1 && f[0] == "show" {
			pre := ""
			if len(f) == 2 {
				pre = f[1]
			}
			for _, w := range m.d.Roster.Workers {
				if strings.HasPrefix(w.Name, pre) {
					m.input.SetValue("show " + w.Name)
					break
				}
			}
		}
		m.input.CursorEnd()
		return m, nil
	case "enter":
		m.palette = false
		m.input.Blur()
		return m, m.run(m.input.Value())
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return m, cmd
}

func matches(prefix string) []string {
	prefix = strings.TrimSpace(prefix)
	var out []string
	for _, c := range commands {
		if strings.HasPrefix(c.name, prefix) {
			out = append(out, c.name)
		}
	}
	return out
}

// run executes a palette command line.
func (m *Model) run(line string) tea.Cmd {
	f := strings.Fields(line)
	if len(f) == 0 {
		return nil
	}
	name := f[0]
	if c := matches(name); len(c) == 1 {
		name = c[0]
	}
	m.note, m.err = "", nil
	switch name {
	case "plan":
		if len(f) < 2 {
			m.note = "usage: plan PATH… [--lines] [--lang pl] [--levels N] [--deadline 12h] [--private] [--allow-unknown]"
			return nil
		}
		m.busy, m.note = true, "planning…"
		return m.planCmd(f[1:], line)
	case "show":
		if len(f) < 2 {
			m.note = "usage: show WORKER"
			return nil
		}
		for i, w := range m.d.Roster.Workers {
			if w.Name == f[1] {
				m.tab, m.sel, m.scroll = tabRoster, i, 0
				return nil
			}
		}
		m.note = "no worker " + f[1]
	case "roster":
		m.tab = tabRoster
	case "ledger":
		m.tab = tabLedger
	case "events":
		m.tab = tabEvents
	case "all":
		m.all = !m.all
	case "reload", "r":
		m.loaded, m.note = time.Now(), "reloaded"
		return m.load()
	case "help":
		m.help = !m.help
	case "quit", "q":
		return tea.Quit
	default:
		m.note = "unknown command: " + f[0]
	}
	return nil
}

// planCmd parses the small flag set of the palette and plans in the background.
func (m *Model) planCmd(args []string, line string) tea.Cmd {
	cfg := m.d.Cfg
	o := plan.Opts{PromptChars: cfg.PromptChars, AnswerTokens: cfg.AnswerTokens, Levels: 1, Retry: cfg.RetryFactor,
		MaxPack: cfg.MaxPack, MinQuality: cfg.MinQuality, TopShare: cfg.TopShare, Lang: "code"}
	var mo plan.MeasureOpts
	var paths []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch a {
		case "--lines":
			mo.Lines = true
		case "--private":
			o.Private = true
		case "--allow-unknown":
			o.AllowUnknown = true
		case "--paid":
			o.AllowPaid = true
		case "--lang":
			o.Lang = val()
		case "--levels":
			o.Levels, _ = strconv.Atoi(val())
		case "--deadline":
			o.Deadline, _ = time.ParseDuration(val())
		case "--ext":
			mo.Exts = strings.Split(val(), ",")
		default:
			paths = append(paths, config.Expand(a))
		}
	}
	cpt, ok := cfg.CharsPerToken[o.Lang]
	if !ok {
		m.busy, m.note = false, "unknown --lang "+o.Lang
		return nil
	}
	o.CPT = cpt
	view, r, now, loc := m.d.View, m.d.Roster, m.d.Now, m.d.Loc
	return func() tea.Msg {
		in, err := plan.Measure(paths, mo)
		if err != nil {
			return planMsg{err: err}
		}
		st, err := view()
		if err != nil {
			return planMsg{err: err}
		}
		return planMsg{p: plan.Make(in, o, r, st, now(), loc), line: line}
	}
}

// View renders the frame.
func (m *Model) View() string {
	if m.w == 0 {
		return "loading…"
	}
	if m.help {
		return lipgloss.Place(m.w, m.h, lipgloss.Center, lipgloss.Center, m.helpPanel())
	}
	top := m.topBar()
	bottom := m.bottomBar()
	bodyH := max(1, m.h-lipgloss.Height(top)-lipgloss.Height(bottom))
	var body string
	switch m.tab {
	case tabRoster:
		body = m.rosterView(bodyH)
	case tabLedger:
		body = m.scrolled(m.ledgerView(), bodyH)
	case tabPlan:
		body = m.scrolled(m.planView(), bodyH)
	case tabEvents:
		body = m.scrolled(m.eventsView(), bodyH)
	}
	body = lipgloss.NewStyle().Height(bodyH).MaxHeight(bodyH).MaxWidth(m.w).Render(body)
	return top + "\n" + body + "\n" + bottom
}

// scrolled pads and cuts a text to the body height at the scroll offset.
func (m *Model) scrolled(txt string, h int) string {
	txt = lipgloss.NewStyle().Padding(1, 2, 0, 2).Render(txt)
	lines := strings.Split(txt, "\n")
	m.scroll = max(0, min(m.scroll, len(lines)-h))
	end := min(len(lines), m.scroll+h)
	return strings.Join(lines[m.scroll:end], "\n")
}

func (m *Model) topBar() string {
	var tabs []string
	for i, n := range tabNames {
		label := fmt.Sprintf("%d %s", i+1, n)
		if tab(i) == m.tab {
			tabs = append(tabs, m.s.Title.Render(label))
		} else {
			tabs = append(tabs, m.s.Dim.Padding(0, 1).Render(label))
		}
	}
	left := m.s.Bold.Render(" army ") + strings.Join(tabs, "")
	right := m.s.Dim.Render(m.d.Now().In(m.d.Loc).Format("Mon 15:04:05") + " ")
	gap := max(1, m.w-lipgloss.Width(left)-lipgloss.Width(right))
	return left + strings.Repeat(" ", gap) + right
}

func (m *Model) bottomBar() string {
	if m.palette {
		var hints []string
		prefix := ""
		if f := strings.Fields(m.input.Value()); len(f) > 0 {
			prefix = f[0]
		}
		for _, c := range commands {
			if strings.HasPrefix(c.name, prefix) {
				h := m.s.Accent.Render(c.name)
				if c.args != "" && prefix == c.name {
					h += " " + m.s.Silver.Render(c.args)
				}
				hints = append(hints, h+" "+m.s.Dim.Render(c.desc))
			}
		}
		return trimW(m.s.Dim.Render(strings.Join(hints, "  ·  ")), m.w) + "\n" + m.input.View()
	}
	chip := func(k, d string) string {
		return lipgloss.NewStyle().Background(lipgloss.Color(m.s.C.Raised)).Foreground(lipgloss.Color(m.s.C.Silver)).Padding(0, 1).Render(k) + m.s.Dim.Render(" "+d)
	}
	chips := []string{chip("tab", "switch"), chip("↑↓", "move"), chip("p", "plan"), chip("a", "all"), chip(":", "cmd"), chip("F1", "help"), chip("q", "quit")}
	hint := strings.Join(chips, " ")
	left := m.s.Dim.Render(" " + m.note)
	if m.err != nil {
		left = m.s.Danger.Render(" " + m.err.Error())
	}
	if lipgloss.Width(left)+lipgloss.Width(hint) >= m.w {
		hint = strings.Join(chips[len(chips)-3:], " ")
	}
	gap := max(1, m.w-lipgloss.Width(left)-lipgloss.Width(hint))
	return "\n" + trimW(left+strings.Repeat(" ", gap)+hint, m.w)
}

func trimW(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

// ---------------------------------------------------------------- tabs

func (m *Model) rosterView(h int) string {
	ws := m.d.Roster.Workers
	if len(ws) == 0 {
		return m.s.Dim.Render("  empty roster")
	}
	m.sel = max(0, min(m.sel, len(ws)-1))
	now := m.d.Now()
	listW := 26
	for _, w := range ws {
		listW = max(listW, lipgloss.Width(w.Name)+10)
	}
	listW = min(listW, max(20, m.w/3))
	// list, windowed around the selection
	start := max(0, min(m.sel-h/2, len(ws)-h))
	var list []string
	for i := start; i < min(len(ws), start+h); i++ {
		w := ws[i]
		mark := "  "
		name := m.s.Silver.Render(w.Name)
		if ok, _ := w.Usable(now, m.d.Loc); !ok || w.Tier == "skip" {
			name = m.s.Dim.Render(w.Name)
		}
		if i == m.sel {
			mark = m.s.Accent.Render("▌ ")
			name = m.s.Bold.Render(w.Name)
		}
		tier := m.s.Dim.Render(w.Tier)
		if w.Tier == "strong" {
			tier = m.s.Accent.Render(w.Tier)
		}
		row := mark + name
		gap := max(1, listW-lipgloss.Width(row)-lipgloss.Width(tier)-1)
		list = append(list, row+strings.Repeat(" ", gap)+tier)
	}
	left := lipgloss.NewStyle().Width(listW).Render(strings.Join(list, "\n"))
	sep := m.s.Line.Render(strings.Repeat("│\n", max(1, h-1)) + "│")

	cw := max(20, m.w-listW-4)
	card := m.card(ws[m.sel], cw)
	lines := strings.Split(card, "\n")
	m.scroll = max(0, min(m.scroll, len(lines)-h))
	right := strings.Join(lines[m.scroll:min(len(lines), m.scroll+h)], "\n")
	return lipgloss.JoinHorizontal(lipgloss.Top, left, " ", sep, " ", right)
}

func (m *Model) card(w roster.Worker, width int) string {
	key := fmt.Sprintf("%s@%d", w.Name, width)
	if c, ok := m.cards[key]; ok {
		return c
	}
	md := WorkerMarkdown(w)
	out := md
	if txt, err := RenderMarkdown(md, m.s.C, width-2); err == nil {
		out = strings.Trim(txt, "\n")
	}
	m.cards[key] = out
	return out
}

func (m *Model) ledgerView() string {
	if m.st == nil {
		return m.s.Dim.Render("loading the ledger…")
	}
	now := m.d.Now()
	rows := m.st.Rows(m.d.Roster, "", now, m.d.Loc)
	head := m.s.Header.Render("shared ledger") + m.s.Dim.Render("  "+m.d.Cfg.Ledger+"  (a: all · r: reload)") + "\n\n"
	return head + m.d.Status(m.s, rows, now, m.all)
}

func (m *Model) planView() string {
	if m.busy {
		return m.s.Dim.Render("planning…")
	}
	if m.plan == nil {
		return m.s.Header.Render("no plan yet") + "\n\n" +
			"Press " + m.s.Highlight.Render("p") + " and give a path, e.g.\n\n" +
			m.s.Silver.Render("  :plan ~/data/chunks --lang pl --levels 2\n  :plan items.jsonl --lines --deadline 12h\n  :plan notes/ --private") + "\n\n" +
			m.s.Dim.Render("The planner measures the items, sizes every worker and recommends who does what.")
	}
	return m.s.Dim.Render(":"+m.planArg) + "\n\n" + m.d.PlanText(m.s, *m.plan, m.all)
}

func (m *Model) eventsView() string {
	if len(m.evs) == 0 {
		return m.s.Dim.Render("no ledger events yet: scripts write them with `army take` / `army mark`")
	}
	evs := m.evs
	if len(evs) > 200 {
		evs = evs[len(evs)-200:]
	}
	var rows [][]string
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		spent := ""
		if ev.Requests > 0 {
			spent = fmt.Sprintf("%d req", ev.Requests)
		}
		if ev.Tokens > 0 {
			spent += " " + roster.Short(ev.Tokens) + " tok"
		}
		op := ev.Op
		switch op {
		case "take":
			op = m.s.Accent.Render(op)
		case "deny", "mark":
			op = m.s.Danger.Render(op)
		default:
			op = m.s.Silver.Render(op)
		}
		rows = append(rows, []string{ev.Time.In(m.d.Loc).Format("01-02 15:04:05"), op, ev.Worker, ev.Key, ev.Bucket, strings.TrimSpace(spent),
			m.s.Dim.Render(trunc(ev.Reason, max(10, m.w-80)))})
	}
	return m.s.Header.Render("events") + m.s.Dim.Render("  newest first") + "\n\n" +
		m.s.Table([]string{"time", "op", "worker", "key", "bucket", "spent", "reason"}, rows, nil)
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func (m *Model) helpPanel() string {
	w := max(40, min(84, m.w-8))
	if m.helpTxt == "" || m.helpW != w {
		var err error
		if m.helpTxt, err = RenderMarkdown(helpMD, m.s.C, w-6); err != nil {
			m.helpTxt = helpMD
		}
		m.helpW = w
	}
	box := m.s.Box.Width(w).BorderForeground(lipgloss.Color(m.s.C.AccentText))
	txt := strings.TrimSpace(m.helpTxt)
	if lines := strings.Split(txt, "\n"); len(lines) > m.h-4 {
		txt = strings.Join(lines[:max(1, m.h-4)], "\n")
	}
	return box.Render(txt + "\n\n" + m.s.Dim.Render("F1 or esc to close"))
}

// ---------------------------------------------------------------- shared renderers

// WorkerMarkdown is the full card of a worker.
func WorkerMarkdown(w roster.Worker) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", w.Title)
	data := "data leaves the machine"
	if w.Private {
		data = "**private**: nothing leaves the machine"
	}
	fmt.Fprintf(&b, "`%s` · %s · tier **%s** · status **%s** · %s · %s\n\n", w.Name, w.Kind, w.Tier, w.Status, w.Cost, data)
	if w.Until != "" {
		fmt.Fprintf(&b, "Locked until **%s**.\n\n", w.Until)
	}
	if w.Use != "" {
		fmt.Fprintf(&b, "%s\n\n", w.Use)
	}
	b.WriteString("## Shape\n\n")
	field := func(k, v string) { fmt.Fprintf(&b, "- %s: %s\n", k, v) }
	if w.Window > 0 {
		field("window", roster.Short(int64(w.Window))+" tokens in")
	}
	if w.Output > 0 {
		field("output", roster.Short(int64(w.Output))+" tokens")
	}
	if w.MaxChars > 0 {
		field("message cap", roster.Short(int64(w.MaxChars))+" chars")
	}
	if w.Latency > 0 {
		ref := ""
		if w.RefTokens > 0 {
			ref = " for " + roster.Short(int64(w.RefTokens)) + " tokens"
		}
		field("latency", fmt.Sprintf("%.1f s%s", w.Latency, ref))
	}
	field("parallel", fmt.Sprintf("%d per key", w.Parallel))
	if len(w.Keys) > 1 || w.Keys[0] != "-" {
		field("keys", strings.Join(w.Keys, ", "))
	}
	if w.Quality > 0 {
		n := ""
		if w.QualityN > 0 {
			n = fmt.Sprintf(" (n=%d)", w.QualityN)
		}
		field("quality", fmt.Sprintf("%.0f%%%s", 100*w.Quality, n))
	} else {
		field("quality", "unknown: bake-off first")
	}
	b.WriteString("\n## Limits\n\n")
	switch {
	case w.LimitsUnknown:
		b.WriteString("Caps unknown: do not plan on it alone; the first daily 429 will say.\n\n")
	case w.Unlimited():
		b.WriteString("No quota found: wall-clock is the scarce unit.\n\n")
	}
	if len(w.Buckets) > 0 {
		b.WriteString("| bucket | models | limits | src |\n|---|---|---|---|\n")
		for _, bk := range w.Buckets {
			var ls, src []string
			for _, l := range bk.Limits {
				lab := l.Label()
				if l.Reset != "" && l.Per != "minute" {
					lab += " (reset " + l.Reset + ")"
				}
				ls = append(ls, lab)
				src = append(src, l.Src)
			}
			if len(ls) == 0 {
				ls = []string{"unknown"}
			}
			models := strings.Join(bk.Models, ", ")
			if models == "" {
				models = "any"
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", bk.Name, models, strings.Join(ls, "; "), strings.Join(src, ","))
		}
		b.WriteString("\n")
	}
	if w.Notes != "" {
		b.WriteString("## Notes\n\n" + strings.TrimSpace(w.Notes) + "\n\n")
	}
	if len(w.Buckets) > 0 {
		bk := w.Buckets[0].Name
		who := w.Name
		if len(w.Keys) > 1 {
			who += "/KEY"
		}
		b.WriteString("## In a script\n\n```sh\n")
		fmt.Fprintf(&b, "key=$(army take %s %s) || exit   # exit 3: no room, 4: never fits\n", w.Name, bk)
		fmt.Fprintf(&b, "army mark %s %s --retry-after 30s   # after a 429\n", who, bk)
		fmt.Fprintf(&b, "army free %s %s                     # a failed call that did not count\n", who, bk)
		b.WriteString("```\n")
	}
	return b.String()
}

var trailRe = regexp.MustCompile(`(?:\x1b\[[0-9;]*m| )+$`)

// RenderMarkdown renders md with the palette in the current color profile and
// drops the padding glamour adds at the end of every line.
func RenderMarkdown(md string, c config.Colors, width int) (string, error) {
	r, err := glamour.NewTermRenderer(glamour.WithStyles(MarkdownStyle(c)), glamour.WithWordWrap(width),
		glamour.WithColorProfile(lipgloss.ColorProfile()))
	if err != nil {
		return "", err
	}
	out, err := r.Render(md)
	if err != nil {
		return "", err
	}
	lines := strings.Split(out, "\n")
	reset := ""
	if lipgloss.ColorProfile() != termenv.Ascii {
		reset = "\x1b[0m"
	}
	for i, l := range lines {
		if t := trailRe.ReplaceAllString(l, ""); t != l {
			lines[i] = t + reset
		}
	}
	return strings.Join(lines, "\n"), nil
}

// MarkdownStyle is glamour's dark style recolored to the Szmelc palette (the
// stock one uses violet/pink headings, which the palette forbids).
func MarkdownStyle(c config.Colors) gansi.StyleConfig {
	st := gstyles.DarkStyleConfig
	p := func(v string) *string { return &v }
	st.Document.Margin = new(uint)
	st.Heading.Color = p(c.AccentText)
	st.H1.Color, st.H1.BackgroundColor = p("#ffffff"), p(c.Accent)
	st.H6.Color = p(c.Silver)
	st.Link.Color, st.LinkText.Color = p(c.AccentText), p(c.Silver)
	st.Image.Color, st.ImageText.Color = p(c.AccentText), p(c.Silver)
	st.Code.Color, st.Code.BackgroundColor = p(c.AccentText), p(c.Raised)
	st.Strong.Color = p(c.Silver)
	return st
}

// ---------------------------------------------------------------- --render (tests)

// Render returns one plain frame after pressing keys (no terminal needed).
func Render(m *Model, w, h int, keys []string) string {
	lipgloss.SetColorProfile(termenv.Ascii)
	m.input.Cursor.SetMode(cursor.CursorStatic) // no blink timers to wait for
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	if cmd := m.load(); cmd != nil {
		m.Update(cmd())
	}
	for _, k := range keys {
		for _, msg := range keyMsgs(k) {
			_, cmd := m.Update(msg)
			drain(m, cmd)
		}
	}
	return ansi.Strip(m.View()) + "\n"
}

// drain runs commands synchronously (plans), skipping timers and blinking.
func drain(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		switch msg := msg.(type) {
		case planMsg, loadMsg:
			_, next := m.Update(msg)
			drain(m, next)
		case tea.BatchMsg:
			for _, c := range msg {
				drain(m, c)
			}
		}
	case <-time.After(30 * time.Second):
		fmt.Fprintln(os.Stderr, "army tui --render: a command did not finish in 30s")
	}
}

func keyMsgs(k string) []tea.Msg {
	named := map[string]tea.KeyType{
		"tab": tea.KeyTab, "shift+tab": tea.KeyShiftTab, "enter": tea.KeyEnter, "esc": tea.KeyEsc,
		"up": tea.KeyUp, "down": tea.KeyDown, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "f1": tea.KeyF1,
		"home": tea.KeyHome, "end": tea.KeyEnd, "space": tea.KeySpace, "backspace": tea.KeyBackspace,
	}
	if t, ok := named[k]; ok {
		return []tea.Msg{tea.KeyMsg{Type: t}}
	}
	var out []tea.Msg
	for _, r := range k {
		if r == ' ' {
			out = append(out, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
			continue
		}
		out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return out
}
