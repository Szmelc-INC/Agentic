package tui

import (
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Szmelc-INC/Agentic/internal/agentsess"
)

func TestAgentSessions(t *testing.T) {
	m := newModel(t, fixture(t))
	m = send(t, m, typ("2")...)
	s := m.screens[1].(*sessionsScreen)
	dir := t.TempDir()
	var started [][]string
	s.ag.now = func() time.Time { return t0 }
	s.ag.detach = func(c *exec.Cmd) error { started = append(started, c.Args); return nil }
	s.ag.opener = agentsess.Opener{Mode: agentsess.ModeTmux, LookPath: func(b string) (string, error) { return "/bin/" + b, nil },
		Getenv: func(string) string { return "" }, Stat: os.Stat}
	if !s.ag.loading {
		t.Fatal("showing the tab must start a scan")
	}
	list := []agentsess.Session{
		{Harness: "claude", ID: "c-live", Title: "live claude chat", Cwd: dir, Updated: t0.Add(-30 * time.Second), Argv: []string{"claude", "--resume", "c-live"}},
		{Harness: "codex", ID: "x-1", Title: "codex job", Cwd: dir, Updated: t0.Add(-time.Hour), Argv: []string{"codex", "resume", "x-1"}},
		{Harness: "claude", Kind: "autopilot", ID: "20261220-1000-ap-t-0001", Title: "worker T-0001", Cwd: dir, Status: "done", Updated: t0.Add(-2 * time.Hour), Argv: []string{"claude"}},
	}
	m = send(t, m, agentsMsg{list: list})
	if s.SetActive(true) != nil {
		t.Error("a fresh list must not rescan")
	}
	v := view(m)
	want(t, v, "claude 2", "codex 1", "live claude chat", "codex job", "claude/autopilot", "worker T-0001", "●", "1/3", "enter resume")

	// a live session needs a second enter; nothing is started before
	m = send(t, m, key(tea.KeyEnter))
	want(t, view(m), "looks live")
	if len(started) != 0 {
		t.Fatal("first enter on a live session must only warn")
	}
	m = send(t, m, key(tea.KeyEnter))
	if len(started) != 1 || !slices.Contains(started[0], "c-live") || started[0][0] != "tmux" {
		t.Fatalf("second enter must open a tmux window: %q", started)
	}
	want(t, view(m), "opened claude:c-live")

	// harness filter cycles: all → claude → codex
	m = send(t, m, typ("tt")...)
	v = view(m)
	want(t, v, "harness: codex", "codex job", "1/1")
	notWant(t, v, "live claude chat")
	m = send(t, m, key(tea.KeyEnter))
	if len(started) != 2 || started[1][len(started[1])-1] != "x-1" {
		t.Fatalf("a quiet session opens at once: %q", started)
	}

	// o runs it here (the TUI suspends): a command, no detach; through the core too
	if _, cmd := s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}}, &m.report); cmd == nil || len(started) != 2 {
		t.Error("o must exec in place")
	}
	m = send(t, m, typ("o")...)
	if len(started) != 2 || s.ag.flashE {
		t.Errorf("o through the model: %q %q", started, s.ag.flash)
	}
	// R rescans (r stays the core's report refresh)
	m = send(t, m, typ("R")...)
	if !s.ag.loading {
		t.Error("R must start a rescan")
	}
	m = send(t, m, agentsMsg{list: list})

	// filter + autopilot kind
	m = send(t, m, typ("tttttt")...) // codex → … → autopilot
	want(t, view(m), "harness: autopilot", "worker T-0001")
	m = send(t, m, typ("t/zzz")...)
	want(t, view(m), "no session matches")
	m = send(t, m, key(tea.KeyEsc))

	// a gone directory is a flash, never a crash
	m = send(t, m, agentsMsg{list: []agentsess.Session{{Harness: "gemini", ID: "g", Cwd: dir + "/gone", Updated: t0.Add(-time.Hour), Argv: []string{"gemini"}}}})
	m = send(t, m, key(tea.KeyEnter))
	want(t, view(m), "is gone")

	// b flips to the boards and back
	m = send(t, m, typ("b")...)
	want(t, view(m), "20261225-1445-orchestrate")
	m = send(t, m, typ("b")...)
	want(t, view(m), "gemini 1")
}
