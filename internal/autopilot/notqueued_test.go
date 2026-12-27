package autopilot

import (
	"testing"
)

// Every task is either in exactly one lane's queue or has a reason, never both.
func TestNotQueuedMirrorsRank(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Wrapi.Enabled, cfg.Local.Enabled = true, true
	tag := cfg.Tag
	tasks := []Task{
		{ID: "T-0001", Kind: "task", Status: "todo", Tags: []string{tag}},
		{ID: "T-0002", Kind: "task", Status: "blocked", Tags: []string{tag}, Deps: []string{"Q-0001"}},
		{ID: "T-0003", Kind: "task", Status: "doing", Assignee: "sernik", Tags: []string{tag}},
		{ID: "T-0004", Kind: "task", Status: "doing", Assignee: cfg.Assignee, Tags: []string{tag}},
		{ID: "T-0005", Kind: "task", Status: "inbox"},
		{ID: "T-0006", Kind: "task", Status: "todo", Tags: []string{tag}, Deps: []string{"T-0001", "T-0007"}},
		{ID: "T-0007", Kind: "task", Status: "done", Tags: []string{tag}},
		{ID: "T-0008", Kind: "task", Status: "dropped", Tags: []string{tag}},
		{ID: "T-0009", Kind: "task", Status: "todo", Tags: append([]string{tag}, cfg.Wrapi.Tags...)},
		{ID: "T-0010", Kind: "task", Status: "todo", Tags: append([]string{tag}, cfg.Local.Tags...), Vis: "private"},
		{ID: "T-0011", Kind: "task", Status: "todo", Tags: []string{tag}, Deps: []string{"Q-0002"}},
		{ID: "Q-0001", Kind: "q", Status: "open"},
		{ID: "Q-0002", Kind: "q", Status: "answered"},
	}
	queued := map[string]int{}
	for _, q := range [][]Item{cfg.Rank(tasks, nil, false), cfg.LaneQueue(tasks, nil), cfg.LocalQueue(tasks, nil), cfg.RouterQueue(tasks, nil)} {
		for _, it := range q {
			queued[it.ID]++
		}
	}
	why := cfg.NotQueued(tasks)
	for _, tk := range tasks {
		if tk.Kind != "task" {
			continue
		}
		if n, w := queued[tk.ID], why[tk.ID]; (n == 1) == (w != "") || n > 1 {
			t.Errorf("%s: in %d queues, reason %q", tk.ID, n, w)
		}
	}
	want := map[string]string{"T-0002": "blocked, waits for Q-0001", "T-0003": "doing by sernik", "T-0005": "no " + tag + " tag",
		"T-0006": "waits for T-0001", "T-0007": "done", "T-0008": "dropped"}
	for id, w := range want {
		if why[id] != w {
			t.Errorf("%s: reason %q, want %q", id, why[id], w)
		}
	}
}
