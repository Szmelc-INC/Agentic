package tui

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Szmelc-INC/Agentic/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic/internal/autopilot"
	bconfig "github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
	"github.com/Szmelc-INC/Agentic/internal/gpugate"
)

var update = flag.Bool("update", false, "rewrite the golden frames in testdata")

const longDir = "/home/user/.local/share/agentic/wrapi-lane/wt/T-0020-1-with-a-long-name-that-does-not-fit-in-eighty-columns"

// lanesFixture is a fixed snapshot: every lane kind, each in another state.
func lanesFixture() controlData {
	q := func(id, title string) autopilot.Queued {
		return autopilot.Queued{Item: autopilot.Item{Task: autopilot.Task{ID: id, Title: title, Prio: "P1"}, Rank: 5}}
	}
	gate := gpugate.State{Open: false, Reason: "game:70", Source: "live"}
	claude := autopilot.Lane{Key: "claude", Title: "Claude", Provider: "claude", Model: "opus", State: "on", Max: 2,
		Guards: []string{"5h spawn stop 88%, hold 97%, kill 99%", "fast failures 0/2"},
		Runs: []autopilot.LaneJob{{Lane: "claude", Provider: "claude", Task: "T-0010", Title: "build the thing", Run: "ap-t-0010.service", Model: "opus",
			Effort: "high", Status: "active", Attempt: 2, Minutes: 12, Dirs: []string{"/tmp/ap/T-0010-Repo", "/home/user/.centrala/ws/20261225-1400-ap-t-0010"}, LastLog: "14:58 tests green"}},
		Queue: []autopilot.Queued{q("T-0011", "next claude task"), q("T-0012", "another one")},
		Last:  []autopilot.LaneResult{{Task: "T-0009", Title: "older task", Status: "done", At: t0.Add(-time.Hour), Info: "after 20 min"}},
		Log:   []string{"2026-12-25 14:48:00 spawn T-0010 model=opus effort=high"}}
	wrapi := autopilot.Lane{Key: "wrapi", Title: "WrAPI", Provider: "wrapi", Model: "pool", State: "on", Max: 1, Guards: []string{"one run per driver", "min score 60"},
		Runs: []autopilot.LaneJob{{Lane: "wrapi", Provider: "wrapi", Task: "T-0020", Title: "research it", Run: "agent-1225-1450-aaaa", Identity: "Skajnet",
			Model: "chatgpt", Status: "running", Attempt: 1, Minutes: 10, Dirs: []string{longDir}, LastLog: "step 7"}},
		Queue: []autopilot.Queued{q("T-0021", "more research")},
		Last:  []autopilot.LaneResult{{Task: "T-0019", Title: "old research", Status: "failed", At: t0.Add(-2 * time.Hour), Info: "try 1 on google-ai"}}}
	local := autopilot.Lane{Key: "local", Title: "Local", Provider: "ollama", Model: "qwen:q4", State: "hold", Why: "GPU gate closed: game:70", Max: 1,
		Guards: []string{"GPU quiet gate", "one run at a time"},
		Runs: []autopilot.LaneJob{{Lane: "local", Provider: "ollama", Task: "T-0030", Title: "long chore", Run: "agent-1225-1400-bbbb", Model: "qwen:q4",
			Status: "paused", Attempt: 1, Minutes: 60, Dirs: []string{"/home/user/.local/share/agentic/local-lane/out/T-0030/1-1"}}}}
	router := autopilot.Lane{Key: "router", Title: "Router", Provider: "router", Model: "auto", State: "off", Why: "not enabled in autopilot.json", Max: 1}
	glm := autopilot.Lane{Key: "router-glm", Title: "GLM", Provider: "zai", Model: "zai/glm-4.7-flash", State: "stopped", Max: 1,
		Guards: []string{"today 3/100 requests, 0 errors, used 0%"},
		Runs: []autopilot.LaneJob{{Lane: "router-glm", Provider: "zai", Task: "T-0040", Title: "short text", Run: "router-glm", Model: "zai/glm-4.7-flash",
			Status: "active", Attempt: 1, Dirs: []string{"/home/user/.local/share/agentic/router-lane/out/T-0040"}}},
		Last: []autopilot.LaneResult{{Task: "T-0039", Title: "older text", Status: "done", At: t0.Add(-3 * time.Hour), Info: "via zai/glm-4.7-flash → /out/1.md"}}}
	return controlData{
		View: autopilot.View{At: t0, State: "on", Mode: "AUTO", Live: "NORMAL", Model: "opus", Effort: "high", Max: 2, Timer: true, Trickle: true,
			Plan: &plan.Result{Tier: "HIGH", Agents: 2, U5: 0.25, U7: 0.5, M5: 90, H7: 80, Src: "live"}, LastTick: "15:00", Gate: &gate,
			Workers: []autopilot.Worker{{ID: "T-0010", Minutes: 12, Run: 2, Effort: "high"}}, Queue: claude.Queue,
			Log: []string{"2026-12-25 14:59:00 tick mode=AUTO"}},
		Lanes: []autopilot.Lane{claude, wrapi, local, router, glm},
		Reg:   []regPoint{{0.1, 0.4, 1, 2, "regulate L1→L2"}, {0.3, 0.42, 2, 3, "regulate L2→L3 under"}},
	}
}

// lanesModel opens F12 on the fixture.
func lanesModel(t *testing.T, w, h int) (Model, *controlSection) {
	t.Helper()
	r := fixture(t)
	m := New(Options{St: ui.New(bconfig.Default().Colors), NoColor: true, Now: func() time.Time { return t0 },
		Gather: func(context.Context) state.Report { return r }})
	eng, _ := fakeEngine(t)
	c := secOf[*controlSection](t, m)
	c.open = func() (*autopilot.Engine, error) { return eng, nil }
	return send(t, m, reportMsg{r}, tea.WindowSizeMsg{Width: w, Height: h}, fkeyMsg(12), controlMsg{d: lanesFixture()}), c
}

func TestAutopilotsGolden(t *testing.T) {
	for _, size := range [][2]int{{120, 44}, {80, 30}} {
		for tab, name := range []string{"central", "claude", "wrapi", "local", "router", "glm"} {
			m, _ := lanesModel(t, size[0], size[1])
			m = send(t, m, typ(fmt.Sprint(tab+1))...)
			var lines []string
			for _, l := range strings.Split(view(m), "\n") {
				if n := lipgloss.Width(l); n > size[0] {
					t.Errorf("%s: line of %d cells at width %d: %q", name, n, size[0], l)
				}
				lines = append(lines, strings.TrimRight(l, " "))
			}
			if len(lines) > size[1] {
				t.Errorf("%s: %d lines at height %d", name, len(lines), size[1])
			}
			got := strings.Join(lines, "\n") + "\n"
			f := filepath.Join("testdata", fmt.Sprintf("autopilots-%s-%d.txt", name, size[0]))
			if *update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s differs (go test ./internal/agentic/tui -run Golden -update):\n%s", f, got)
			}
		}
	}
}

func TestAutopilotsTabs(t *testing.T) {
	m, c := lanesModel(t, 120, 44)
	want(t, view(m), "1 Central", "2 Claude", "3 WrAPI", "4 Local", "5 Router", "6 GLM", "T-0010", "T-0020", "T-0030", "T-0040", "esc: back to Status")
	m = send(t, m, typ("3")...)
	if m.sec < 0 || c.tab != 2 {
		t.Fatalf("3 must open the WrAPI tab: sec %d tab %d", m.sec, c.tab)
	}
	notWant(t, view(m), "T-0010")
	m = send(t, m, key(tea.KeyTab), typ("9")[0]) // 9: no such lane
	if c.tab != 3 {
		t.Fatalf("tab %d, want 3", c.tab)
	}
	m = send(t, m, key(tea.KeyShiftTab), key(tea.KeyShiftTab), key(tea.KeyShiftTab), key(tea.KeyShiftTab))
	if c.tab != 5 {
		t.Fatalf("shift+tab must wrap to the last lane, got %d", c.tab)
	}
	// the path is wrapped, never cut
	m80, _ := lanesModel(t, 80, 30)
	m80 = send(t, m80, typ("3")...)
	if v := strings.ReplaceAll(strings.ReplaceAll(view(m80), "\n", ""), " ", ""); !strings.Contains(v, longDir) {
		t.Errorf("the worktree path is cut:\n%s", view(m80))
	}
	m = send(t, m, key(tea.KeyEsc))
	if m.sec >= 0 {
		t.Fatal("esc must leave the section")
	}
}

func TestAutopilotsConfirm(t *testing.T) {
	m, c := lanesModel(t, 120, 44)
	m = send(t, m, typ("2x")...)
	want(t, view(m), "kill T-0010 (ap-t-0010.service)?", "y = yes")
	d := lanesFixture()
	d.Lanes[0].Runs[0].Task, d.Lanes[0].Runs[0].Run = "T-0099", "ap-t-0099.service"
	m = send(t, m, controlMsg{d: d}) // a reload must not retarget the question
	want(t, view(m), "kill T-0010")
	for _, k := range []tea.Msg{key(tea.KeyEsc), typ("q")[0], typ("3")[0], key(tea.KeyTab)} { // every key but y is a no, and only that
		m = send(t, m, k)
		if m.sec < 0 || m.quitting || c.confirm != nil || c.tab != 1 {
			t.Fatalf("%v: sec %d quitting %v confirm %v tab %d", k, m.sec, m.quitting, c.confirm, c.tab)
		}
		m = send(t, m, typ("x")...)
	}
	m = send(t, m, typ("n")...)
	m = send(t, m, typ("4s")...)
	want(t, view(m), "stop Local?")
	m = send(t, m, typ("n")...)
	nm, cmd := m.Update(typ("+")[0]) // Local: one GPU, one run
	if m = nm.(Model); cmd != nil || c.eng.LocalMax() != 1 {
		t.Fatal("the local cap must stay at 1")
	}
	want(t, view(m), "one GPU")
	m = send(t, m, typ("5s")...) // off lane: nothing to switch
	want(t, view(m), "Router is off")
	m = send(t, m, typ("6x")...)
	want(t, view(m), "it ends by itself")
	m = send(t, m, typ("+")...)
	want(t, view(m), "autopilot.json")
	m = send(t, m, typ("s")...)
	want(t, view(m), "start GLM?")
	if c.confirm == nil {
		t.Fatal("start must ask too")
	}
}

// s, y on a lane tab reaches the engine.
func TestAutopilotsSwitchLane(t *testing.T) {
	m, c := lanesModel(t, 120, 44)
	m = send(t, m, typ("3s")...)
	nm, cmd := m.Update(typ("y")[0])
	if cmd == nil {
		t.Fatal("y ran nothing")
	}
	m = send(t, nm.(Model), cmd())
	want(t, view(m), "WrAPI stopped")
	if !c.eng.St.Has("wrapi/stopped") {
		t.Fatal("the lane is not stopped")
	}
}
