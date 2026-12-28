package agentsess

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func codexRollout(id, cwd, prompt string) string {
	return lines(
		map[string]any{"type": "session_meta", "payload": map[string]any{"id": id, "cwd": cwd}},
		map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": prompt}},
	)
}

func TestCodexForkKeepsItsOwnID(t *testing.T) {
	f := fake{t, t.TempDir()}
	f.write(".codex/sessions/2026/12/20/rollout-fork.jsonl", lines(
		map[string]any{"type": "session_meta", "payload": map[string]any{"id": "child", "cwd": "/c", "source": map[string]any{"subagent": "x"}}},
		map[string]any{"type": "session_meta", "payload": map[string]any{"id": "parent", "cwd": "/p", "source": "vscode"}},
		map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "go"}},
	), t0)
	ss, err := Discover(Options{Home: f.home, Harnesses: []string{Codex}})
	if err != nil || len(ss) != 1 || ss[0].ID != "child" || ss[0].Cwd != "/c" || ss[0].Title != "go" {
		t.Errorf("fork: %+v %v", ss, err)
	}
}

func TestCodexArchived(t *testing.T) {
	f := fake{t, t.TempDir()}
	// archived_sessions alone, without a sessions dir
	f.write(".codex/archived_sessions/rollout-a.jsonl", codexRollout("a", f.home, "old work"), t0)
	ss, err := Discover(Options{Home: f.home})
	if err != nil || len(ss) != 1 || ss[0].Status != "archived" || ss[0].Title != "old work" {
		t.Fatalf("archived: %+v %v", ss, err)
	}
	argv := ss[0].Argv
	if argv[0] != "sh" || !strings.Contains(argv[2], "codex unarchive") || !slices.Equal(argv[3:], []string{"codex", "a"}) {
		t.Errorf("argv %q", argv)
	}
	_, _, err = Opener{Mode: ModeHere, LookPath: func(b string) (string, error) {
		if b == "codex" {
			return "", exec.ErrNotFound
		}
		return "/bin/" + b, nil
	}}.Command(ss[0])
	if err == nil || !strings.Contains(err.Error(), "codex is not installed") {
		t.Errorf("a missing codex must be named: %v", err)
	}
	// the active copy wins
	f.write(".codex/sessions/2026/12/20/rollout-a.jsonl", codexRollout("a", f.home, "old work"), t0)
	ss, _ = Discover(Options{Home: f.home})
	if len(ss) != 1 || ss[0].Status != "" || ss[0].Argv[0] != "codex" {
		t.Errorf("active over archived: %+v", ss)
	}
}

func TestZcodeCLISessions(t *testing.T) {
	f := fake{t, t.TempDir()}
	f.write(".zcode/v2/sessions/ab/sess_both.json", `{"meta":`+js(map[string]any{"taskId": "sess_both", "title": "from v2", "updatedAt": t0.UnixMilli()})+`}`, time.Time{})
	db := f.write(".zcode/cli/db/db.sqlite", "", time.Time{})
	list := func() (map[string]Session, error) {
		ss, err := Discover(Options{Home: f.home, Harnesses: []string{Zcode}})
		return byKey(t, ss), err
	}
	sqlite, lookErr := exec.LookPath("sqlite3")

	t.Run("no sqlite3", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if m, err := list(); err != nil || len(m) != 1 {
			t.Errorf("want the v2 row and no error: %v %v", m, err)
		}
	})
	if lookErr != nil {
		t.Skip("sqlite3 not installed")
	}
	if m, err := list(); err == nil || len(m) != 1 {
		t.Errorf("a database without the table: want the v2 row and an error, got %v %v", m, err)
	}
	out, err := exec.Command(sqlite, db, `create table session(id text, title text, directory text, time_updated integer, last_outcome text, task_type text, time_deleted integer);
insert into session values
 ('sess_both','from db','/d',1,null,'interactive',null),
 ('sess_cli','cli   only','/d',1798000000000,'completed','interactive',null),
 ('sess_null','no outcome','/d',1,null,'interactive',null),
 ('sess_child','c','/d',1,null,'subagent_child',null),
 ('sess_side','s','/d',1,null,'selection_side_chat',null),
 ('sess_gone','g','/d',1,null,'interactive',5);`).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	m, err := list()
	if err != nil || len(m) != 3 || m["zcode:sess_both"].Title != "from v2" {
		t.Fatalf("%v %v", m, err)
	}
	s := m["zcode:sess_cli"]
	if s.Title != "cli only" || s.Cwd != "/d" || s.Status != "completed" || s.Updated.UnixMilli() != 1798000000000 ||
		!slices.Equal(s.Argv, []string{"zcode", "--resume", "sess_cli"}) {
		t.Errorf("cli row %+v", s)
	}
}

func TestClaudeRenames(t *testing.T) {
	f := fake{t, t.TempDir()}
	user := func(id, text string) any {
		return map[string]any{"type": "user", "sessionId": id, "cwd": "/p", "message": map[string]any{"role": "user", "content": text}}
	}
	title := func(id, s string) any {
		return map[string]any{"type": "custom-title", "customTitle": s, "sessionId": id}
	}
	pad := user("tail", strings.Repeat("x", 300<<10))
	for id, body := range map[string]string{
		"late":  lines(user("late", "prompt"), title("late", "one"), title("late", "two")),
		"tail":  lines(user("tail", "prompt"), pad, pad, title("tail", "two")),
		"quote": lines(user("quote", "prompt"), user("quote", `{"type":"custom-title","customTitle":"no"}`)),
	} {
		f.write(filepath.Join(".claude/projects/-p", id+".jsonl"), body, t0)
	}
	ss, err := Discover(Options{Home: f.home, Harnesses: []string{Claude}})
	m := byKey(t, ss)
	if err != nil || m["claude:late"].Title != "two" || m["claude:tail"].Title != "two" || m["claude:quote"].Title != "prompt" {
		t.Errorf("titles %q %q %q, %v", m["claude:late"].Title, m["claude:tail"].Title, m["claude:quote"].Title, err)
	}
}
