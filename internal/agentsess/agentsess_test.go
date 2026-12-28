package agentsess

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/centrala"
)

var t0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

type fake struct {
	t    *testing.T
	home string
}

func (f fake) write(rel, body string, mt time.Time) string {
	f.t.Helper()
	p := filepath.Join(f.home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if !mt.IsZero() {
		_ = os.Chtimes(p, mt, mt)
	}
	return p
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

func lines(vs ...any) string {
	var b strings.Builder
	for _, v := range vs {
		b.WriteString(js(v) + "\n")
	}
	return b.String()
}

// fakeHome builds one session of every harness under a temp home.
func fakeHome(t *testing.T) fake {
	f := fake{t, t.TempDir()}
	proj := filepath.Join(f.home, "proj")
	_ = os.MkdirAll(proj, 0o755)

	// Claude: a plain session (command echo skipped), a renamed one, a centrala worker's.
	f.write(".claude/projects/-proj/11111111-aaaa.jsonl", lines(
		map[string]any{"type": "queue-operation", "sessionId": "11111111-aaaa"},
		map[string]any{"type": "user", "sessionId": "11111111-aaaa", "cwd": proj, "message": map[string]any{"role": "user", "content": "<command-name>/clear</command-name>"}},
		map[string]any{"type": "user", "sessionId": "11111111-aaaa", "cwd": proj, "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "fix the   parser\nplease"}}}},
	), t0.Add(-1*time.Hour))
	f.write(".claude/projects/-proj/22222222-bbbb.jsonl", lines(
		map[string]any{"type": "custom-title", "customTitle": "renamed one", "sessionId": "22222222-bbbb"},
		map[string]any{"type": "user", "sessionId": "22222222-bbbb", "cwd": proj, "message": map[string]any{"role": "user", "content": "hello"}},
	), t0.Add(-2*time.Hour))
	f.write(".claude/projects/-empty/33333333-cccc.jsonl", lines(map[string]any{"type": "queue-operation"}), t0)

	// Centrala: a worker workspace with a Claude session, a chat-given one never started.
	root := centrala.Abs(filepath.Join(f.home, ".centrala"))
	w1, err := root.Create("ap-t-0007", "AUTOPILOT WORKER — unattended. Your task: SZTAB T-0007.\nmore", "/x", t0.Add(-5*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.Create("notes", "", "/x", t0.Add(-6*time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.write(".claude/projects/-ws/44444444-dddd.jsonl", lines(
		map[string]any{"type": "user", "sessionId": "44444444-dddd", "cwd": w1.Path, "message": map[string]any{"role": "user", "content": "AUTOPILOT WORKER"}},
	), t0.Add(-3*time.Hour))
	f.write(".claude/projects/-ws/44444444-older.jsonl", lines(
		map[string]any{"type": "user", "sessionId": "44444444-older", "cwd": w1.Path, "message": map[string]any{"role": "user", "content": "older"}},
	), t0.Add(-4*time.Hour))

	// Codex: a huge session_meta line (past a Scanner's 64 KB), names in the index (last wins).
	f.write(".codex/sessions/2026/12/19/rollout-2026-12-19T10-00-00-c0de.jsonl", lines(
		map[string]any{"type": "session_meta", "payload": map[string]any{"id": "c0de-0001", "cwd": proj, "base_instructions": map[string]any{"text": strings.Repeat("x", 100<<10)}}},
		map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"text": "# AGENTS.md instructions"}}}},
		map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "write the codex test"}},
	), t0.Add(-7*time.Hour))
	f.write(".codex/sessions/2026/12/19/rollout-2026-12-19T11-00-00-c0df.jsonl", lines(
		map[string]any{"type": "session_meta", "payload": map[string]any{"id": "c0de-0002", "cwd": proj}},
	), t0.Add(-8*time.Hour))
	f.write(".codex/session_index.jsonl", lines(
		map[string]any{"id": "c0de-0002", "thread_name": "first name"},
		map[string]any{"id": "c0de-0002", "thread_name": "final name"},
	), time.Time{})

	// Gemini: a named project (.json chat) and a hashed one (.jsonl chat).
	two := filepath.Join(f.home, "two")
	_ = os.MkdirAll(two, 0o755)
	f.write(".gemini/projects.json", js(map[string]any{"projects": map[string]string{proj: "proj", two: "two"}}), time.Time{})
	f.write(".gemini/tmp/proj/chats/session-2026-12-19T09-00-aaaa.json", js(map[string]any{
		"sessionId": "9e000001", "messages": []any{map[string]any{"type": "info", "content": "ext update"},
			map[string]any{"type": "user", "content": []any{map[string]any{"text": "gemini json question"}}}}}), t0.Add(-9*time.Hour))
	h := sha256.Sum256([]byte(two))
	f.write(".gemini/tmp/"+hex.EncodeToString(h[:])+"/chats/session-2026-12-19T08-00-bbbb.jsonl", lines(
		map[string]any{"sessionId": "9e000002", "kind": "main"},
		map[string]any{"$set": map[string]any{"messages": []any{map[string]any{"type": "user", "content": []any{map[string]any{"text": "<session_context>…"}}}}}},
		map[string]any{"type": "user", "content": []any{map[string]any{"text": "gemini jsonl question"}}},
	), t0.Add(-10*time.Hour))

	// zcode: meta first, messages after.
	f.write(".zcode/v2/sessions/ab12/sess_z0001.json", `{"meta":`+js(map[string]any{"taskId": "sess_z0001", "title": "zcode task", "workspacePath": proj,
		"updatedAt": t0.Add(-11 * time.Hour).UnixMilli(), "status": "completed"})+`,"messages":[{"role":"user","content":"hi"}]}`, time.Time{})

	// WrAPI: a finished run in the local lane, a running one elsewhere.
	lane := filepath.Join(f.home, ".local/share/agentic/local-lane/out/T-0001/1-1")
	f.write(".local/state/wrapi/agents/agent-l1/run.json", js(map[string]any{"id": "agent-l1", "dir": lane, "driver": "ollama-x",
		"task": "First read ONBOARD.md\n\nTask T-0001: lane job\nmore", "created": t0.Add(-13 * time.Hour)}), time.Time{})
	f.write(".local/state/wrapi/agents/agent-l1/status.json", js(map[string]any{"status": "done", "updated": t0.Add(-12 * time.Hour)}), time.Time{})
	f.write(".local/state/wrapi/agents/agent-w1/run.json", js(map[string]any{"id": "agent-w1", "dir": proj, "driver": "google-ai",
		"task": "research thing", "created": t0.Add(-15 * time.Hour)}), time.Time{})
	f.write(".local/state/wrapi/agents/agent-w1/status.json", js(map[string]any{"status": "running", "updated": t0.Add(-14 * time.Hour)}), time.Time{})
	return f
}

func byKey(t *testing.T, ss []Session) map[string]Session {
	t.Helper()
	m := map[string]Session{}
	for _, s := range ss {
		if _, dup := m[s.Key()]; dup {
			t.Errorf("duplicate %s", s.Key())
		}
		m[s.Key()] = s
	}
	return m
}

func TestDiscoverEveryHarness(t *testing.T) {
	f := fakeHome(t)
	ss, err := Discover(Options{Home: f.home})
	if err != nil {
		t.Fatal(err)
	}
	m := byKey(t, ss)
	proj := filepath.Join(f.home, "proj")
	check := func(key, title, cwd string, argv ...string) Session {
		t.Helper()
		s, ok := m[key]
		if !ok {
			t.Fatalf("missing %s in %v", key, keys(ss))
		}
		if s.Title != title {
			t.Errorf("%s title %q, want %q", key, s.Title, title)
		}
		if cwd != "" && s.Cwd != cwd {
			t.Errorf("%s cwd %q, want %q", key, s.Cwd, cwd)
		}
		if len(argv) > 0 && !slices.Equal(s.Argv, argv) {
			t.Errorf("%s argv %q, want %q", key, s.Argv, argv)
		}
		return s
	}
	check("claude:11111111-aaaa", "fix the parser please", proj, "claude", "--resume", "11111111-aaaa")
	check("claude:22222222-bbbb", "renamed one", proj)
	check("codex:c0de-0001", "write the codex test", proj, "codex", "resume", "c0de-0001")
	check("codex:c0de-0002", "final name", proj)
	check("gemini:9e000001", "gemini json question", proj, "gemini", "--resume", "9e000001")
	check("gemini:9e000002", "gemini jsonl question", filepath.Join(f.home, "two"))
	z := check("zcode:sess_z0001", "zcode task", proj, "zcode", "--resume", "sess_z0001")
	if !z.Updated.Equal(t0.Add(-11 * time.Hour)) {
		t.Errorf("zcode updated %v", z.Updated)
	}
	l := check("local:agent-l1", "[ollama-x] T-0001: lane job", "", "wrapi", "agent", "resume", "agent-l1")
	if l.Kind != KindLane || !l.Updated.Equal(t0.Add(-12*time.Hour)) {
		t.Errorf("lane run: %+v", l)
	}
	w := check("wrapi:agent-w1", "[google-ai] research thing", proj, "wrapi", "agent", "log", "agent-w1", "-f")
	if !w.Running(t0) {
		t.Error("a running WrAPI run must be live")
	}

	// centrala: one row per workspace, none of its Claude sessions on their own
	if _, ok := m["claude:44444444-dddd"]; ok {
		t.Error("a workspace's Claude session must fold into the workspace row")
	}
	if _, ok := m["claude:33333333-cccc"]; ok {
		t.Error("a transcript without cwd or text is not a session")
	}
	var worker, notes Session
	for _, s := range ss {
		switch {
		case strings.HasSuffix(s.ID, "-ap-t-0007"):
			worker = s
		case strings.HasSuffix(s.ID, "-notes"):
			notes = s
		}
	}
	if worker.Kind != KindAutopilot || worker.Title != "worker T-0007" || !worker.Updated.Equal(t0.Add(-3*time.Hour)) {
		t.Errorf("worker row: %+v", worker)
	}
	if !slices.Contains(worker.Env, "CENTRALA_WS="+worker.Cwd) || !slices.Contains(worker.Env, "CENTRALA_ROOT="+filepath.Join(f.home, ".centrala")) {
		t.Errorf("worker env %q", worker.Env)
	}
	if a := strings.Join(worker.Argv, " "); !strings.Contains(a, "--resume 44444444-dddd") && a != "centrala resume "+worker.ID {
		t.Errorf("worker argv %q", a)
	}
	if notes.Kind != KindCentrala || notes.Title != "(given in chat)" {
		t.Errorf("notes row: %+v", notes)
	}

	// newest first
	for i := 1; i < len(ss); i++ {
		if ss[i].Updated.After(ss[i-1].Updated) {
			t.Fatalf("not sorted at %d: %v", i, keys(ss))
		}
	}
}

func keys(ss []Session) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Key())
	}
	return out
}

func TestDiscoverHarnessFilterAndMissing(t *testing.T) {
	f := fakeHome(t)
	ss, _ := Discover(Options{Home: f.home, Harnesses: []string{"local", "gemini"}})
	for _, s := range ss {
		if s.Harness != Local && s.Harness != Gemini {
			t.Errorf("filter leaked %s", s.Key())
		}
	}
	if len(ss) != 3 {
		t.Errorf("want 3 (1 lane run, 2 gemini), got %v", keys(ss))
	}
	ss, _ = Discover(Options{Home: f.home, Harnesses: []string{"autopilot"}})
	if len(ss) != 1 || ss[0].Kind != KindAutopilot || !ss[0].Updated.Equal(t0.Add(-3*time.Hour)) || !slices.Contains(ss[0].Argv, "44444444-dddd") && ss[0].Argv[0] != "centrala" {
		t.Errorf("kind filter must still fold the workspace's Claude sessions: %+v", ss)
	}
	empty, err := Discover(Options{Home: t.TempDir()})
	if err != nil || len(empty) != 0 {
		t.Errorf("an empty home: %v %v", keys(empty), err)
	}
}

func TestMatchFindRunning(t *testing.T) {
	ss := []Session{
		{Harness: Claude, ID: "abc-1", Title: "Fix Parser", Cwd: "/p", Updated: t0},
		{Harness: Codex, ID: "abd-2", Title: "other", Updated: t0.Add(-time.Hour), Status: "done"},
	}
	if !ss[0].Match("claude parser") || ss[0].Match("claude other") || !ss[0].Match("") {
		t.Error("match")
	}
	if s, err := Find(ss, "codex:abd-2"); err != nil || s.ID != "abd-2" {
		t.Error("find by key", err)
	}
	if s, err := Find(ss, "abc"); err != nil || s.ID != "abc-1" {
		t.Error("find by prefix", err)
	}
	if _, err := Find(ss, "ab"); err == nil {
		t.Error("ambiguous prefix must fail")
	}
	if !ss[0].Running(t0.Add(time.Minute)) || ss[0].Running(t0.Add(time.Hour)) || ss[1].Running(t0.Add(3*time.Hour)) {
		t.Error("running")
	}
}

func TestOpener(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{"HOME": dir}
	installed := map[string]bool{"claude": true, "wrapi": true, "tmux": true, "foot": true}
	op := func(mode, term string) Opener {
		return Opener{Mode: mode, Terminal: term, Getenv: func(k string) string { return env[k] },
			LookPath: func(b string) (string, error) {
				if installed[b] {
					return "/bin/" + b, nil
				}
				return "", errors.New("nope")
			}}
	}
	s := Session{Harness: Claude, ID: "abcdef-123456789", Cwd: dir, Argv: []string{"claude", "--resume", "abcdef-123456789"}, Env: []string{"K=V"}}

	c, mode, err := op("tmux", "").Command(s)
	if err != nil || mode != ModeTmux {
		t.Fatal(mode, err)
	}
	want := []string{"tmux", "new-window", "-c", dir, "-n", "claude:abcdef-12345", "-e", "K=V", "--", "claude", "--resume", "abcdef-123456789"}
	if !slices.Equal(c.Args, want) || c.Dir != dir {
		t.Errorf("tmux argv %q", c.Args)
	}

	env["TMUX"] = "/tmp/tmux-1/default,1,0"
	if op("", "").Resolve() != ModeTmux {
		t.Error("auto inside tmux = tmux")
	}
	delete(env, "TMUX")
	c, mode, _ = op("", "").Command(s)
	if mode != ModeTerminal || c.Args[0] != "foot" || !slices.Contains(c.Args, dir) || c.Args[len(c.Args)-1] != "abcdef-123456789" {
		t.Errorf("detected terminal %s %q", mode, c.Args)
	}
	c, _, _ = op("terminal", "myterm --cd {cwd}").Command(s)
	if !slices.Equal(c.Args, []string{"myterm", "--cd", dir, "claude", "--resume", "abcdef-123456789"}) {
		t.Errorf("template without {argv} %q", c.Args)
	}
	if !slices.Contains(c.Env, "K=V") {
		t.Error("extra env must reach the command")
	}
	env["TERMINAL"] = "/usr/bin/alacritty"
	c, _, _ = op("terminal", "").Command(s)
	if c.Args[0] != "alacritty" || !slices.Contains(c.Args, "--working-directory") {
		t.Errorf("$TERMINAL %q", c.Args)
	}
	c, _, _ = op("here", "").Command(s)
	if !slices.Equal(c.Args, s.Argv) {
		t.Errorf("here %q", c.Args)
	}

	gone := s
	gone.Cwd = filepath.Join(dir, "gone")
	if _, _, err := op("tmux", "").Command(gone); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("missing cwd: %v", err)
	}
	run := Session{Harness: Wrapi, ID: "agent-1", Cwd: filepath.Join(dir, "gone"), Argv: []string{"wrapi", "agent", "resume", "agent-1"}}
	if c, _, err := op("tmux", "").Command(run); err != nil || c.Dir != dir {
		t.Errorf("a WrAPI run with a gone dir starts in HOME: %v", err)
	}
	cx := Session{Harness: Codex, ID: "x", Cwd: dir, Argv: []string{"codex", "resume", "x"}}
	if _, _, err := op("tmux", "").Command(cx); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("missing binary: %v", err)
	}
	if _, _, err := op("bogus", "").Command(s); err == nil {
		t.Error("bad mode must fail")
	}
}
