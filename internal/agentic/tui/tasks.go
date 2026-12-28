package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/Szmelc-INC/Agentic/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic/internal/autopilot"
)

// The Tasks tab (8) lists every SZTAB task in three views (the autopilot's
// queue in rank order with its lane, the tasks no queue takes and why, done)
// plus the questions, and edits them. It reads `sz ls --all --json` and
// `sz show`; it writes only through `sz set`, `sz log` and `sz answer` (one
// writer, every change a git commit in the store), and through the autopilot
// for escalate and kill. Nothing it shows leaves the machine.

const tasksTitle = "Tasks"

// Views of the tab.
const (
	tvQueue = iota
	tvWaiting
	tvDone
	tvQuestions
	tvCount
)

var tvNames = [tvCount]string{"Queue", "Not queued", "Done", "Questions"}

// tasksSnap is one load: the listing, the autopilot's lanes (queues and
// running work, empty without an autopilot) and the config that ranks them.
type tasksSnap struct {
	Cfg   autopilot.Config
	Tasks []autopilot.Task
	Lanes []autopilot.Lane
	Auto  bool   // the autopilot is set up: Lanes are real
	Note  string // why there is no queue, when !Auto
}

// tasksBackend is where the tab reads and writes (tests inject a fake).
type tasksBackend interface {
	Load(ctx context.Context) (tasksSnap, error)
	Show(ctx context.Context, id string) (string, error)
	Set(ctx context.Context, id string, fields []string, msg string) error
	Log(ctx context.Context, id, msg string) error
	Answer(ctx context.Context, id, text string) error
	Escalate(id, effort, why string) error
	Kill(ctx context.Context, j autopilot.LaneJob) error
}

// szBackend is the real backend: the sz CLI plus the autopilot engine.
type szBackend struct {
	src    autopilot.SzTasks
	cfg    autopilot.Config
	cfgErr error
	eng    *autopilot.Engine // nil without an autopilot state directory
}

func newSzBackend() *szBackend {
	cfg, err := autopilot.LoadConfig(autopilot.ConfigPath())
	if err != nil {
		cfg = autopilot.DefaultConfig()
	}
	// Changes made here are the human's: keep their SZ_BY (sz's own default
	// when unset), never the autopilot's assignee.
	b := &szBackend{cfg: cfg, cfgErr: err, src: autopilot.SzTasks{Cmd: cmp.Or(cfg.Commands.Tasks, "sz"), By: os.Getenv("SZ_BY")}}
	if err == nil {
		if _, e := os.Stat(cfg.StateDir); e == nil {
			b.eng = autopilot.New(cfg)
		}
	}
	return b
}

func (b *szBackend) Load(ctx context.Context) (tasksSnap, error) {
	s := tasksSnap{Cfg: b.cfg}
	if b.cfgErr == nil && b.eng != nil {
		// One listing: the lanes are built from it, the views reuse it.
		var err error
		if _, s.Lanes, s.Tasks, err = b.eng.LookLanesTasks(ctx, 0); err != nil {
			return tasksSnap{}, err
		}
		s.Auto = true
		return s, nil
	}
	tasks, err := b.src.List(ctx)
	if err != nil {
		return tasksSnap{}, err
	}
	s.Tasks = tasks
	if b.cfgErr != nil {
		s.Note = "autopilot config: " + b.cfgErr.Error()
	} else {
		s.Note = "the autopilot is not set up on this machine: no queue"
	}
	return s, nil
}

func (b *szBackend) Show(ctx context.Context, id string) (string, error) { return b.src.Show(ctx, id) }
func (b *szBackend) Set(ctx context.Context, id string, f []string, msg string) error {
	return b.src.Set(ctx, id, f, msg)
}
func (b *szBackend) Log(ctx context.Context, id, msg string) error { return b.src.Log(ctx, id, msg) }
func (b *szBackend) Answer(ctx context.Context, id, text string) error {
	return b.src.Answer(ctx, id, text)
}

var errNoAutopilot = errors.New("the autopilot is not set up on this machine")

func (b *szBackend) Escalate(id, effort, why string) error {
	if b.eng == nil {
		return errNoAutopilot
	}
	return b.eng.Escalate(id, effort, why)
}

func (b *szBackend) Kill(ctx context.Context, j autopilot.LaneJob) error {
	if b.eng == nil {
		return errNoAutopilot
	}
	return b.eng.KillRun(ctx, j.Lane, j.Task, j.Run)
}

// taskRow is one line of a view.
type taskRow struct {
	T    autopilot.Task
	Lane string             // lane title (queue view)
	Note string             // place in the lane, run state, why not queued
	Job  *autopilot.LaneJob // the run working on it, if any
}

// buildTaskRows splits a snapshot into the views. Queue: running work first,
// then each lane's queue in the autopilot's rank order. Not queued: every
// other open task with the reason. Done: done and dropped, newest first.
func buildTaskRows(s tasksSnap) [tvCount][]taskRow {
	var rows [tvCount][]taskRow
	byID := map[string]autopilot.Task{}
	for _, t := range s.Tasks {
		byID[t.ID] = t
	}
	placed := map[string]bool{}
	for _, l := range s.Lanes {
		for _, j := range l.Runs {
			t, ok := byID[j.Task]
			if !ok || placed[j.Task] {
				continue
			}
			j := j
			placed[j.Task] = true
			rows[tvQueue] = append(rows[tvQueue], taskRow{T: t, Lane: l.Title, Job: &j,
				Note: fmt.Sprintf("▶ %s %dm", cmp.Or(j.Status, "running"), j.Minutes)})
		}
	}
	for _, l := range s.Lanes {
		for i, q := range l.Queue {
			if placed[q.ID] {
				continue
			}
			t, ok := byID[q.ID]
			if !ok {
				t = q.Task
			}
			placed[q.ID] = true
			note := fmt.Sprintf("#%d", i+1)
			if q.WaitsFor != "" {
				note += " ⏸ " + strings.TrimSuffix(q.WaitsFor, ".service") // parked on a long job
			}
			if l.State != "" && l.State != "on" {
				note += " · lane " + l.State
			}
			rows[tvQueue] = append(rows[tvQueue], taskRow{T: t, Lane: l.Title, Note: note})
		}
	}
	why := s.Cfg.NotQueued(s.Tasks)
	for _, t := range s.Tasks {
		switch {
		case t.Kind == "q":
			rows[tvQuestions] = append(rows[tvQuestions], taskRow{T: t, Note: t.Status})
		case t.Kind != "task" || placed[t.ID]:
		case t.Status == "done" || t.Status == "dropped":
			rows[tvDone] = append(rows[tvDone], taskRow{T: t, Note: t.Status})
		default:
			note := why[t.ID]
			switch {
			case note != "":
			case !s.Auto:
				note = "no autopilot"
			default:
				note = "lane " + cmp.Or(s.Cfg.LaneOf(t), "claude") + " is off"
			}
			rows[tvWaiting] = append(rows[tvWaiting], taskRow{T: t, Note: note})
		}
	}
	newest := func(a, b taskRow) int { return cmp.Compare(b.T.Updated, a.T.Updated) }
	slices.SortStableFunc(rows[tvDone], newest)
	slices.SortStableFunc(rows[tvWaiting], func(a, b taskRow) int { return cmp.Compare(a.T.Prio, b.T.Prio) })
	slices.SortStableFunc(rows[tvQuestions], func(a, b taskRow) int {
		return cmp.Or(cmp.Compare(qClosed(a.T), qClosed(b.T)), newest(a, b))
	})
	return rows
}

func qClosed(t autopilot.Task) int {
	if t.Status == "open" {
		return 0
	}
	return 1
}

// secretish reports items whose content must stay on this machine.
func secretish(t autopilot.Task) bool {
	return t.Vis == "private" || t.Vis == "secret" || t.Kind == "secret" || slices.Contains(t.Tags, "private") || strings.Contains(t.Title, "🔒")
}

// taskAct is an action waiting for its y.
type taskAct struct {
	label string
	run   func(ctx context.Context, be tasksBackend) (string, error)
}

// taskAsk is an open text prompt; then turns the answer into an action.
type taskAsk struct {
	label string
	in    textinput.Model
	then  func(v string) (*taskAct, error)
}

type tasksMsg struct {
	snap  tasksSnap
	err   error
	flash string
}

func (tasksMsg) ScreenTitle() string { return tasksTitle }

type taskShowMsg struct {
	id, text string
	err      error
}

func (taskShowMsg) ScreenTitle() string { return tasksTitle }

type tasksScreen struct {
	env     Env
	be      tasksBackend
	snap    *tasksSnap
	rows    [tvCount][]taskRow
	err     error
	loading bool
	active  bool // the visible tab: reports reload only then
	stale   bool // a report landed while hidden: reload on activation
	view    int
	cursor  [tvCount]int
	filter  string

	detail     bool
	detailID   string
	detailText string
	detailOff  int

	ask     *taskAsk
	confirm *taskAct
	flash   string
}

func init() { RegisterScreen(80, func() Screen { return &tasksScreen{} }) }

func (s *tasksScreen) Configure(e Env) { s.env = e }

// SetActive: showing the tab catches up on the reports it skipped while hidden.
func (s *tasksScreen) SetActive(a bool) tea.Cmd {
	s.active = a
	if a && s.stale {
		s.stale = false
		return s.do(nil)
	}
	return nil
}
func (s *tasksScreen) Title() string { return tasksTitle }
func (s *tasksScreen) SetFilter(f string) {
	s.filter = f
	s.clampAll()
}

// Captures: a prompt or a confirmation takes every key (q, digits, tab …).
func (s *tasksScreen) Captures(string) bool { return s.ask != nil || s.confirm != nil }

func (s *tasksScreen) Keys() []Key {
	return []Key{{"←/→ [ ]", "view: queue, not queued, done, questions"}, {"↑/↓ j/k", "select"}, {"enter", "detail (body + log)"},
		{"J/K", "scroll the detail"}, {"s", "status"}, {"p", "prio"}, {"t", "tags"}, {"d", "deps"}, {"a", "assignee"},
		{"b", "block (reason) / unblock"}, {"c", "comment (sz log)"}, {"e", "escalate the next run"}, {"x", "kill its run"},
		{"A", "answer a question"}}
}

func (s *tasksScreen) backend() tasksBackend {
	if s.be == nil {
		s.be = newSzBackend()
	}
	return s.be
}

// do runs an action (nil = just reload) and a fresh load, off the UI loop.
func (s *tasksScreen) do(act func(context.Context, tasksBackend) (string, error)) tea.Cmd {
	if act == nil && s.loading {
		return nil
	}
	s.loading = true
	be := s.backend()
	return func() tea.Msg {
		var m tasksMsg
		ctx := context.Background()
		if act != nil {
			var err error
			if m.flash, err = act(ctx, be); err != nil {
				m.flash = "failed: " + err.Error()
			}
		}
		m.snap, m.err = be.Load(ctx)
		return m
	}
}

// show loads the detail of the selected item.
func (s *tasksScreen) show() tea.Cmd {
	r := s.selected()
	if !s.detail || r == nil {
		return nil
	}
	id := r.T.ID
	if id == s.detailID {
		return nil
	}
	s.detailID, s.detailText, s.detailOff = id, "loading…", 0
	if r.T.Kind == "secret" {
		s.detailText = "secret: decrypt it with `sz secret show " + id + "` yourself"
		return nil
	}
	be := s.backend()
	return func() tea.Msg {
		txt, err := be.Show(context.Background(), id)
		return taskShowMsg{id: id, text: txt, err: err}
	}
}

// stripFront drops the "---" frontmatter of `sz show` (the row and the head
// line already say it).
func stripFront(txt string) string {
	if rest, ok := strings.CutPrefix(txt, "---\n"); ok {
		if _, body, ok := strings.Cut(rest, "\n---\n"); ok {
			return strings.TrimLeft(body, "\n")
		}
	}
	return txt
}

// detailHead is one line with the fields of id the list leaves out.
func (s *tasksScreen) detailHead(id string) string {
	if s.snap == nil {
		return ""
	}
	i := slices.IndexFunc(s.snap.Tasks, func(t autopilot.Task) bool { return t.ID == id })
	if i < 0 {
		return ""
	}
	t := s.snap.Tasks[i]
	f := []string{t.ID, t.Title, "status " + t.Status, "prio " + t.Prio, "visibility " + cmp.Or(t.Vis, "public")}
	if t.Assignee != "" {
		f = append(f, "assignee "+t.Assignee)
	}
	if len(t.Tags) > 0 {
		f = append(f, "tags "+strings.Join(t.Tags, ","))
	}
	if len(t.Deps) > 0 {
		f = append(f, "deps "+strings.Join(t.Deps, ","))
	}
	if t.Updated != "" {
		f = append(f, "updated "+t.Updated)
	}
	return s.env.St.Header.Render(strings.Join(f, " · ")) + "\n\n"
}

func (s *tasksScreen) visible() []taskRow {
	if s.filter == "" {
		return s.rows[s.view]
	}
	var out []taskRow
	for _, r := range s.rows[s.view] {
		t := r.T
		if contains(s.filter, t.ID, t.Title, t.Status, t.Prio, t.Assignee, strings.Join(t.Tags, ","), r.Lane, r.Note) {
			out = append(out, r)
		}
	}
	return out
}

func (s *tasksScreen) selected() *taskRow {
	v := s.visible()
	if c := s.cursor[s.view]; c < len(v) {
		return &v[c]
	}
	return nil
}

func (s *tasksScreen) clampAll() {
	keep := s.view
	for i := range tvCount {
		s.view = i
		s.cursor[i] = max(0, min(s.cursor[i], len(s.visible())-1))
	}
	s.view = keep
}

func (s *tasksScreen) Update(msg tea.Msg, _ *state.Report) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case ReportMsg:
		if !s.active {
			s.stale = true // hidden: sz ls + the lanes wait until the tab is shown
			return s, nil
		}
		return s, s.do(nil)
	case tasksMsg:
		s.loading = false
		if msg.flash != "" {
			s.flash = msg.flash
		}
		s.err = msg.err
		if msg.err == nil {
			keep := ""
			if r := s.selected(); r != nil {
				keep = r.T.ID
			}
			s.snap, s.rows = &msg.snap, buildTaskRows(msg.snap)
			s.clampAll()
			if i := slices.IndexFunc(s.visible(), func(r taskRow) bool { return r.T.ID == keep }); keep != "" && i >= 0 {
				s.cursor[s.view] = i // the selection follows its task when the order changes
			}
			if s.detail {
				s.detailID = "" // reload the detail: the log may have grown
				return s, s.show()
			}
		}
	case taskShowMsg:
		if msg.id == s.detailID {
			s.detailText = s.detailHead(msg.id) + stripFront(msg.text)
			if msg.err != nil {
				s.detailText = "sz show " + msg.id + ": " + msg.err.Error()
			}
		}
	case tea.KeyMsg:
		return s, s.key(msg)
	}
	return s, nil
}

func (s *tasksScreen) key(msg tea.KeyMsg) tea.Cmd {
	k := msg.String()
	if a := s.ask; a != nil {
		switch k {
		case "esc":
			s.ask = nil
		case "enter":
			s.ask = nil
			act, err := a.then(strings.TrimSpace(a.in.Value()))
			switch {
			case err != nil:
				s.flash = err.Error()
			case act != nil:
				s.confirm = act
			}
		default:
			var c tea.Cmd
			a.in, c = a.in.Update(msg)
			return c
		}
		return nil
	}
	if act := s.confirm; act != nil {
		s.confirm, s.flash = nil, ""
		if k != "y" {
			return nil
		}
		return s.do(act.run)
	}
	s.flash = ""
	if s.snap == nil {
		return nil
	}
	n := len(s.visible())
	switch k {
	case "left", "[", "h":
		s.view = (s.view + tvCount - 1) % tvCount
		return s.show()
	case "right", "]", "l":
		s.view = (s.view + 1) % tvCount
		return s.show()
	case "up", "k":
		s.cursor[s.view] = max(0, s.cursor[s.view]-1)
		return s.show()
	case "down", "j":
		s.cursor[s.view] = max(0, min(n-1, s.cursor[s.view]+1))
		return s.show()
	case "pgup":
		s.cursor[s.view] = max(0, s.cursor[s.view]-10)
		return s.show()
	case "pgdown":
		s.cursor[s.view] = max(0, min(n-1, s.cursor[s.view]+10))
		return s.show()
	case "home", "g":
		s.cursor[s.view] = 0
		return s.show()
	case "end", "G":
		s.cursor[s.view] = max(0, n-1)
		return s.show()
	case "enter":
		s.detail = !s.detail
		s.detailID = ""
		return s.show()
	case "J":
		s.detailOff++
	case "K":
		s.detailOff = max(0, s.detailOff-1)
	}
	r := s.selected()
	if r == nil {
		return nil
	}
	return s.action(k, *r)
}

var (
	taskIDRe   = regexp.MustCompile(`^[A-Z]-[0-9]+$`)
	statuses   = []string{"inbox", "todo", "doing", "blocked", "done", "dropped"}
	priorities = []string{"P0", "P1", "P2", "P3"}
	assigneeRe = regexp.MustCompile(`^[A-Za-z0-9_.@-]*$`)
)

const tuiWhy = "from agentic tui"

// setAct is `sz set ID key=value -m why`.
func setAct(id, key, value, why string) *taskAct {
	return &taskAct{label: fmt.Sprintf("sz set %s %s=%s", id, key, value), run: func(ctx context.Context, be tasksBackend) (string, error) {
		return fmt.Sprintf("%s: %s=%s", id, key, value), be.Set(ctx, id, []string{key + "=" + value}, why)
	}}
}

// list normalizes "a, b ,c" to "a,b,c" and checks every item.
func list(v string, ok func(string) bool, what string) (string, error) {
	var out []string
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
		if !ok(f) {
			return "", fmt.Errorf("bad %s %q", what, f)
		}
		out = append(out, f)
	}
	return strings.Join(out, ","), nil
}

func (s *tasksScreen) prompt(label, value string, then func(string) (*taskAct, error)) {
	s.ask = &taskAsk{label: label, in: newPrompt(value), then: then}
}

// newPrompt is a focused one-line input for a tab's own prompt.
func newPrompt(value string) textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	in.CharLimit = 2000
	in.SetValue(value)
	in.CursorEnd()
	in.Cursor.SetMode(cursor.CursorStatic) // no blink ticks while the tab waits for text
	in.Focus()
	return in
}

func (s *tasksScreen) action(k string, r taskRow) tea.Cmd {
	t := r.T
	id := t.ID
	isTask := t.Kind == "task"
	switch k {
	case "s":
		if !isTask {
			return nil
		}
		s.prompt("status of "+id+" ("+strings.Join(statuses, " ")+")", t.Status, func(v string) (*taskAct, error) {
			if !slices.Contains(statuses, v) {
				return nil, fmt.Errorf("status %q: want one of %s", v, strings.Join(statuses, " "))
			}
			if v == t.Status {
				return nil, nil
			}
			return setAct(id, "status", v, tuiWhy), nil
		})
	case "p":
		s.prompt("prio of "+id+" (P0 first … P3)", t.Prio, func(v string) (*taskAct, error) {
			v = strings.ToUpper(v)
			if !slices.Contains(priorities, v) {
				return nil, fmt.Errorf("prio %q: want P0..P3", v)
			}
			if v == t.Prio {
				return nil, nil
			}
			return setAct(id, "prio", v, tuiWhy), nil
		})
	case "t":
		s.prompt("tags of "+id+" (comma separated)", strings.Join(t.Tags, ","), func(v string) (*taskAct, error) {
			v, err := list(v, func(f string) bool { return !strings.ContainsAny(f, "=\"'") }, "tag")
			if err != nil || v == strings.Join(t.Tags, ",") {
				return nil, err
			}
			return setAct(id, "tags", v, tuiWhy), nil
		})
	case "d":
		s.prompt("deps of "+id+" (ids like T-0042, Q-0007; empty = none)", strings.Join(t.Deps, ","), func(v string) (*taskAct, error) {
			v, err := list(strings.ToUpper(v), func(f string) bool { return taskIDRe.MatchString(f) && f != id }, "dep")
			if err != nil || v == strings.Join(t.Deps, ",") {
				return nil, err
			}
			return setAct(id, "deps", v, tuiWhy), nil
		})
	case "a":
		s.prompt("assignee of "+id+" (empty = nobody)", t.Assignee, func(v string) (*taskAct, error) {
			if !assigneeRe.MatchString(v) {
				return nil, fmt.Errorf("bad assignee %q", v)
			}
			if v == t.Assignee {
				return nil, nil
			}
			return setAct(id, "assignee", v, tuiWhy), nil
		})
	case "b":
		if !isTask {
			return nil
		}
		if t.Status == "blocked" {
			s.confirm = setAct(id, "status", "todo", "unblocked "+tuiWhy)
			s.confirm.label = "unblock " + id + " (sz set " + id + " status=todo)"
			return nil
		}
		s.prompt("block "+id+": reason", "", func(v string) (*taskAct, error) {
			if v == "" {
				return nil, errors.New("block: a reason is required")
			}
			act := setAct(id, "status", "blocked", "blocked: "+v)
			act.label = "block " + id + ": " + v
			return act, nil
		})
	case "c":
		s.prompt("comment on "+id+" (sz log)", "", func(v string) (*taskAct, error) {
			if v == "" {
				return nil, nil
			}
			return &taskAct{label: "sz log " + id + " " + fmt.Sprintf("%q", v), run: func(ctx context.Context, be tasksBackend) (string, error) {
				return "logged on " + id, be.Log(ctx, id, v)
			}}, nil
		})
	case "A":
		if t.Kind != "q" {
			s.flash = "A answers questions (Q-…): see the Questions view"
			return nil
		}
		s.prompt("answer "+id+" (TAK / NIE / text)", "", func(v string) (*taskAct, error) {
			if v == "" {
				return nil, nil
			}
			return &taskAct{label: "sz answer " + id + " " + fmt.Sprintf("%q", v), run: func(ctx context.Context, be tasksBackend) (string, error) {
				return "answered " + id, be.Answer(ctx, id, v)
			}}, nil
		})
	case "e":
		if !isTask {
			return nil
		}
		next := "high"
		if r.Job != nil && r.Job.Effort != "" {
			if n := slices.Index(autopilot.Efforts, r.Job.Effort); n >= 0 {
				next = autopilot.Efforts[min(len(autopilot.Efforts)-1, n+1)]
			}
		}
		s.prompt("next run of "+id+" at effort ("+strings.Join(autopilot.Efforts, " ")+")", next, func(v string) (*taskAct, error) {
			if !slices.Contains(autopilot.Efforts, v) {
				return nil, fmt.Errorf("effort %q: want one of %s", v, strings.Join(autopilot.Efforts, " "))
			}
			return &taskAct{label: "agentic autopilot escalate " + id + " " + v, run: func(_ context.Context, be tasksBackend) (string, error) {
				return "next run of " + id + " at effort " + v, be.Escalate(id, v, "escalated "+tuiWhy)
			}}, nil
		})
	case "x":
		if r.Job == nil {
			s.flash = id + " has no run to kill"
			return nil
		}
		j := *r.Job
		s.confirm = &taskAct{label: "kill the " + r.Lane + " run of " + id + " (" + j.Run + ")", run: func(ctx context.Context, be tasksBackend) (string, error) {
			return "killed the run of " + id, be.Kill(ctx, j)
		}}
	}
	return nil
}

func (s *tasksScreen) View(_ *state.Report, w, h int) string {
	st := s.env.St
	if s.snap == nil {
		if s.err != nil {
			return st.Danger.Render("tasks: " + s.err.Error())
		}
		return st.Dim.Render("loading…")
	}
	var tabs []string
	for i := range tvCount {
		n := len(s.rows[i])
		label := fmt.Sprintf("%s (%d)", tvNames[i], n)
		if i == s.view {
			tabs = append(tabs, st.Accent.Bold(true).Render("["+label+"]"))
		} else {
			tabs = append(tabs, st.Silver.Render(" "+label+" "))
		}
	}
	head := strings.Join(tabs, " ")
	if s.loading {
		head += st.Dim.Render("  loading…")
	}
	var note string
	switch {
	case s.ask != nil:
		note = st.Accent.Render(s.ask.label+": ") + s.ask.in.View() + st.Dim.Render("  enter = next, esc = cancel")
	case s.confirm != nil:
		note = st.Danger.Render(s.confirm.label + "? y = yes, any other key = no")
	case s.flash != "":
		note = s.flash
		if strings.HasPrefix(s.flash, "failed") {
			note = st.Danger.Render(s.flash)
		}
	case s.err != nil:
		note = st.Danger.Render("reload failed: " + s.err.Error())
	case !s.snap.Auto && s.snap.Note != "":
		note = st.Dim.Render(s.snap.Note)
	}
	b := head + "\n" + note + "\n"
	rows := s.visible()
	listH := h - 2
	if s.detail {
		listH = max(3, (h-2)/2)
	}
	if len(rows) == 0 {
		b += st.Dim.Render("  nothing here") + "\n"
	}
	cur := s.cursor[s.view]
	start := max(0, min(cur-listH/2, len(rows)-listH))
	for i := start; i < min(len(rows), start+listH); i++ {
		b += s.row(rows[i], i == cur, w) + "\n"
	}
	if s.detail {
		b += strings.Repeat("\n", max(0, listH-(min(len(rows), start+listH)-start)))
		b += st.Line.Render(strings.Repeat("─", w)) + "\n"
		lines := strings.Split(strings.TrimRight(s.detailText, "\n"), "\n")
		off := min(s.detailOff, max(0, len(lines)-1))
		b += strings.Join(lines[off:], "\n")
	}
	return clip(b, w, h)
}

func (s *tasksScreen) row(r taskRow, sel bool, w int) string {
	st := s.env.St
	t := r.T
	mark := "  "
	if sel {
		mark = st.Accent.Bold(true).Render("▸ ")
	}
	prio := st.Silver.Render(cmp.Or(t.Prio, "--"))
	if t.Prio == "P0" {
		prio = st.Danger.Render(t.Prio)
	} else if t.Prio == "P1" {
		prio = st.Accent.Render(t.Prio)
	}
	lock := "  "
	if secretish(t) {
		lock = "🔒"
	}
	lane := ""
	if s.view == tvQueue {
		lane = st.Bold.Render(fmt.Sprintf("%-8.8s", r.Lane)) + " "
	}
	who := ""
	if t.Assignee != "" {
		who = st.Dim.Render(" @" + t.Assignee)
	}
	noteW := 20
	if s.view == tvWaiting {
		noteW = 28 // the reason is what this view is for
	}
	note := ansi.Truncate(r.Note, noteW, "…")
	note += strings.Repeat(" ", max(0, noteW-ansi.StringWidth(note)))
	line := fmt.Sprintf("%s%s %s %-7s %s%s %s %s%s", mark, st.Bold.Render(t.ID), prio, t.Status, lane, st.Dim.Render(note), lock, t.Title, who)
	if len(t.Tags) > 0 && w > 120 {
		line += st.Dim.Render(" [" + strings.Join(t.Tags, ",") + "]")
	}
	return line
}
