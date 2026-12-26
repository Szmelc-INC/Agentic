package autopilot

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic-101/internal/budget/ui"
)

func TestSummarize(t *testing.T) {
	lines := []string{
		"2026-12-25 20:53:08 ended curator after 43s (fast failure 1)",
		"2026-12-25 20:56:25 ended T-0084 after 240s (fast failure 2)",
		"2026-12-25 20:56:25 2 fast failures → stopped",
		"2026-12-25 20:59:30 ended T-0089 after 6 min",
		"2026-12-25 21:10:00 ended T-0089 after 3 min",
		"2026-12-25 21:20:00 ended T-0090 after 9 min",
		"2026-12-25 22:09:04 HOLD u5=0.93 u7=0.41: workers checkpoint and exit",
		"2026-12-25 22:10:00 KILL u5=0.99 u7=0.41: stopping 2 workers",
		"2026-12-25 22:11:00 spawn FAILED T-0091: boom",
		"2026-12-25 22:12:00 hook stop T-0089",
	}
	got := summarize(lines, map[string]string{"T-0084": "done", "T-0089": "done", "T-0090": "blocked"})
	want := Summary{Ended: 5, Done: 2, Blocked: 1, FastFail: 2, FastIDs: []string{"curator", "T-0084"}, Stops: 1, Holds: 1, Kills: 1, Failed: 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	out := RenderDay(ui.Styles{}, got)
	for _, w := range []string{"24h: 5 ended · 2 done · 1 blocked", "2 fast failures (curator T-0084)", "1 HOLD · 1 KILL · 1 FAILED", "1 stops"} {
		if !strings.Contains(out, w) {
			t.Errorf("RenderDay = %q, missing %q", out, w)
		}
	}
}

func TestSinceKeepsWindow(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.Local)
	log := "2026-12-25 11:59:59 ended T-0001 after 3 min\n2026-12-25 12:00:00 ended T-0002 after 3 min\ngarbage\n2026-12-26 11:00:00 HOLD u5=1\n"
	if err := os.WriteFile(filepath.Join(dir, "autopilot.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got := State{Dir: dir}.Since(now.Add(-24 * time.Hour))
	if len(got) != 2 || !strings.Contains(got[0], "T-0002") {
		t.Fatalf("Since = %q", got)
	}
}
