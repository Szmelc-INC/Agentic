package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/Szmelc-INC/Agentic/internal/autopilot"
	bconfig "github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
)

// realPath is PATH before TestMain replaced it (package vars initialize first).
var realPath = os.Getenv("PATH")

// fakeTasks is an in-memory tasksBackend that records every write.
type fakeTasks struct {
	snap   tasksSnap
	writes []string
	loads  int
}

func (f *fakeTasks) Load(context.Context) (tasksSnap, error) {
	f.loads++
	return f.snap, nil
}
func (f *fakeTasks) Show(_ context.Context, id string) (string, error) {
	return "---\nid: " + id + "\n---\nbody of " + id + "\n## Log\n- created", nil
}
func (f *fakeTasks) Set(_ context.Context, id string, fl []string, msg string) error {
	f.writes = append(f.writes, "set "+id+" "+strings.Join(fl, " ")+" -m "+msg)
	return nil
}
func (f *fakeTasks) Log(_ context.Context, id, msg string) error {
	f.writes = append(f.writes, "log "+id+" "+msg)
	return nil
}
func (f *fakeTasks) Answer(_ context.Context, id, text string) error {
	f.writes = append(f.writes, "answer "+id+" "+text)
	return nil
}
func (f *fakeTasks) Escalate(id, effort, _ string) error {
	f.writes = append(f.writes, "escalate "+id+" "+effort)
	return nil
}
func (f *fakeTasks) Kill(_ context.Context, j autopilot.LaneJob) error {
	f.writes = append(f.writes, "kill "+j.Lane+" "+j.Task+" "+j.Run)
	return nil
}

func taskFixture() tasksSnap {
	cfg := autopilot.DefaultConfig()
	tag := cfg.Tag
	ts := []autopilot.Task{
		{ID: "T-0001", Kind: "task", Title: "running one", Status: "doing", Prio: "P0", Tags: []string{tag}, Assignee: cfg.Assignee},
		{ID: "T-0002", Kind: "task", Title: "queued second", Status: "todo", Prio: "P1", Tags: []string{tag}},
		{ID: "T-0003", Kind: "task", Title: "queued first", Status: "todo", Prio: "P2", Tags: []string{tag}},
		{ID: "T-0004", Kind: "task", Title: "blocked one", Status: "blocked", Prio: "P1", Tags: []string{tag}, Deps: []string{"Q-0001"}},
		{ID: "T-0005", Kind: "task", Title: "untagged", Status: "inbox", Prio: "P2"},
		{ID: "T-0006", Kind: "task", Title: "secret plan 🔒", Status: "todo", Prio: "P2", Vis: "private"},
		{ID: "T-0007", Kind: "task", Title: "old done", Status: "done", Prio: "P2", Updated: "2026-12-01 10:00"},
		{ID: "T-0008", Kind: "task", Title: "new done", Status: "done", Prio: "P2", Updated: "2026-12-20 10:00"},
		{ID: "Q-0001", Kind: "q", Title: "go?", Status: "open"},
	}
	byID := func(id string) autopilot.Task {
		return ts[slices.IndexFunc(ts, func(t autopilot.Task) bool { return t.ID == id })]
	}
	lanes := []autopilot.Lane{{Key: "claude", Title: "Claude", State: "on",
		Runs:  []autopilot.LaneJob{{Lane: "claude", Task: "T-0001", Run: "ap-t-0001", Status: "active", Effort: "medium", Minutes: 7}},
		Queue: []autopilot.Queued{{Item: autopilot.Item{Task: byID("T-0003")}}, {Item: autopilot.Item{Task: byID("T-0002")}, WaitsFor: "apjob-x.service"}}}}
	return tasksSnap{Cfg: cfg, Tasks: ts, Lanes: lanes, Auto: true}
}

func newTasks(t *testing.T) (*tasksScreen, *fakeTasks) {
	t.Helper()
	f := &fakeTasks{snap: taskFixture()}
	s := &tasksScreen{be: f, active: true}
	s.Configure(Env{St: ui.New(bconfig.Default().Colors), NoColor: true})
	run(t, s, ReportMsg{})
	return s, f
}

// run feeds msgs and executes every returned command once (and its result).
func run(t *testing.T, s *tasksScreen, msgs ...tea.Msg) {
	t.Helper()
	for _, m := range msgs {
		_, c := s.Update(m, nil)
		for c != nil {
			msg := c()
			if b, ok := msg.(tea.BatchMsg); ok && len(b) == 0 {
				break
			}
			_, c = s.Update(msg, nil)
		}
	}
}

func runes(s string) []tea.Msg { return typ(s) }

func tview(s *tasksScreen) string { return ansi.Strip(s.View(nil, 140, 30)) }

func TestTasksViews(t *testing.T) {
	s, _ := newTasks(t)
	v := tview(s)
	want(t, v, "[Queue (3)]", "Not queued (3)", "Done (2)", "Questions (1)", "T-0001", "▶ active 7m", "#1", "#2 ⏸ apjob-x")
	if a, b := strings.Index(v, "T-0003"), strings.Index(v, "T-0002"); a < 0 || b < a {
		t.Fatalf("queue keeps the lane's rank order:\n%s", v)
	}
	run(t, s, key(tea.KeyRight))
	v = tview(s)
	want(t, v, "[Not queued (3)]", "blocked, waits for Q-0001", "no autopilot tag", "🔒")
	notWant(t, v, "T-0002")
	run(t, s, runes("]")...)
	v = tview(s)
	if a, b := strings.Index(v, "T-0008"), strings.Index(v, "T-0007"); a < 0 || b < a {
		t.Fatalf("done: newest first:\n%s", v)
	}
	run(t, s, runes("]")...)
	want(t, tview(s), "Q-0001", "go?")
	run(t, s, runes("]")...)
	want(t, tview(s), "[Queue (3)]") // wraps
	s.SetFilter("first")
	v = tview(s)
	want(t, v, "T-0003")
	notWant(t, v, "T-0002", "T-0001")
}

func TestTasksDetail(t *testing.T) {
	s, _ := newTasks(t)
	run(t, s, key(tea.KeyEnter))
	want(t, tview(s), "body of T-0001", "## Log")
	run(t, s, runes("j")...)
	want(t, tview(s), "body of T-0003")
}

func TestTasksActionsConfirm(t *testing.T) {
	s, f := newTasks(t)
	// Status: prompt prefilled with the current value; q and digits are text while it is open.
	run(t, s, runes("s")...)
	if !s.Captures("q") || !s.Captures("1") {
		t.Fatal("an open prompt must capture every key")
	}
	run(t, s, key(tea.KeyCtrlU))
	run(t, s, runes("done")...)
	run(t, s, key(tea.KeyEnter))
	want(t, tview(s), "sz set T-0001 status=done? y = yes")
	run(t, s, runes("n")...) // anything but y cancels
	if len(f.writes) != 0 {
		t.Fatalf("cancelled action wrote: %v", f.writes)
	}
	run(t, s, runes("p")...)
	run(t, s, key(tea.KeyBackspace), key(tea.KeyBackspace))
	run(t, s, runes("p3")...)
	run(t, s, key(tea.KeyEnter))
	run(t, s, runes("y")...)
	run(t, s, runes("e")...) // effort: medium → high prefilled
	run(t, s, key(tea.KeyEnter))
	run(t, s, runes("y")...)
	run(t, s, runes("x")...)
	want(t, tview(s), "kill the Claude run of T-0001")
	run(t, s, runes("y")...)
	run(t, s, runes("c")...)
	run(t, s, runes("hello q1")...)
	run(t, s, key(tea.KeyEnter))
	run(t, s, runes("y")...)
	run(t, s, runes("j")...) // T-0003
	run(t, s, runes("t")...)
	run(t, s, runes(", top , x")...)
	run(t, s, key(tea.KeyEnter))
	run(t, s, runes("y")...)
	run(t, s, runes("d")...)
	run(t, s, runes("t-0002 bad")...)
	run(t, s, key(tea.KeyEnter))
	want(t, tview(s), `bad dep "BAD"`)
	run(t, s, runes("b")...)
	run(t, s, key(tea.KeyEnter)) // no reason: refused
	want(t, tview(s), "a reason is required")
	run(t, s, runes("b")...)
	run(t, s, runes("needs Sernik")...)
	run(t, s, key(tea.KeyEnter))
	run(t, s, runes("y")...)
	run(t, s, runes("x")...)
	want(t, tview(s), "T-0003 has no run to kill")
	run(t, s, key(tea.KeyRight)) // Not queued: T-0004 is blocked first (P1)
	run(t, s, runes("b")...)
	want(t, tview(s), "unblock T-0004")
	run(t, s, runes("y")...)
	run(t, s, key(tea.KeyLeft), key(tea.KeyLeft)) // Questions
	run(t, s, runes("A")...)
	run(t, s, runes("TAK")...)
	run(t, s, key(tea.KeyEnter))
	run(t, s, runes("y")...)
	wantW := []string{
		"set T-0001 prio=P3 -m " + tuiWhy,
		"escalate T-0001 high",
		"kill claude T-0001 ap-t-0001",
		"log T-0001 hello q1",
		"set T-0003 tags=" + autopilot.DefaultConfig().Tag + ",top,x -m " + tuiWhy,
		"set T-0003 status=blocked -m blocked: needs Sernik",
		"set T-0004 status=todo -m unblocked " + tuiWhy,
		"answer Q-0001 TAK",
	}
	if strings.Join(f.writes, "\n") != strings.Join(wantW, "\n") {
		t.Fatalf("writes:\n%s\nwant:\n%s", strings.Join(f.writes, "\n"), strings.Join(wantW, "\n"))
	}
}

// The core hands every key to a tab that captures it (q would quit otherwise).
func TestTabCapturesKeys(t *testing.T) {
	m := newModel(t, fixture(t))
	i := slices.IndexFunc(m.screens, func(s Screen) bool { return s.Title() == tasksTitle })
	if i < 0 {
		t.Fatal("no Tasks tab")
	}
	if i != 7 {
		t.Fatalf("Tasks is tab %d, want 8", i+1)
	}
	f := &fakeTasks{snap: taskFixture()}
	ts := m.screens[i].(*tasksScreen)
	m = send(t, m, typ("8")...)
	ts.be, ts.loading = f, false // the core's first load never ran: send drops commands
	run(t, ts, ReportMsg{})
	m = send(t, m, typ("c")...)
	m = send(t, m, typ("q1")...)
	if m.quitting || m.active != i {
		t.Fatalf("prompt lost keys: quitting=%v active=%d", m.quitting, m.active)
	}
	want(t, view(m), "comment on T-0001", "q1")
	m = send(t, m, key(tea.KeyEsc), typ("q")[0])
	if !m.quitting {
		t.Fatal("q after the prompt closed must quit")
	}
}

// End to end against the real sz CLI on a temporary SZTAB store.
func TestTasksRealSz(t *testing.T) {
	t.Setenv("PATH", realPath) // TestMain hides the real PATH
	if _, err := exec.LookPath("sz"); err != nil {
		t.Skip("sz not on PATH")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	t.Setenv("SZ_ROOT", root)
	t.Setenv("SZ_BY", "tui-test")
	for _, a := range [][]string{{"init", "-q"}, {"config", "user.email", "t@example.invalid"}, {"config", "user.name", "t"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	for _, a := range [][]string{{"add", "task", "first task", "-p", "P1", "-t", "autopilot"}, {"add", "q", "really?"}} {
		if out, err := exec.Command("sz", a...).CombinedOutput(); err != nil {
			t.Fatalf("sz %v: %v %s", a, err, out)
		}
	}
	s := &tasksScreen{active: true}
	s.Configure(Env{St: ui.New(bconfig.Default().Colors), NoColor: true})
	run(t, s, ReportMsg{})
	if s.err != nil {
		t.Fatal(s.err)
	}
	s.view = tvWaiting
	want(t, tview(s), "T-0001", "first task", "no autopilot", "the autopilot is not set up")
	run(t, s, runes("b")...)
	run(t, s, runes("waits for a human")...)
	run(t, s, key(tea.KeyEnter))
	run(t, s, runes("y")...)
	run(t, s, runes("c")...)
	run(t, s, runes("note from the tab")...)
	run(t, s, key(tea.KeyEnter))
	run(t, s, runes("y")...)
	want(t, tview(s), "logged on T-0001", "blocked")
	run(t, s, key(tea.KeyEnter))
	v := tview(s)
	want(t, v, "tui-test: status: inbox → blocked", "blocked: waits for a human", "tui-test: note from the tab")
	md, _ := filepath.Glob(filepath.Join(root, "sztab", "tasks", "T-0001-*.md"))
	if len(md) != 1 {
		t.Fatalf("task file: %v", md)
	}
	b, _ := os.ReadFile(md[0])
	if !strings.Contains(string(b), "status: blocked") {
		t.Fatalf("sz store not updated:\n%s", b)
	}
	out, _ := exec.Command("git", "-C", root, "log", "--format=%an %s").CombinedOutput()
	if !strings.Contains(string(out), "tui-test") {
		t.Fatalf("writes must be sz commits by the actor:\n%s", out)
	}
}

// A hidden Tasks tab skips the 30 s reloads and catches up once when shown.
func TestTasksLoadOnlyWhileActive(t *testing.T) {
	f := &fakeTasks{snap: taskFixture()}
	s := &tasksScreen{be: f}
	s.Configure(Env{St: ui.New(bconfig.Default().Colors), NoColor: true})
	run(t, s, ReportMsg{}, ReportMsg{})
	if f.loads != 0 {
		t.Fatalf("hidden tab loaded %d times", f.loads)
	}
	c := s.SetActive(true)
	if c == nil {
		t.Fatal("showing a stale tab must reload")
	}
	run(t, s, c())
	if f.loads != 1 {
		t.Fatalf("loads = %d, want 1", f.loads)
	}
	if s.SetActive(true) != nil {
		t.Fatal("a fresh tab must not reload on activation")
	}
	run(t, s, ReportMsg{})
	if f.loads != 2 {
		t.Fatalf("active tab: loads = %d, want 2", f.loads)
	}
	s.SetActive(false)
	run(t, s, ReportMsg{})
	if f.loads != 2 {
		t.Fatalf("hidden again: loads = %d, want 2", f.loads)
	}
}
