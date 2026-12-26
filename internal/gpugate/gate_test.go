package gpugate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// proc writes a fixture /proc: pid → comm, cmdline argv, environ.
func proc(t *testing.T, procs map[int][3][]string) string {
	t.Helper()
	root := t.TempDir()
	for pid, p := range procs {
		d := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		write := func(name string, parts []string) {
			if parts == nil {
				return
			}
			if err := os.WriteFile(filepath.Join(d, name), []byte(strings.Join(parts, "\x00")+"\x00"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if len(p[0]) > 0 {
			if err := os.WriteFile(filepath.Join(d, "comm"), []byte(p[0][0]+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write("cmdline", p[1])
		write("environ", p[2])
	}
	_ = os.MkdirAll(filepath.Join(root, "self"), 0o755) // not a pid
	return root
}

func TestGameDetection(t *testing.T) {
	reaper := []string{"/home/u/.local/share/Steam/ubuntu12_32/reaper", "SteamLaunch", "AppId=312520", "--", "/games/x"}
	cases := []struct {
		name  string
		procs map[int][3][]string
		want  string
	}{
		{"nothing", map[int][3][]string{10: {{"zsh"}, {"zsh"}, {"HOME=/h"}}}, ""},
		{"steam client alone", map[int][3][]string{
			20: {{"steam"}, {"steam", "-silent"}, {"SteamAppId=440"}},
			21: {{"steamwebhelper"}, {"steamwebhelper", "SteamLaunch AppId=9"}, {"SteamAppId=440"}}}, ""},
		{"reaper argv", map[int][3][]string{30: {{"reaper"}, reaper, nil}}, "312520"},
		{"sh -c string", map[int][3][]string{31: {{"sh"}, {"/bin/sh", "-c", "steam-launch-wrapper -- reaper SteamLaunch AppId=4264483213 -- '/x'"}, nil}}, "4264483213"},
		{"game environ", map[int][3][]string{40: {{"hl2_linux"}, {"./hl2_linux"}, {"A=1", "SteamAppId=220", "B=2"}}}, "220"},
		{"app id zero", map[int][3][]string{50: {{"x"}, {"reaper", "SteamLaunch", "AppId=0"}, {"SteamAppId=0"}}}, ""},
		{"unreadable", map[int][3][]string{60: {nil, nil, nil}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id, _, ok := Game(proc(t, c.procs))
			if id != c.want || ok != (c.want != "") {
				t.Fatalf("Game = %q %v, want %q", id, ok, c.want)
			}
		})
	}
}

func TestRawReasons(t *testing.T) {
	game := proc(t, map[int][3][]string{7: {{"reaper"}, {"reaper", "SteamLaunch", "AppId=70"}, nil}})
	empty := proc(t, nil)
	dnd := func(v bool) func(context.Context) (bool, error) {
		return func(context.Context) (bool, error) { return v, nil }
	}
	ctx := context.Background()
	for _, c := range []struct {
		p      Probe
		ov     string
		open   bool
		reason string
	}{
		{Probe{empty, dnd(false)}, "", true, ""},
		{Probe{empty, dnd(true)}, "", false, ReasonDND},
		{Probe{game, dnd(true)}, "", false, "game:70"},
		{Probe{game, dnd(false)}, "on", true, ReasonOverride},
		{Probe{empty, dnd(false)}, "off", false, ReasonOverride},
		{Probe{empty, func(context.Context) (bool, error) { return true, os.ErrNotExist }}, "", true, ""},
	} {
		open, why := c.p.Raw(ctx, c.ov)
		if open != c.open || why != c.reason {
			t.Errorf("Raw(%q) = %v %q, want %v %q", c.ov, open, why, c.open, c.reason)
		}
	}
}

type rec struct{ calls []string }

func (r *rec) run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	if name == "ollama" && len(args) == 1 && args[0] == "ps" {
		return []byte("NAME    ID    SIZE    PROCESSOR    CONTEXT    UNTIL\norcarouter/Qwen3.8-27B-Uncensored:q6_K  041445b59882  25 GB  100% GPU  32768  2 minutes from now\n"), nil
	}
	return nil, nil
}

func TestWatcherTransitions(t *testing.T) {
	dir := t.TempDir()
	paused := false
	now := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	r := &rec{}
	var hooks []string
	w := &Watcher{Path: filepath.Join(dir, "run", "gpu-gate.json"), Dir: dir, Reopen: 20 * time.Second,
		Probe: Probe{Proc: proc(t, nil), Dunst: func(context.Context) (bool, error) { return paused, nil }},
		Now:   func() time.Time { return now },
		Act: Actions{Run: r.run, Ollama: "ollama", Router: "szmelc-router", RouterURL: "http://r", Provider: "ollama", Dir: dir,
			Alive: func(context.Context, string) ([]string, bool) { return nil, true },
			Hook: func(_ context.Context, s State) error {
				hooks = append(hooks, map[bool]string{true: "open", false: "closed"}[s.Open])
				return nil
			}}}
	ctx := context.Background()
	if s := w.Step(ctx); !s.Open {
		t.Fatalf("start: %+v", s)
	}
	r.calls = nil
	paused = true
	now = now.Add(2 * time.Second)
	s := w.Step(ctx)
	if s.Open || s.Reason != ReasonDND || !s.Since.Equal(now) {
		t.Fatalf("close: %+v", s)
	}
	// Order: hook (lanes pause) → router → ollama.
	want := []string{"szmelc-router ctl --url http://r disable ollama", "ollama ps", "ollama stop orcarouter/Qwen3.8-27B-Uncensored:q6_K"}
	if !slices.Equal(r.calls[:3], want) || hooks[len(hooks)-1] != "closed" {
		t.Fatalf("close effects = %q hooks %v", r.calls, hooks)
	}
	if f, err := ReadState(w.Path); err != nil || f.Open || f.Reason != ReasonDND {
		t.Fatalf("state file %+v %v", f, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gpu-gate.router")); err != nil {
		t.Fatal("router marker missing")
	}
	// Open again only after 20 s of steady open readings.
	paused = false
	for i := 0; i < 5; i++ {
		now = now.Add(4 * time.Second)
		if s := w.Step(ctx); s.Open {
			t.Fatalf("reopened after %d s", (i+1)*4)
		}
	}
	r.calls = nil
	now = now.Add(4 * time.Second)
	if s := w.Step(ctx); !s.Open {
		t.Fatalf("not reopened: %+v", s)
	}
	if !slices.Contains(r.calls, "szmelc-router ctl --url http://r enable ollama") || hooks[len(hooks)-1] != "open" {
		t.Fatalf("open effects = %q hooks %v", r.calls, hooks)
	}
	if _, err := os.Stat(filepath.Join(dir, "gpu-gate.router")); err == nil {
		t.Fatal("router marker left")
	}
	// Override off closes at once, on opens at once.
	if err := SetOverride(dir, "off"); err != nil {
		t.Fatal(err)
	}
	if s := w.Step(ctx); s.Open || s.Reason != ReasonOverride || s.Override != "off" {
		t.Fatalf("override off: %+v", s)
	}
	_ = SetOverride(dir, "on")
	if s := w.Step(ctx); !s.Open {
		t.Fatalf("override on: %+v", s)
	}
	_ = SetOverride(dir, "auto")
	if Override(dir) != "" {
		t.Fatal("auto left an override")
	}
}

func TestRouterLeavesManualDisable(t *testing.T) {
	dir := t.TempDir()
	r := &rec{}
	a := Actions{Run: r.run, Router: "szmelc-router", RouterURL: "http://r", Provider: "ollama", Dir: dir,
		Alive: func(context.Context, string) ([]string, bool) { return []string{"ollama"}, true }}
	a.router(context.Background(), false)
	a.router(context.Background(), true)
	if len(r.calls) != 0 {
		t.Fatalf("touched a manual disable: %q", r.calls)
	}
	a.Alive = func(context.Context, string) ([]string, bool) { return nil, false }
	a.router(context.Background(), false)
	if len(r.calls) != 0 {
		t.Fatalf("router down: ctl would edit the config, got %q", r.calls)
	}
}

func TestCurrentStaleFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gpu-gate.json")
	now := time.Now()
	p := Probe{Proc: proc(t, nil), Dunst: func(context.Context) (bool, error) { return true, nil }}
	if err := WriteState(path, State{Open: true, Updated: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if s := Current(context.Background(), path, dir, p, now); s.Open || s.Source != "live" || s.Reason != ReasonDND {
		t.Fatalf("stale file trusted: %+v", s)
	}
	_ = WriteState(path, State{Open: true, Updated: now.Add(-time.Second)})
	if s := Current(context.Background(), path, dir, p, now); !s.Open || s.Source != "watcher" {
		t.Fatalf("fresh file ignored: %+v", s)
	}
}

// A hook stuck on the lane lock must not keep the GPU loud.
func TestHookTimeoutStillStopsModels(t *testing.T) {
	old := HookWait
	HookWait = 50 * time.Millisecond
	defer func() { HookWait = old }()
	r := &rec{}
	block := make(chan struct{})
	defer close(block)
	a := Actions{Run: r.run, Ollama: "ollama", Hook: func(context.Context, State) error { <-block; return nil }}
	a.change(context.Background(), State{Open: false, Reason: ReasonDND}, false)
	if !slices.Contains(r.calls, "ollama stop orcarouter/Qwen3.8-27B-Uncensored:q6_K") {
		t.Fatalf("models not stopped: %q", r.calls)
	}
}

// A dead ollama while the gate is closed must not flood the journal: one line.
func TestOllamaDownLoggedOnce(t *testing.T) {
	dir := t.TempDir()
	var logs []string
	a := DefaultActions(dir)
	a.Run = func(context.Context, string, ...string) ([]byte, error) { return nil, os.ErrNotExist }
	a.Alive = func(context.Context, string) ([]string, bool) { return nil, false }
	a.Log = func(f string, v ...any) { logs = append(logs, fmt.Sprintf(f, v...)) }
	game := proc(t, map[int][3][]string{7: {{"reaper"}, {"reaper", "SteamLaunch", "AppId=70"}, nil}})
	w := &Watcher{Path: filepath.Join(dir, "run", "gpu-gate.json"), Dir: dir, Probe: Probe{Proc: game}, Act: a, Now: time.Now}
	for i := 0; i < 4; i++ {
		if s := w.Step(context.Background()); s.Open {
			t.Fatalf("step %d: open", i)
		}
	}
	if n := strings.Count(strings.Join(logs, "\n"), "ollama ps"); n != 1 {
		t.Fatalf("`ollama ps` logged %d times in %d lines, want once: %q", n, len(logs), logs)
	}
}
