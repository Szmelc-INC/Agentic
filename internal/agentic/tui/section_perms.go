package tui

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Szmelc-INC/Agentic-101/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic-101/internal/centrala"
)

func init() {
	RegisterSection(3, func() Section { return &permsSection{root: centrala.DefaultRoot, now: time.Now} })
}

const permsTitle = "Permissions"

// permsSection is F3: what `centrala perm show` shows, read-only: the base
// settings and the current workspace's settings.local.json (dirs, allow/ask/
// deny rules, hooks, env keys with masked values), the backups and the change
// log. `u` restores the newest workspace backup (centrala perm undo).
type permsSection struct {
	env     Env
	root    func() centrala.Root
	now     func() time.Time
	d       *permsData
	filter  string
	confirm bool
	flash   string
}

type permsFile struct {
	Label, File string
	Dirs        []string
	Rules       map[string][]string // allow ask deny
	Hooks       []string            // "Event matcher → command"
	Env         []string            // keys only
	History     int
	Log         []string
	Err         string
}

type permsData struct {
	Base permsFile
	WS   *permsFile // nil outside a workspace
	t    centrala.Target
}

type permsMsg struct {
	d     permsData
	flash string
}

func (permsMsg) ScreenTitle() string { return permsTitle }

func (p *permsSection) Configure(e Env)        { p.env = e }
func (p *permsSection) Title() string          { return permsTitle }
func (p *permsSection) SetFilter(f string)     { p.filter = f }
func (p *permsSection) Refresh() time.Duration { return 5 * time.Second }
func (p *permsSection) Keys() []Key {
	return []Key{{"u", "undo last workspace change"}, {"/", "filter rules"}}
}

func readPerms(label string, t centrala.Target) permsFile {
	f := permsFile{Label: label, File: t.File, Rules: map[string][]string{}, History: len(centrala.History(t)), Log: tailLines(t.Log, 4)}
	s, err := centrala.ReadSettings(t.File)
	if err != nil {
		f.Err = err.Error()
		return f
	}
	perms, _ := s["permissions"].(map[string]any)
	for _, k := range []string{"allow", "ask", "deny"} {
		f.Rules[k] = anyStrings(perms[k])
	}
	f.Dirs = anyStrings(perms["additionalDirectories"])
	if env, ok := s["env"].(map[string]any); ok {
		for k := range env {
			f.Env = append(f.Env, k)
		}
		sort.Strings(f.Env)
	}
	if hooks, ok := s["hooks"].(map[string]any); ok {
		for ev, v := range hooks {
			groups, _ := v.([]any)
			for _, g := range groups {
				gm, _ := g.(map[string]any)
				matcher := fmt.Sprint(gm["matcher"])
				if gm["matcher"] == nil || matcher == "" {
					matcher = "*"
				}
				hs, _ := gm["hooks"].([]any)
				for _, h := range hs {
					hm, _ := h.(map[string]any)
					f.Hooks = append(f.Hooks, fmt.Sprintf("%s %s → %v", ev, matcher, hm["command"]))
				}
			}
		}
		sort.Strings(f.Hooks)
	}
	return f
}

// envValRE masks KEY=value in change log lines (env values stay hidden).
var envValRE = regexp.MustCompile(`\b([A-Z_][A-Z0-9_]*)=\S+`)

func anyStrings(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

// load reads both files (act, when set, runs first), off the UI loop.
func (p *permsSection) load(act func() (string, error)) tea.Cmd {
	r := p.root()
	return func() tea.Msg {
		var m permsMsg
		if act != nil {
			var err error
			if m.flash, err = act(); err != nil {
				m.flash = "failed: " + err.Error()
			}
		}
		m.d.Base = readPerms("base (sessions started from now on)", r.BaseTarget())
		if w, ok := r.Current(); ok {
			m.d.t = centrala.WorkspaceTarget(w)
			f := readPerms("workspace "+filepath.Base(w.Path)+" (live)", m.d.t)
			m.d.WS = &f
		}
		return m
	}
}

func (p *permsSection) Update(msg tea.Msg, _ *state.Report) (Section, tea.Cmd) {
	switch msg := msg.(type) {
	case RefreshMsg:
		return p, p.load(nil)
	case permsMsg:
		p.d = &msg.d
		if msg.flash != "" {
			p.flash = msg.flash
		}
	case tea.KeyMsg:
		k := msg.String()
		if p.confirm {
			p.confirm, p.flash = false, ""
			if k != "y" || p.d == nil || p.d.WS == nil {
				return p, nil
			}
			t, now := p.d.t, p.now
			return p, p.load(func() (string, error) {
				name, err := centrala.Undo(t, now())
				return "undo → restored " + name, err
			})
		}
		if k == "u" && p.d != nil {
			if p.d.WS == nil || p.d.WS.History == 0 {
				p.flash = "nothing to undo in this workspace"
			} else {
				p.confirm = true
			}
		}
	}
	return p, nil
}

func (p *permsSection) View(_ *state.Report, w, h int) string {
	st := p.env.St
	if p.d == nil {
		return st.Dim.Render("loading…")
	}
	var b strings.Builder
	switch {
	case p.confirm:
		b.WriteString(st.Danger.Render("restore the newest backup of "+p.d.t.File+"? y = yes, any other key = no") + "\n")
	case p.flash != "":
		b.WriteString(p.flash + "\n")
	}
	if p.d.WS == nil {
		b.WriteString(st.Dim.Render("not inside a centrala workspace ($CENTRALA_WS): base only, undo off") + "\n")
	} else {
		b.WriteString(p.file(*p.d.WS, w))
	}
	b.WriteString(p.file(p.d.Base, w))
	return clip(b.String(), w, h)
}

func (p *permsSection) file(f permsFile, w int) string {
	st := p.env.St
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", st.Header.Render(f.Label), st.Dim.Render(f.File))
	if f.Err != "" {
		return b.String() + "  " + st.Danger.Render(f.Err) + "\n"
	}
	list := func(name string, xs []string, style func(...string) string) {
		var keep []string
		for _, x := range xs {
			if contains(p.filter, x) {
				keep = append(keep, x)
			}
		}
		if len(keep) == 0 {
			return
		}
		fmt.Fprintf(&b, "  %s %s\n", st.Bold.Render(fmt.Sprintf("%-6s", name)), st.Dim.Render(fmt.Sprintf("(%d)", len(keep))))
		for _, x := range keep {
			b.WriteString("    " + style(trunc(x, max(20, w-6))) + "\n")
		}
	}
	list("dirs", f.Dirs, st.Silver.Render)
	list("allow", f.Rules["allow"], st.Accent.Render)
	list("ask", f.Rules["ask"], st.Silver.Render)
	list("deny", f.Rules["deny"], st.Danger.Render)
	list("hooks", f.Hooks, st.Dim.Render)
	if len(f.Env) > 0 {
		fmt.Fprintf(&b, "  %s %s\n", st.Bold.Render("env   "), st.Silver.Render(strings.Join(f.Env, "=*** ")+"=***"))
	}
	fmt.Fprintf(&b, "  %s\n", st.Dim.Render(fmt.Sprintf("%d backups", f.History)))
	for _, l := range f.Log {
		l = envValRE.ReplaceAllString(l, "$1=***")
		b.WriteString("    " + st.Dim.Render(trunc(l, max(20, w-6))) + "\n")
	}
	return b.String() + "\n"
}
