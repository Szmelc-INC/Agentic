package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/Szmelc-INC/Agentic/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic/internal/autopilot"
	bconfig "github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
	"github.com/Szmelc-INC/Agentic/internal/centrala"
	"github.com/Szmelc-INC/Agentic/internal/provider"
)

func secOf[T Section](t *testing.T, m Model) T {
	t.Helper()
	for _, s := range m.secs {
		if x, ok := s.s.(T); ok {
			return x
		}
	}
	t.Fatalf("no section %T", *new(T))
	return *new(T)
}

// fakeEngine is an autopilot on fakes with a few regulator decisions logged.
func fakeEngine(t *testing.T) (*autopilot.Engine, *apUnits) {
	t.Helper()
	cfg := autopilot.DefaultConfig()
	cfg.StateDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.StateDir, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := "2026-12-27 01:00:00 regulate u5=0.1 u7=0.4 running=1 L1→L2 (1×HIGH) rate=0.1/h proj=0.5 target=0.9: under\n" +
		"2026-12-27 01:10:00 regulate u5=0.3 u7=0.42 running=1 L2→L3 (2×HIGH) rate=0.2/h proj=0.8 target=0.9: under\n"
	if err := os.WriteFile(filepath.Join(cfg.StateDir, "autopilot.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	u := &apUnits{}
	return &autopilot.Engine{Cfg: cfg, St: autopilot.State{Dir: cfg.StateDir, Now: time.Now}, Tasks: u, Budget: u, Units: u}, u
}

func fkeyMsg(n int) tea.Msg { return tea.KeyMsg{Type: tea.KeyF1 - tea.KeyType(n-1)} }

func TestFKeyFromAnyTab(t *testing.T) {
	r := fixture(t)
	m := New(Options{St: ui.New(bconfig.Default().Colors), NoColor: true, Now: func() time.Time { return t0 },
		Gather: func(context.Context) state.Report { return r }})
	eng, _ := fakeEngine(t)
	secOf[*controlSection](t, m).open = func() (*autopilot.Engine, error) { return eng, nil }
	m = send(t, m, reportMsg{r}, tea.WindowSizeMsg{Width: 120, Height: 30})
	want(t, view(m), "F1 help", "F3 permissions", "F4 discovery", "F12 autopilots")
	m = send(t, m, typ("3")...)
	if fkeyMsg(2).(tea.KeyMsg).String() != "f2" {
		t.Fatalf("key %q", fkeyMsg(2).(tea.KeyMsg).String())
	}
	m = send(t, m, fkeyMsg(1))
	if !m.help {
		t.Fatal("F1 did not open the help")
	}
	want(t, ansi.Strip(m.helpText()), "Sections", "F12", "Autopilots (or F2)", "docs/agentic-autopilot.md", "Profiles")
	m = send(t, m, fkeyMsg(1))
	if m.help {
		t.Fatal("F1 again must close the help")
	}
	m = send(t, m, fkeyMsg(2))
	if m.sec < 0 {
		t.Fatal("F2 did not open")
	}
	want(t, view(m), "F12 Autopilots", "loading…") // F2 is its alias
	m = send(t, m, key(tea.KeyEsc))
	if m.sec >= 0 || m.active != 2 {
		t.Fatalf("esc: sec %d active %d", m.sec, m.active)
	}
	m = send(t, m, fkeyMsg(2), fkeyMsg(12))
	if m.sec >= 0 {
		t.Fatal("F12 must close what F2 opened")
	}
	m = send(t, m, fkeyMsg(3), typ("1")[0])
	if m.sec >= 0 || m.active != 0 {
		t.Fatal("a tab key must leave the section")
	}
	m = send(t, m, typ(":")[0])
	m = send(t, m, typ("autopilots")...)
	m = send(t, m, key(tea.KeyEnter))
	if m.sec < 0 || m.secs[m.sec].fkey != 12 {
		t.Fatal(":autopilots did not open F12")
	}
	m = send(t, m, key(tea.KeyEsc), typ(":")[0])
	m = send(t, m, typ("f2")...)
	m = send(t, m, key(tea.KeyEnter))
	if m.sec < 0 || m.secs[m.sec].fkey != 12 {
		t.Fatal(":f2 did not open F12")
	}
	m = send(t, m, fkeyMsg(9)) // unbound key: no-op
	if m.sec < 0 {
		t.Fatal("unbound F-key closed the section")
	}
}

func TestControlSection(t *testing.T) {
	r := fixture(t)
	m := New(Options{St: ui.New(bconfig.Default().Colors), NoColor: true, Now: func() time.Time { return t0 },
		Gather: func(context.Context) state.Report { return r }})
	eng, u := fakeEngine(t)
	secOf[*controlSection](t, m).open = func() (*autopilot.Engine, error) { return eng, nil }
	m = send(t, m, reportMsg{r}, tea.WindowSizeMsg{Width: 120, Height: 34})
	press := func(msg tea.Msg) {
		t.Helper()
		nm, c := m.Update(msg)
		m = nm.(Model)
		if c != nil {
			m = send(t, m, c())
		}
	}
	press(fkeyMsg(2))
	want(t, view(m), "autopilot", "25%", "Regulator", "L2→L3", "u5", "▁", "2 decisions", "T-0001", "running one", "queue 2", "Verify (0)", "Review", "last never")
	press(typ("+")[0])
	want(t, view(m), "workers 1/3", "worker cap raised to 3")
	press(typ("e")[0])
	want(t, view(m), "next run of T-0001 at effort")
	if got := eng.St.Get("runs/T-0001.effort"); got == "" {
		t.Fatal("escalate wrote nothing")
	}
	press(typ("x")[0])
	want(t, view(m), "kill T-0001 (ap-t-0001.service)?")
	press(typ("n")[0])
	press(typ("x")[0])
	press(typ("y")[0])
	if u.stopped != 1 {
		t.Fatalf("stopped %d", u.stopped)
	}
	if n := strings.Count(m.View(), "\n") + 1; n > 34 {
		t.Fatalf("%d lines", n)
	}
	// without an autopilot the budget comes from the claude provider
	m2 := New(Options{St: ui.New(bconfig.Default().Colors), NoColor: true, Now: func() time.Time { return t0 },
		Gather: func(context.Context) state.Report { return r }})
	secOf[*controlSection](t, m2).open = func() (*autopilot.Engine, error) { return nil, nil }
	m2 = send(t, m2, reportMsg{r}, tea.WindowSizeMsg{Width: 120, Height: 30}, fkeyMsg(12))
	want(t, view(m2), "not set up", "Budget", "claude", "78%", "HIGH")
}

func TestSpark(t *testing.T) {
	if got := spark([]float64{0, 0.5, 1, 2, -1}, 0, 1); got != "▁▄██▁" {
		t.Fatalf("spark %q", got)
	}
}

func TestPermsSection(t *testing.T) {
	root := centrala.Root(t.TempDir())
	t.Setenv("CENTRALA_ROOT", string(root))
	w, err := root.Create("perm", "mission", "/a", t0)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CENTRALA_WS", w.Path)
	base := `{"permissions":{"deny":["Read(~/.ssh/id_*)"]},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"agentic autopilot hook stop"}]}]}}`
	if err := os.WriteFile(root.BaseSettings(), []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	tg := centrala.WorkspaceTarget(w)
	if _, err := centrala.Apply(tg, centrala.Change{Op: "allow", Args: []string{"Bash(go test *)"}, Reason: "tests"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := centrala.Apply(tg, centrala.Change{Op: "env", Args: []string{"GOFLAGS=-mod=mod"}, Reason: "x"}, t0); err != nil {
		t.Fatal(err)
	}
	r := fixture(t)
	m := New(Options{St: ui.New(bconfig.Default().Colors), NoColor: true, Now: func() time.Time { return t0 },
		Gather: func(context.Context) state.Report { return r }})
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	press := func(msg tea.Msg) {
		t.Helper()
		nm, c := m.Update(msg)
		m = nm.(Model)
		if c != nil {
			m = send(t, m, c())
		}
	}
	press(fkeyMsg(3))
	v := view(m)
	want(t, v, "workspace", "(live)", "Bash(go test *)", "GOFLAGS=***", "base", "Read(~/.ssh/id_*)", "Stop * → agentic autopilot hook stop", "backups")
	notWant(t, v, "-mod=mod")
	press(typ("u")[0])
	want(t, view(m), "restore the newest backup")
	press(typ("y")[0])
	want(t, view(m), "undo → restored")
	notWant(t, view(m), "env    GOFLAGS")
	want(t, view(m), "Bash(go test *)")
}

func TestDiscoverySection(t *testing.T) {
	r := fixture(t)
	r.Providers = append(r.Providers, provider.Status{Provider: "ollama", Kind: provider.KindLocal, State: provider.StateOK,
		Summary: "2 models installed, 1 loaded", Extra: map[string]any{"installed": []string{"qwen3:8b", "gemma:2b"}, "loaded": []string{"qwen3:8b"}}})
	m := New(Options{St: ui.New(bconfig.Default().Colors), NoColor: true, Now: func() time.Time { return t0 },
		Gather: func(context.Context) state.Report { return r }})
	d := secOf[*discoverySection](t, m)
	d.harnesses = func() ([]foundHarness, error) {
		return []foundHarness{{Name: "claude-code", Bin: "claude", Path: "/usr/bin/claude", Detected: true}, {Name: "codex", Bin: "codex"}}, nil
	}
	d.drivers = func(context.Context) ([]autopilot.WrapiDriver, error) {
		return []autopilot.WrapiDriver{{Site: "google", Score: 0.91}, {Site: "chatgpt", Score: 0.5, Cooldown: 30}, {Site: "lumo", Excluded: "login"}}, nil
	}
	m = send(t, m, reportMsg{r}, tea.WindowSizeMsg{Width: 120, Height: 50})
	nm, c := m.Update(fkeyMsg(4))
	m = send(t, nm.(Model), c())
	want(t, view(m), "Harnesses (2)", "claude-code", "detected", "/usr/bin/claude", "WrAPI drivers (--rank) (3)", "1. google",
		"cooldown 30s", "excluded: login", "Providers (3)", "gemini", "Local models (2)", "qwen3:8b (loaded)", "gemma:2b",
		"Repos with sessions (1)", "Open sessions (1)", "20261225-1445-orchestrate")
	notWant(t, view(m), "20261224-0900-refactor  ") // done sessions are not listed as open
	m = send(t, m, typ("/qwen")...)
	want(t, view(m), "Local models (1)")
	notWant(t, view(m), "gemma:2b")
	if n := strings.Count(m.View(), "\n") + 1; n > 50 {
		t.Fatalf("%d lines", n)
	}
}
