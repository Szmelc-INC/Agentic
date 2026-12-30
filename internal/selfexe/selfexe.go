// Package selfexe notices when the running binary has been replaced on disk
// (a rebuild or package upgrade) and lets a long-lived TUI tell the user and
// re-exec itself into the new build after the terminal is restored.
//
// Without it a dashboard left open for hours keeps running old code (old
// budget formula, old paths) while everything else on the system moved on.
package selfexe

import (
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Szmelc-INC/Agentic/internal/sys"
)

// Exe is the identity of the binary at start-up.
type Exe struct {
	Path  string // resolved executable path ("" = unknown, never stale)
	ino   uint64
	mtime time.Time
	size  int64
	// procExe is readlink'ed to spot " (deleted)"; tests point it elsewhere.
	procExe string
}

// Current records the running binary.
func Current() Exe {
	p, err := os.Executable()
	if err != nil {
		return Exe{}
	}
	p = strings.TrimSuffix(p, " (deleted)")
	e := Exe{Path: p, procExe: "/proc/self/exe"}
	if fi, err := os.Stat(p); err == nil {
		e.mtime, e.size, e.ino = fi.ModTime(), fi.Size(), inode(fi)
	}
	return e
}

func inode(fi os.FileInfo) uint64 {
	_, ino, _ := sys.FileID(fi)
	return ino
}

// Stale reports whether the file at Path is no longer the one we started from.
func (e Exe) Stale() bool {
	if e.Path == "" {
		return false
	}
	if e.procExe != "" {
		if l, err := os.Readlink(e.procExe); err == nil && strings.HasSuffix(l, " (deleted)") {
			return true
		}
	}
	fi, err := os.Stat(e.Path)
	if err != nil {
		return false // mid-install or gone: nothing to restart into yet
	}
	return inode(fi) != e.ino || !fi.ModTime().Equal(e.mtime) || fi.Size() != e.size
}

// Reexec replaces the process with the (new) binary at Path, same args and env.
// Call it only after the TUI has quit and restored the terminal. On Windows the
// new build runs as a child instead (see sys.Exec).
func (e Exe) Reexec() error {
	return sys.Exec(e.Path, os.Args, os.Environ())
}

// CheckEvery is how often a wrapped program looks at its binary.
var CheckEvery = 20 * time.Second

type checkMsg struct{}

func check() tea.Cmd { return tea.Tick(CheckEvery, func(time.Time) tea.Msg { return checkMsg{} }) }

// Model wraps a tea.Model: when the binary is replaced it shrinks the inner
// view by one line and shows a banner; ctrl+r quits so Run can re-exec.
type Model struct {
	Inner   tea.Model
	exe     Exe
	stale   bool
	restart bool
	w, h    int
	seen    bool // got a WindowSizeMsg
}

var bannerStyle = lipgloss.NewStyle().Background(lipgloss.Color("#750f0f")).Foreground(lipgloss.Color("#ffffff")).Bold(true)

// Wrap wraps inner with the stale-binary watcher for exe.
func Wrap(inner tea.Model, exe Exe) *Model { return &Model{Inner: inner, exe: exe} }

// Init starts the inner model and the periodic check.
func (m *Model) Init() tea.Cmd { return tea.Batch(m.Inner.Init(), check()) }

func (m *Model) inner(msg tea.Msg) tea.Cmd {
	var c tea.Cmd
	m.Inner, c = m.Inner.Update(msg)
	return c
}

// Update handles checks, ctrl+r and window sizes; the rest goes to Inner.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case checkMsg:
		if !m.stale && m.exe.Stale() {
			m.stale = true
			if m.seen { // give the banner its line
				return m, tea.Batch(m.inner(tea.WindowSizeMsg{Width: m.w, Height: m.h - 1}), check())
			}
		}
		return m, check()
	case tea.WindowSizeMsg:
		m.w, m.h, m.seen = msg.Width, msg.Height, true
		if m.stale {
			msg.Height--
		}
		return m, m.inner(msg)
	case tea.KeyMsg:
		if m.stale && msg.String() == "ctrl+r" {
			m.restart = true
			return m, tea.Quit
		}
	}
	return m, m.inner(msg)
}

// Banner is the one-line notice shown while the binary is stale.
func (m *Model) Banner() string {
	txt := " ⟳ binary updated on disk — ctrl+r restarts into the new build "
	if m.w > 0 {
		return bannerStyle.Width(m.w).MaxWidth(m.w).Render(txt)
	}
	return bannerStyle.Render(txt)
}

// View prepends the banner when stale.
func (m *Model) View() string {
	if !m.stale {
		return m.Inner.View()
	}
	return m.Banner() + "\n" + m.Inner.View()
}

// Run runs inner in a tea.Program built with opts; if the user asked for a
// restart, it re-execs the new binary after the terminal is restored.
func Run(inner tea.Model, opts ...tea.ProgramOption) (tea.Model, error) {
	exe := Current()
	w := Wrap(inner, exe)
	fm, err := tea.NewProgram(w, opts...).Run()
	if err != nil {
		return fm, err
	}
	if w.restart {
		if err := exe.Reexec(); err != nil {
			return w.Inner, err
		}
	}
	return w.Inner, nil
}
