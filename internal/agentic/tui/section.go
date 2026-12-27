package tui

import (
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Szmelc-INC/Agentic/internal/agentic/state"
)

// Section is one F-key view that sits on top of the tabs (F2 and up; F1 is
// the help). Pressing its key again or esc returns to the tabs. A Section
// gets RefreshMsg when it opens, on `r` and every Refresh() while it is open
// (never while closed, so a closed section costs nothing); keys the core did
// not consume reach the open section. View must return at most height lines.
type Section interface {
	Title() string
	Keys() []Key
	Update(msg tea.Msg, r *state.Report) (Section, tea.Cmd)
	View(r *state.Report, width, height int) string
	Refresh() time.Duration // <=0: only on open and `r`
}

// Capturer is a Section or tab Screen that takes some keys before the core
// does (its own tabs on 1-9, every key while a prompt or confirmation is open). ctrl+c, the F-keys and
// the overlays always stay with the core.
type Capturer interface{ Captures(key string) bool }

// RefreshMsg asks the open section to reload its data (in a tea.Cmd).
type RefreshMsg struct{}

type secEntry struct {
	fkey int
	f    func() Section
}

var sections []secEntry

// secAliases are extra F-keys of a section: alias key → its real key.
var secAliases = map[int]int{}

// RegisterSectionAlias makes F-key alias open the section on fkey (a section
// registered on alias itself wins).
func RegisterSectionAlias(alias, fkey int) { secAliases[alias] = fkey }

// RegisterSection binds a section to function key fkey (2..12; F1 is the
// help). Registering a taken key replaces the earlier section. Built-ins:
// F3 Permissions, F4 Discovery, F12 Autopilots (alias F2).
func RegisterSection(fkey int, f func() Section) {
	for i, e := range sections {
		if e.fkey == fkey {
			sections[i].f = f
			return
		}
	}
	sections = append(sections, secEntry{fkey, f})
}

// slot is one built section and its key.
type slot struct {
	fkey int
	s    Section
}

func buildSections(env Env) []slot {
	es := append([]secEntry(nil), sections...)
	sort.Slice(es, func(i, j int) bool { return es[i].fkey < es[j].fkey })
	out := make([]slot, 0, len(es))
	for _, e := range es {
		if e.fkey < 2 || e.fkey > 12 {
			continue
		}
		s := e.f()
		if c, ok := s.(Configurable); ok {
			c.Configure(env)
		}
		out = append(out, slot{e.fkey, s})
	}
	return out
}

// fkey parses "f2" → 2 (0 when k is not a function key).
func fkey(k string) int {
	if len(k) < 2 || k[0] != 'f' {
		return 0
	}
	n := 0
	for _, c := range k[1:] {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// secIndex is the section behind function key n (aliases included), -1 = none.
func secIndex(secs []slot, n int) int {
	for _, k := range []int{n, secAliases[n]} {
		for i, s := range secs {
			if s.fkey == k {
				return i
			}
		}
	}
	return -1
}

// aliasNote is " (or F2)" for a section with an alias.
func aliasNote(fkey int) string {
	var out []string
	for a, k := range secAliases {
		if k == fkey {
			out = append(out, "F"+itoa(a))
		}
	}
	if len(out) == 0 {
		return ""
	}
	sort.Strings(out)
	return " (or " + strings.Join(out, ", ") + ")"
}

// SectionTitles lists the F-key sections as "F3 permissions", in key order.
func SectionTitles() []string {
	var out []string
	for _, s := range buildSections(Env{}) {
		out = append(out, "F"+itoa(s.fkey)+" "+strings.ToLower(s.s.Title()))
	}
	return out
}

// spark draws vals as a ▁..█ sparkline between lo and hi.
func spark(vals []float64, lo, hi float64) string {
	const bars = "▁▂▃▄▅▆▇█"
	r := []rune(bars)
	var b strings.Builder
	for _, v := range vals {
		i := 0
		if hi > lo {
			i = int((v - lo) / (hi - lo) * float64(len(r)-1))
		}
		b.WriteRune(r[max(0, min(len(r)-1, i))])
	}
	return b.String()
}
