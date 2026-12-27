package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/army/config"
	"github.com/Szmelc-INC/Agentic/internal/army/plan"
	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
	"github.com/Szmelc-INC/Agentic/internal/army/ui"
)

func model(t *testing.T) *Model {
	t.Helper()
	cfg := config.Default()
	cfg.Ledger = filepath.Join(t.TempDir(), "ledger.json")
	r, err := roster.Load("")
	if err != nil {
		t.Fatal(err)
	}
	s := ui.New(cfg.Colors)
	return New(Deps{
		Cfg: cfg, Styles: s, Roster: r, Loc: time.UTC, Now: func() time.Time { return time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC) },
		View:   func() (*quota.State, error) { return quota.Read(cfg.Ledger) },
		Status: func(ui.Styles, []quota.Row, time.Time, bool) string { return "STATUS-TABLE" },
		PlanText: func(_ ui.Styles, p plan.Plan, _ bool) string {
			return "PLAN items=" + strings.Repeat("x", 0) + itoa(p.Input.Items)
		},
	})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func lines(frame string) []string { return strings.Split(strings.TrimRight(frame, "\n"), "\n") }

func TestFramesFitAndSwitch(t *testing.T) {
	for _, c := range []struct {
		keys []string
		want string
	}{
		{nil, "gemma-4-12b"}, // roster: first card
		{[]string{"down", "down", "down"}, "Flash buckets"}, // gemini card
		{[]string{"2"}, "STATUS-TABLE"},
		{[]string{"tab", "tab"}, "no plan yet"},
		{[]string{"4"}, "no ledger events yet"},
		{[]string{"f1"}, "Palette"},
		{[]string{":", "show mercury", "enter"}, "mercury (WRAPI guest)"},
		{[]string{":", "bogus", "enter"}, "unknown command: bogus"},
	} {
		f := Render(model(t), 100, 30, c.keys)
		if !strings.Contains(f, c.want) {
			t.Errorf("keys %v: frame lacks %q:\n%s", c.keys, c.want, f)
		}
		ls := lines(f)
		if len(ls) != 30 {
			t.Errorf("keys %v: %d lines, want 30", c.keys, len(ls))
		}
		for i, l := range ls {
			if w := len([]rune(l)); w > 100 {
				t.Errorf("keys %v: line %d is %d wide", c.keys, i, w)
				break
			}
		}
	}
}

func TestPlanFromPalette(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("hello world"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := Render(model(t), 100, 30, []string{"p", dir + " --lang pl", "enter"})
	if !strings.Contains(f, "PLAN items=3") {
		t.Fatalf("plan not shown:\n%s", f)
	}
}
