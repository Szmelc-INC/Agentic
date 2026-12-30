package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

const testRoster = `
[[worker]]
name = "zz-test"
title = "ZZ test worker"
kind = "api"
tier = "mass"
window = 1000
latency = 1.0
keys = ["1", "2"]
[[worker.buckets]]
name = "bk"
models = ["m1"]
[[worker.buckets.limits]]
unit = "requests"
per = "day"
value = 10
src = "DOC"
`

// armyFiles points the army tool at its own roster overlay and a ledger with
// 3 of 10 requests spent on key 1 and key 2 closed by a 429.
func armyFiles(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	rp, lp := filepath.Join(dir, "roster.toml"), filepath.Join(dir, "ledger.json")
	if err := os.WriteFile(rp, []byte(testRoster), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARMY_ROSTER", rp)
	t.Setenv("ARMY_LEDGER", lp)
	r, err := roster.Load(rp)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := r.Find("zz-test")
	now := time.Now()
	if err := quota.Update(lp, func(st *quota.State) ([]quota.Event, error) {
		_, e1 := st.Take(w, "1", w.Buckets[0], 3, 0, now, time.UTC)
		e2 := st.Mark(w, "2", w.Buckets[0], now.Add(time.Hour), false, "quota-429", now, time.UTC)
		return []quota.Event{e1, e2}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// press sends one key and feeds the result of its command back.
func press(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	nm, cmd := m.Update(msg)
	m = nm.(Model)
	if cmd != nil {
		switch l := cmd().(type) {
		case armyLoadMsg, armyPlanMsg, armyScanPlanMsg, armyScanCacheMsg:
			m = send(t, m, l)
		}
	}
	return m
}

func TestArmyWorkersViews(t *testing.T) {
	armyFiles(t)
	m := send(t, newModel(t, fixture(t)), typ("5")...)
	m = press(t, m, key(tea.KeyRight))
	want(t, view(m), "[Roster]", "gemini", "tier", "Shape")
	m = send(t, m, typ("/zz-test")...)
	m = send(t, m, key(tea.KeyEnter))
	want(t, view(m), "ZZ test worker", "army take zz-test bk")
	notWant(t, view(m), "mercury")
	m = send(t, m, append(typ("/"), key(tea.KeyEsc))...)

	m = press(t, m, key(tea.KeyRight))
	v := view(m)
	want(t, v, "[Quota]", "shared quota ledger", "3/10", "exhausted", "closed", "(a: all)")
	notWant(t, v, "mercury", "--all")
	m = send(t, m, typ("a")...)
	notWant(t, view(m), "untouched limit(s)")

	m = press(t, m, key(tea.KeyRight))
	want(t, view(m), "[Plan]", "no plan yet")

	m = press(t, m, key(tea.KeyRight))
	want(t, view(m), "[Events]", "take", "mark", "quota-429")
	m = press(t, m, key(tea.KeyRight))
	want(t, view(m), "[Scan]", "no scan yet")
	m = press(t, m, key(tea.KeyRight)) // wraps
	want(t, view(m), "[Providers]", "PROVIDER")
}

func TestArmyWorkersFit(t *testing.T) {
	armyFiles(t)
	for _, w := range []int{80, 120} {
		m := send(t, newModel(t, fixture(t)), tea.WindowSizeMsg{Width: w, Height: 24})
		m = send(t, m, typ("5")...)
		for range avCount {
			m = press(t, m, key(tea.KeyRight))
			m = send(t, m, typ("aGJJ")...)
			ls := strings.Split(m.View(), "\n")
			if len(ls) != 24 {
				t.Errorf("width %d: %d lines, want 24", w, len(ls))
			}
			for _, l := range ls {
				if ansi.StringWidth(l) > w {
					t.Errorf("width %d: line too wide: %q", w, ansi.Strip(l))
				}
			}
		}
	}
}

// A load that lands after the user left the tab still reaches it.
func TestArmyLoadAfterTabSwitch(t *testing.T) {
	armyFiles(t)
	m := send(t, newModel(t, fixture(t)), typ("5")...)
	nm, cmd := m.Update(key(tea.KeyRight))
	m = nm.(Model)
	want(t, view(m), "loading…")
	m = send(t, m, typ("1")...)
	m = send(t, m, cmd())
	m = send(t, m, typ("5")...)
	want(t, view(m), "[Roster]", "Shape")
	if a := m.activeScreen().(*armyScreen); a.SetActive(false) != nil {
		t.Error("a hidden tab must not read files")
	}
}

func TestArmyBrokenRoster(t *testing.T) {
	armyFiles(t)
	if err := os.WriteFile(os.Getenv("ARMY_ROSTER"), []byte("not toml ["), 0o644); err != nil {
		t.Fatal(err)
	}
	m := send(t, newModel(t, fixture(t)), typ("5")...)
	m = press(t, m, key(tea.KeyRight))
	want(t, view(m), "army: ", "roster.toml", "r reloads")
	m = press(t, m, key(tea.KeyLeft))
	want(t, view(m), "PROVIDER", "claude")
}
