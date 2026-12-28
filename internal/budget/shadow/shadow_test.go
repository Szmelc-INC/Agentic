package shadow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/calc"
	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
)

var t0 = time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func reading(min int, u5 float64, reset int) calc.Reading {
	return calc.Reading{Src: "live-oauth", At: at(min), U5: u5, R5: at(reset), U7: 0.3, R7: at(6000)}
}

func TestStep(t *testing.T) {
	c := plan.Defaults()
	start, row, _ := Step(State{}, reading(0, 0.10, 300), at(0), c, nil)
	if row != nil || start.Learned != plan.NewLearned(c.B5) {
		t.Fatalf("first reading: %+v %+v", start, row)
	}
	two := func(from, to time.Time) (float64, float64, error) {
		m := to.Sub(from).Minutes()
		return 2 * m, m, nil
	}
	for _, k := range []struct {
		name   string
		r      calc.Reading
		row    bool
		skip   string
		learns bool
	}{
		{"same reading", reading(0, 0.10, 300), false, "", false},
		{"too early", reading(14, 0.12, 300), false, "", false},
		{"a check", reading(16, 0.20, 300), true, "", true},
		{"rounding is no reset", reading(16, 0.098, 300), true, "", true},
		{"new window", reading(5, 0.01, 600), true, SkipReset, false},
		{"free reset", reading(16, 0.02, 300), true, SkipReset, false},
		{"long silence", reading(90, 0.40, 300), true, SkipGap, false},
		{"window ran out", reading(16, 0.995, 300), true, SkipFull, false},
	} {
		next, row, err := Step(start, k.r, k.r.At, c, two)
		if err != nil || (row != nil) != k.row {
			t.Errorf("%s: row %+v err %v", k.name, row, err)
			continue
		}
		if (next.Learned != start.Learned) != k.learns {
			t.Errorf("%s: learned %+v", k.name, next.Learned)
		}
		if row == nil && next != start {
			t.Errorf("%s: state moved without a row", k.name)
		}
		if row != nil && (row.Skip != k.skip || !next.At.Equal(k.r.At)) {
			t.Errorf("%s: skip %q anchor %v", k.name, row.Skip, next.At)
		}
	}
	// An unstarted window has a reset that moves with every reading.
	idle := State{Learned: start.Learned, At: at(0), R5: at(300)}
	if next, row, _ := Step(idle, reading(3, 0, 303), at(3), c, two); row != nil || !next.At.Equal(at(3)) {
		t.Errorf("unstarted window: %+v %+v", next, row)
	}
	if next, _, err := Step(start, reading(16, 0.2, 300), at(16), c, func(_, _ time.Time) (float64, float64, error) {
		return 0, 0, errors.New("x")
	}); err == nil || next != start {
		t.Error("a failed count must keep the state")
	}
}

func line(id, model string, ts time.Time) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"model":%q,"usage":{"output_tokens":1}}}`+"\n",
		ts.Format(time.RFC3339Nano), id, model)
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgentMinutes(t *testing.T) {
	root := t.TempDir()
	const m = "claude-opus-5-6"
	write(t, filepath.Join(root, "p", "a.jsonl"),
		line("old", m, at(-1))+line("a1", m, at(1))+line("a1", m, at(6))+ // one answer, two lines
			`{"type":"user","timestamp":"2026-12-28T06:12:00Z","message":{"content":"\"assistant\" \"usage\""}}`+"\n"+
			line("a2", m, at(17))+line("late", m, at(19)))
	write(t, filepath.Join(root, "p", "a", "subagents", "agent-1.jsonl"), line("b1", m, at(2)))
	write(t, filepath.Join(root, "p", "a", "subagents", "fork.jsonl"), line("b1", m, at(2)))
	write(t, filepath.Join(root, "p", "routed.jsonl"), line("r1", "other-model", at(3)))
	tr, err := ReadTracks(root, at(0))
	if err != nil {
		t.Fatal(err)
	}
	// a: bins 0-5, 5-10, 15-18; the subagent or its copy: 0-5.
	if all, main := tr.AgentMinutes(at(0), at(18)); all != 18 || main != 13 {
		t.Errorf("agent-minutes = %v, main %v, want 18 and 13 (%v)", all, main, tr)
	}
}

func TestRunLogs(t *testing.T) {
	d := t.TempDir()
	f := Files{State: filepath.Join(d, "s", "shadow.json"), Log: filepath.Join(d, "s", "shadow.jsonl"), Projects: filepath.Join(d, "projects")}
	write(t, filepath.Join(f.Projects, "p", "a.jsonl"), line("a", "claude-x", at(2))+line("b", "claude-x", at(8))+line("c", "claude-x", at(12)))
	c := plan.Defaults()
	for _, r := range []calc.Reading{reading(0, 0.1, 300), reading(3, 0.1, 300), reading(15, 0.4, 300), reading(15, 0.4, 300)} {
		if _, err := f.Run(r, r.At, c); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := LoadRows(f.Log)
	if err != nil || len(rows) != 1 || rows[0].AgentMin != 15 || rows[0].Spent < 0.299 {
		t.Fatalf("rows %+v err %v", rows, err)
	}
	s := Summarize(rows)
	if s.Active != 1 || s.MissConst != 1 || s.MissUpper != 1 || s.Fewer != 1 {
		t.Errorf("summary %+v", s)
	}
	b, _ := os.ReadFile(f.State)
	if !strings.Contains(string(b), `"margin":0.475`) {
		t.Errorf("state %s", b)
	}
}
