package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/Szmelc-INC/Agentic/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"

	"github.com/Szmelc-INC/Agentic/internal/selfexe"
)

// Options configure Run / New.
type Options struct {
	Root    string
	Refresh time.Duration // auto refresh interval (<=0 disables)
	St      ui.Styles
	NoColor bool
	// Tab opens on the screen with this title (case-insensitive; "" = first).
	Tab string
	// Gather loads a Report; default state.Gather on Root. Tests inject fakes.
	Gather func(ctx context.Context) state.Report
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Run starts the full-screen TUI and blocks until it quits.
func Run(o Options) error {
	_, err := selfexe.Run(New(o), tea.WithAltScreen())
	return err
}

type reportMsg struct{ r state.Report }
type clockMsg time.Time

type mode int

const (
	modeNormal mode = iota
	modePalette
	modeFilter
)

// Model is the bubbletea model: tab bar, active screen, footer, overlays.
type Model struct {
	o       Options
	screens []Screen
	active  int
	secs    []slot
	sec     int // open section index into secs, -1 = the tabs
	secReq  time.Time
	w, h    int

	report  state.Report
	loading bool
	lastReq time.Time
	spin    spinner.Model

	mode   mode
	input  textinput.Model
	filter string
	flash  string
	flashE bool // flash is an error

	help     bool
	helpVP   viewport.Model
	quitting bool
}

// New builds the model (no I/O; Init starts the first load).
func New(o Options) Model {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Gather == nil {
		root := o.Root
		o.Gather = func(ctx context.Context) state.Report { return state.Gather(ctx, state.Options{Root: root}) }
	}
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = o.St.Accent
	in := textinput.New()
	in.Prompt = ""
	m := Model{o: o, loading: true, lastReq: o.Now(), screens: buildScreens(Env{St: o.St, NoColor: o.NoColor}), secs: buildSections(Env{St: o.St, NoColor: o.NoColor}), sec: -1, spin: sp, input: in, helpVP: viewport.New(0, 0)}
	for i, s := range m.screens {
		if o.Tab != "" && strings.EqualFold(s.Title(), o.Tab) {
			m.active = i
		}
	}
	return m
}

// Init starts the first load, the spinner and the 1 s clock.
func (m Model) Init() tea.Cmd {
	var act tea.Cmd
	if a, ok := m.activeScreen().(Activatable); ok {
		act = a.SetActive(true)
	}
	return tea.Batch(m.fetchCmd(), m.spin.Tick, clockTick(), act)
}

func (m Model) activeScreen() Screen {
	if m.active < len(m.screens) {
		return m.screens[m.active]
	}
	return nil
}

func clockTick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return clockMsg(t) })
}

func (m Model) fetchCmd() tea.Cmd {
	g := m.o.Gather
	return func() tea.Msg { return reportMsg{g(context.Background())} }
}

// startFetch marks loading and returns the load command (no-op if loading).
func (m *Model) startFetch() tea.Cmd {
	if m.loading {
		return nil
	}
	m.loading = true
	m.lastReq = m.o.Now()
	return tea.Batch(m.fetchCmd(), m.spin.Tick)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.helpVP.Width, m.helpVP.Height = max(10, m.w-4), max(3, m.h-4)
		if m.help {
			m.helpVP.SetContent(m.helpText())
		}
		return m, nil
	case reportMsg:
		m.loading = false
		m.report = msg.r
		var cmds []tea.Cmd
		for i, s := range m.screens {
			ns, c := s.Update(ReportMsg{}, &m.report)
			m.screens[i] = ns
			cmds = append(cmds, c)
		}
		return m, tea.Batch(cmds...)
	case clockMsg:
		cmds := []tea.Cmd{clockTick()}
		if m.o.Refresh > 0 && !m.loading && m.o.Now().Sub(m.lastReq) >= m.o.Refresh {
			cmds = append(cmds, m.startFetch())
		}
		if m.sec >= 0 {
			if d := m.secs[m.sec].s.Refresh(); d > 0 && m.o.Now().Sub(m.secReq) >= d {
				var c tea.Cmd
				m, c = m.refreshSection()
				cmds = append(cmds, c)
			}
		}
		c := tea.Batch(cmds...)
		return m, c
	case spinner.TickMsg:
		if !m.loading {
			return m, nil // stop ticking while idle; startFetch restarts it
		}
		var c tea.Cmd
		m.spin, c = m.spin.Update(msg)
		return m, c
	case tea.KeyMsg:
		return m.key(msg)
	}
	if a, ok := msg.(Addressed); ok {
		for i, s := range m.screens {
			if s.Title() == a.ScreenTitle() {
				ns, c := s.Update(msg, &m.report)
				m.screens[i] = ns
				return m, c
			}
		}
		for i, s := range m.secs {
			if s.s.Title() == a.ScreenTitle() {
				ns, c := s.s.Update(msg, &m.report)
				m.secs[i].s = ns
				return m, c
			}
		}
		return m, nil
	}
	// anything else goes to the active screen
	return m.toScreen(msg)
}

func (m Model) toScreen(msg tea.Msg) (Model, tea.Cmd) {
	if m.sec >= 0 {
		ns, c := m.secs[m.sec].s.Update(msg, &m.report)
		m.secs[m.sec].s = ns
		return m, c
	}
	if len(m.screens) == 0 {
		return m, nil
	}
	ns, c := m.screens[m.active].Update(msg, &m.report)
	m.screens[m.active] = ns
	return m, c
}

func (m Model) key(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == "ctrl+c" {
		m.quitting = true
		return m, tea.Quit
	}
	if n := fkey(k); n > 0 { // F-keys work from everywhere, overlays included
		if m.mode != modeNormal {
			m.mode = modeNormal
			m.input.Blur()
		}
		if n == 1 {
			if m.help {
				m.help = false
				return m, nil
			}
			return m.openHelp(), nil
		}
		m.help = false
		switch i := secIndex(m.secs, n); i {
		case -1:
			return m, nil
		case m.sec:
			return m.closeSection(), nil
		default:
			return m.openSection(i)
		}
	}
	if m.help {
		switch k {
		case "esc", "q", "?":
			m.help = false
		default:
			var c tea.Cmd
			m.helpVP, c = m.helpVP.Update(msg)
			return m, c
		}
		return m, nil
	}
	switch m.mode {
	case modePalette:
		return m.paletteKey(msg)
	case modeFilter:
		return m.filterKey(msg)
	}
	m.flash = ""
	if m.captures(k) {
		return m.toScreen(msg)
	}
	switch k {
	case "q":
		m.quitting = true
		return m, tea.Quit
	case "esc":
		if m.sec >= 0 {
			return m.closeSection(), nil
		}
	case "tab":
		if m.sec >= 0 {
			return m.closeSection(), nil
		}
		return m.goTab(m.active + 1)
	case "shift+tab":
		if m.sec >= 0 {
			return m.closeSection(), nil
		}
		return m.goTab(m.active - 1)
	case "r":
		c := m.startFetch()
		if m.sec >= 0 {
			var sc tea.Cmd
			m, sc = m.refreshSection()
			c = tea.Batch(c, sc)
		}
		return m, c
	case "?":
		return m.openHelp(), nil
	case ":":
		m.mode = modePalette
		m.input.Prompt = ":"
		m.input.SetValue("")
		return m, m.input.Focus()
	case "/":
		m.mode = modeFilter
		m.input.Prompt = "/"
		m.input.SetValue(m.filter)
		m.input.CursorEnd()
		return m, m.input.Focus()
	}
	if len(k) == 1 && k[0] >= '1' && k[0] <= '9' {
		if n := int(k[0] - '1'); n < len(m.screens) {
			return m.closeSection().goTab(n)
		}
		return m, nil
	}
	return m.toScreen(msg)
}

// captures reports whether the open section (else the active tab) takes key
// k before the core.
func (m Model) captures(k string) bool {
	var s any
	switch {
	case m.sec >= 0:
		s = m.secs[m.sec].s
	case m.active < len(m.screens):
		s = m.screens[m.active]
	}
	c, ok := s.(Capturer)
	return ok && c.Captures(k)
}

// goTab switches tab (wrapping) and clears the filter.
func (m Model) goTab(i int) (Model, tea.Cmd) {
	n := len(m.screens)
	if n == 0 {
		return m, nil
	}
	i = ((i % n) + n) % n
	if i == m.active {
		return m, nil
	}
	var cmds []tea.Cmd
	if a, ok := m.activeScreen().(Activatable); ok {
		cmds = append(cmds, a.SetActive(false))
	}
	m.active = i
	m = m.setFilter("")
	if a, ok := m.activeScreen().(Activatable); ok {
		cmds = append(cmds, a.SetActive(true))
	}
	return m, tea.Batch(cmds...)
}

func (m Model) setFilter(f string) Model {
	m.filter = f
	var target any
	if m.sec >= 0 {
		target = m.secs[m.sec].s
	} else if len(m.screens) > 0 {
		target = m.screens[m.active]
	}
	if fs, ok := target.(Filterer); ok {
		fs.SetFilter(f)
	}
	return m
}

func (m Model) openHelp() Model {
	m.help = true
	m.helpVP.Width, m.helpVP.Height = max(10, m.w-4), max(3, m.h-4)
	m.helpVP.SetContent(m.helpText())
	m.helpVP.GotoTop()
	return m
}

// openSection shows section i instead of the tab and asks it to load.
func (m Model) openSection(i int) (Model, tea.Cmd) {
	m = m.setFilter("")
	m.sec = i
	return m.refreshSection()
}

func (m Model) closeSection() Model {
	if m.sec < 0 {
		return m
	}
	m = m.setFilter("")
	m.sec = -1
	return m
}

func (m Model) refreshSection() (Model, tea.Cmd) {
	m.secReq = m.o.Now()
	return m.toScreen(RefreshMsg{})
}

func (m Model) filterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter":
		m.mode = modeNormal
		m.input.Blur()
		return m, nil
	case "esc":
		m.mode = modeNormal
		m.input.Blur()
		return m.setFilter(""), nil
	}
	var c tea.Cmd
	m.input, c = m.input.Update(msg)
	return m.setFilter(m.input.Value()), c
}

func (m Model) paletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.mode = modeNormal
		m.input.Blur()
		return m, nil
	case "enter":
		line := strings.TrimSpace(m.input.Value())
		m.mode = modeNormal
		m.input.Blur()
		return m.exec(line)
	case "tab":
		v, hint := m.complete(m.input.Value())
		m.input.SetValue(v)
		m.input.CursorEnd()
		m.flash, m.flashE = hint, false
		return m, nil
	}
	var c tea.Cmd
	m.input, c = m.input.Update(msg)
	return m, c
}

// commands lists palette words: fixed commands plus each tab title.
func (m Model) commands() []string {
	cs := []string{"status", "sessions", "goto", "refresh", "help", "quit"}
	seen := map[string]bool{}
	for _, c := range cs {
		seen[c] = true
	}
	for _, s := range m.screens {
		if t := strings.ToLower(s.Title()); !seen[t] {
			seen[t] = true
			cs = append(cs, t)
		}
	}
	for _, s := range m.secs {
		if t := strings.ToLower(s.s.Title()); !seen[t] {
			seen[t] = true
			cs = append(cs, t)
		}
	}
	return cs
}

// complete Tab-completes the first word: a unique match, else the longest
// common prefix plus the candidates as a hint.
func (m Model) complete(v string) (string, string) {
	if strings.Contains(strings.TrimLeft(v, " "), " ") {
		return v, ""
	}
	v = strings.TrimLeft(v, " ")
	var matches []string
	for _, c := range m.commands() {
		if strings.HasPrefix(c, strings.ToLower(v)) {
			matches = append(matches, c)
		}
	}
	switch len(matches) {
	case 0:
		return v, "no such command"
	case 1:
		return matches[0] + " ", ""
	}
	p := matches[0]
	for _, c := range matches[1:] {
		for !strings.HasPrefix(c, p) {
			p = p[:len(p)-1]
		}
	}
	return p, strings.Join(matches, "  ")
}

func (m Model) fail(s string) (tea.Model, tea.Cmd) {
	m.flash, m.flashE = s, true
	return m, nil
}

// exec runs one palette command line.
func (m Model) exec(line string) (tea.Model, tea.Cmd) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return m, nil
	}
	cmd := strings.ToLower(f[0])
	switch cmd {
	case "quit", "q", "exit":
		m.quitting = true
		return m, tea.Quit
	case "refresh", "r":
		c := m.startFetch()
		return m, c
	case "help", "?":
		return m.openHelp(), nil
	case "goto", "go", "tab":
		m = m.closeSection()
		if len(f) != 2 {
			return m.fail("usage: goto N")
		}
		n, err := strconv.Atoi(f[1])
		if err != nil || n < 1 || n > len(m.screens) {
			return m.fail(fmt.Sprintf("goto: tab 1..%d", len(m.screens)))
		}
		return m.goTab(n - 1)
	}
	for i, s := range m.screens {
		if strings.ToLower(s.Title()) == cmd {
			return m.closeSection().goTab(i)
		}
	}
	sec := secIndex(m.secs, fkey(cmd))
	for i, s := range m.secs {
		if strings.ToLower(s.s.Title()) == cmd {
			sec = i
		}
	}
	switch sec {
	case -1:
	case m.sec:
		return m, nil
	default:
		return m.openSection(sec)
	}
	return m.fail("unknown command: " + f[0])
}

func (m Model) helpText() string {
	var b strings.Builder
	b.WriteString("# agentic tui\n\nOne Report, many tabs. Data refreshes automatically and with `r`.\n\n## Global keys\n\n")
	for _, k := range coreKeys() {
		fmt.Fprintf(&b, "- `%s`  %s\n", k.Keys, k.Desc)
	}
	b.WriteString("\n## Commands (`:`)\n\n")
	b.WriteString("- `goto N`  open tab N\n- `refresh`, `help`, `quit`\n")
	var names []string
	for _, s := range m.screens {
		names = append(names, strings.ToLower(s.Title()))
	}
	b.WriteString("- tab names: `" + strings.Join(names, "`, `") + "`\n")
	names = nil
	for _, s := range m.secs {
		names = append(names, strings.ToLower(s.s.Title()))
	}
	if len(names) > 0 {
		b.WriteString("- section names: `" + strings.Join(names, "`, `") + "` (or `f12`…)\n")
	}
	b.WriteString("- `Tab` completes a command\n")
	b.WriteString("\n## Sections (F-keys, from any tab)\n\n- `F1`  this help\n")
	for _, s := range m.secs {
		fmt.Fprintf(&b, "- `F%d`  %s%s (again or `esc`: back to the tabs)\n", s.fkey, s.s.Title(), aliasNote(s.fkey))
	}
	b.WriteString("\n## Docs\n\n")
	for _, d := range helpDocs {
		fmt.Fprintf(&b, "- `docs/%s`  %s\n", d[0], d[1])
	}
	var title string
	var keys []Key
	if m.sec >= 0 {
		title, keys = "F"+itoa(m.secs[m.sec].fkey)+" "+m.secs[m.sec].s.Title(), m.secs[m.sec].s.Keys()
	} else if len(m.screens) > 0 {
		title, keys = m.screens[m.active].Title(), m.screens[m.active].Keys()
	}
	if title != "" {
		fmt.Fprintf(&b, "\n## %s\n\n", title)
		if ks := keys; len(ks) > 0 {
			for _, k := range ks {
				fmt.Fprintf(&b, "- `%s`  %s\n", k.Keys, k.Desc)
			}
		} else {
			b.WriteString("No tab-specific keys.\n")
		}
	}
	return renderMD(b.String(), m.w-6, m.o.NoColor)
}

func coreKeys() []Key {
	return []Key{
		{"tab / shift+tab", "next / previous tab"}, {"1-9", "jump to tab"}, {"/", "filter the tab"},
		{":", "command palette"}, {"r", "refresh now"}, {"? / F1", "this help"}, {"F2-F12", "open / close a section"},
		{"esc", "close the section"}, {"q / ctrl+c", "quit"},
	}
}

// helpDocs are the docs the help links (repo paths, also on GitHub).
var helpDocs = [][2]string{
	{"agentic-tui.md", "this TUI, tabs and sections"}, {"agentic-autopilot.md", "autopilot, regulator, WrAPI and local lanes"},
	{"claude-budget.md", "budget plan, tiers, 5h/7d windows"}, {"centrala.md", "centrala workspaces and `centrala perm`"},
	{"agentic-army.md", "providers and the ARMY ledger"}, {"agentic-harnesses.md", "harnesses"},
}

func (m Model) View() string {
	if m.quitting || m.w == 0 || m.h < 4 {
		return ""
	}
	st := m.o.St
	if m.help {
		title := st.Title.Render("help") + st.Dim.Render("  esc closes, up/down scrolls")
		return title + "\n\n" + clip(m.helpVP.View(), m.w, m.h-3) + "\n" + st.Dim.Render("esc / ? / q close")
	}
	body := ""
	if m.sec >= 0 {
		body = m.secs[m.sec].s.View(&m.report, m.w, m.h-3)
	} else if len(m.screens) > 0 {
		body = m.screens[m.active].View(&m.report, m.w, m.h-3)
	}
	return m.tabBar() + "\n" + st.Line.Render(strings.Repeat("─", m.w)) + "\n" + clip(body, m.w, m.h-3) + "\n" + m.footer()
}

// tabs renders the tab labels; each level is narrower than the one before:
// 0 = padded, 1 = without brackets, 2 = only the active tab has a name.
func (m Model) tabs(level int) string {
	st := m.o.St
	var parts []string
	if m.sec >= 0 {
		parts = append(parts, st.Title.Render(fmt.Sprintf("F%d %s", m.secs[m.sec].fkey, m.secs[m.sec].s.Title())))
		if m.captures("1") { // the digits are the section's own tabs: do not offer the core's
			return parts[0] + " " + st.Dim.Render("esc: back to "+m.screens[m.active].Title())
		}
	}
	for i, s := range m.screens {
		label := fmt.Sprintf("[%d] %s", i+1, s.Title())
		switch {
		case i == m.active && m.sec < 0:
			parts = append(parts, st.Title.Render(label))
		case level == 0:
			parts = append(parts, st.Silver.Render(" "+label+" "))
		case level == 1:
			parts = append(parts, st.Silver.Render(fmt.Sprintf("%d %s", i+1, s.Title())))
		default:
			parts = append(parts, st.Silver.Render(fmt.Sprintf("[%d]", i+1)))
		}
	}
	return strings.Join(parts, " ")
}

func (m Model) tabBar() string {
	st := m.o.St
	var right string
	switch {
	case m.loading:
		right = m.spin.View() + st.Dim.Render(" refreshing…")
	case m.report.At.IsZero():
		right = st.Dim.Render("no data")
	default:
		right = st.Dim.Render("updated " + agoSec(m.report.At, m.o.Now()))
	}
	var left string
	for level := range 3 {
		left = m.tabs(level)
		if gap := m.w - lipgloss.Width(left) - lipgloss.Width(right); gap >= 1 {
			return left + strings.Repeat(" ", gap) + right
		}
	}
	return ansi.Truncate(left, m.w, "")
}

func (m Model) footer() string {
	st := m.o.St
	switch m.mode {
	case modePalette, modeFilter:
		return st.Accent.Bold(true).Render(m.input.Prompt) + m.input.View() + "  " + st.Dim.Render(m.flash)
	}
	if m.flash != "" {
		if m.flashE {
			return st.Danger.Render(m.flash)
		}
		return st.Dim.Render(m.flash)
	}
	var hints []string
	var keys []Key
	if m.sec >= 0 {
		keys = append(m.secs[m.sec].s.Keys(), Key{"esc", "back"})
	} else if len(m.screens) > 0 {
		keys = m.screens[m.active].Keys()
	}
	for _, k := range keys {
		hints = append(hints, st.Accent.Render(k.Keys)+" "+st.Dim.Render(k.Desc))
	}
	for _, k := range []Key{{"q", "quit"}, {"tab", "next"}, {"/", "filter"}, {":", "cmd"}, {"r", "refresh"}, {"?", "help"}} {
		hints = append(hints, st.Accent.Render(k.Keys)+" "+st.Dim.Render(k.Desc))
	}
	fk := []string{st.Accent.Render("F1") + " " + st.Dim.Render("help")}
	for _, s := range m.secs {
		fk = append(fk, st.Accent.Render("F"+itoa(s.fkey))+" "+st.Dim.Render(strings.ToLower(s.s.Title())))
	}
	line := strings.Join(fk, " ") + "   " + strings.Join(hints, "   ")
	if m.filter != "" {
		line = st.Highlight.Render("filter: "+m.filter) + "  " + line
	}
	return ansi.Truncate(line, m.w, "…")
}
