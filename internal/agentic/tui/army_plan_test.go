package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// planDir holds three small items; its name has keys the core would take.
func planDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "q1?r:")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("hello world"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestArmyPlan(t *testing.T) {
	armyFiles(t)
	dir := planDir(t)
	m := send(t, newModel(t, fixture(t)), typ("5p")...)
	want(t, view(m), "[Plan]", "plan: ", "--deadline 12h", "size the job")
	m = send(t, m, typ(dir+" --lang pl")...)
	if m.quitting || m.help || m.activeScreen().Title() != "ARMY" {
		t.Fatal("the prompt leaked a key to the core")
	}
	m = press(t, m, key(tea.KeyEnter))
	want(t, view(m), "plan "+dir[:20], "3 items")
	want(t, view(send(t, m, tea.WindowSizeMsg{Width: 100, Height: 100})), "recommended", "skipped (a: why)")
	m = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	end := view(send(t, m, typ("G")...))
	want(t, end, "preflight", "skipped (a: why)")
	notWant(t, end, "--all")
	m = send(t, m, typ("g")...)

	// neither a reload nor another view drops the plan
	m = press(t, m, key(tea.KeyRight))
	m = press(t, m, key(tea.KeyLeft))
	m = send(t, m, reportMsg{fixture(t)})
	want(t, view(m), "3 items")
	m = send(t, m, typ("aG")...)
	want(t, view(m), "euria: ")
	want(t, view(send(t, m, tea.WindowSizeMsg{Width: 100, Height: 100})), "skipped", "euria: ") // longer than one screen
	m = send(t, m, typ("ag")...)

	// p edits the last line, esc keeps the plan
	m = send(t, m, typ("p")...)
	want(t, view(m), "--lang pl", "3 items")
	m = send(t, m, key(tea.KeyEsc))
	want(t, view(m), "3 items")
	notWant(t, view(m), "--deadline 12h")
}

func TestArmyPlanErrors(t *testing.T) {
	armyFiles(t)
	for in, msg := range map[string]string{
		"/nonexistent-T":        "no such file",
		"--private":             "no path given",
		"/tmp --lang xx":        "unknown --lang xx",
		"/tmp --deadline later": `bad --deadline "later"`,
		"/tmp --levels":         "--levels needs a value",
		"/tmp --bogus":          "unknown flag --bogus",
	} {
		m := send(t, newModel(t, fixture(t)), typ("5p"+in)...)
		want(t, view(press(t, m, key(tea.KeyEnter))), msg)
	}
	// with a broken roster the prompt still shows, then the reason
	if err := os.WriteFile(os.Getenv("ARMY_ROSTER"), []byte("not toml ["), 0o644); err != nil {
		t.Fatal(err)
	}
	m := send(t, newModel(t, fixture(t)), typ("5p/tmp")...)
	want(t, view(m), "plan: /tmp")
	want(t, view(press(t, m, key(tea.KeyEnter))), "roster.toml")
}

// A slow plan lands after a tab switch, but never over a newer one.
func TestArmyPlanLate(t *testing.T) {
	armyFiles(t)
	m := send(t, newModel(t, fixture(t)), typ("5p/nonexistent-old")...)
	nm, old := m.Update(key(tea.KeyEnter))
	m = send(t, nm.(Model), typ("p")...)
	m = send(t, m, key(tea.KeyCtrlU))
	m = send(t, m, typ(planDir(t))...)
	nm, cur := m.Update(key(tea.KeyEnter))
	m = send(t, nm.(Model), typ("1")...)
	m = send(t, m, old())
	m = send(t, m, typ("5")...)
	want(t, view(m), "planning…")
	m = send(t, m, cur(), old())
	want(t, view(m), "3 items")
}

func TestArmyPlanFits(t *testing.T) {
	armyFiles(t)
	dir := planDir(t)
	for _, w := range []int{80, 120} {
		m := send(t, newModel(t, fixture(t)), tea.WindowSizeMsg{Width: w, Height: 24})
		m = press(t, send(t, m, typ("5p"+dir)...), key(tea.KeyEnter))
		for _, keys := range []string{"", "aG", "p" + strings.Repeat(" long/path", 20)} {
			m = send(t, m, typ(keys)...)
			ls := strings.Split(m.View(), "\n")
			if len(ls) != 24 {
				t.Errorf("width %d %q: %d lines, want 24", w, keys, len(ls))
			}
			for _, l := range ls {
				if ansi.StringWidth(l) > w {
					t.Errorf("width %d: line too wide: %q", w, ansi.Strip(l))
				}
			}
		}
	}
}
