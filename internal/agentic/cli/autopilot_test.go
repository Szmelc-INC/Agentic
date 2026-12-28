package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Szmelc-INC/Agentic/internal/centrala"
)

func TestAutopilotHookExitCode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("AGENTIC_AUTOPILOT_CONFIG", filepath.Join(dir, "none.json"))
	t.Setenv("PATH", os.Getenv("PATH")) // the command replaces it
	t.Setenv("SZ_AUTOPILOT", "T-0001")
	st := filepath.Join(dir, "agentic", "autopilot")
	if err := os.MkdirAll(st, 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	hook := func(cmd string) (int, string) {
		var errw bytes.Buffer
		out.Reset()
		root := NewRoot(&out, &errw)
		root.SetIn(strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"` + cmd + `"}}`))
		root.SetArgs([]string{"autopilot", "hook", "pre"})
		return ExitCode(root.Execute(), &errw), errw.String()
	}
	if code, msg := hook("make"); code != 0 || out.Len() != 0 {
		t.Fatalf("no hold: %d %s %s", code, msg, out.String())
	}
	if code, msg := hook("szmelc install X"); code != 2 || !strings.HasPrefix(msg, "ESCALATION GUARD: ") || !strings.Contains(out.String(),
		`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"ESCALATION GUARD: `) {
		t.Fatalf("escalation: %d %s %s", code, msg, out.String()) // deny JSON on stdout + exit 2
	}
	if err := os.WriteFile(filepath.Join(st, "hold"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, msg := hook("make"); code != 2 || !strings.HasPrefix(msg, "BUDGET HOLD") {
		t.Fatalf("hold: %d %q", code, msg) // Claude Code blocks a call only on 2
	}
	if code, _ := hook("git push"); code != 0 {
		t.Fatalf("checkpoint refused: %d", code)
	}
	t.Setenv("SZ_AUTOPILOT", "")
	for _, c := range []string{"make", "sudo ls"} {
		if code, _ := hook(c); code != 0 || out.Len() != 0 {
			t.Fatalf("%s refused outside a worker: %d %s", c, code, out.String())
		}
	}
}

func TestExitCode(t *testing.T) {
	var b bytes.Buffer
	if c := ExitCode(errors.New("x"), &b); c != 1 || b.String() != "agentic: x\n" {
		t.Fatalf("%d %q", c, b.String())
	}
}

func TestAutopilotCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AP_MODE", "")
	t.Setenv("AP_MAX", "")
	t.Setenv("PATH", os.Getenv("PATH"))
	for _, c := range []struct{ args, want string }{
		{"mode eco", "mode: ECO"}, {"max 3", "worker cap: 3"}, {"max", "worker cap: 3"},
		{"until 2027-01-03", "2027-01-03 00:00"}, {"until clear", "none"},
		{"trickle off", "trickle: off"}, {"trickle on", "trickle: on"},
		{"score T-0001 5 4 2 1 why", "T-0001 scored"}, {"escalate T-0001 high", "next run at effort high"},
		{"prompt ranker", "{{.Self}} rank show"}, {"config --init", "wrote "}, {"config", `"max_workers": 2`},
	} {
		if out := run(t, append([]string{"autopilot"}, strings.Fields(c.args)...)...); !strings.Contains(out, c.want) {
			t.Errorf("%s: %q, want %q", c.args, out, c.want)
		}
	}
}

func TestAutopilotLocalOnboard(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AGENTIC_AUTOPILOT_CONFIG", filepath.Join(dir, "none.json"))
	t.Setenv("PATH", os.Getenv("PATH"))

	// Case 1: onboarding file exists → prints path + text.
	obPath := filepath.Join(dir, "agentic", "local", "ONBOARD.md")
	if err := os.MkdirAll(filepath.Dir(obPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(obPath, []byte("  # My Onboard\nBe kind.\n  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := run(t, "autopilot", "local", "onboard")
	if !strings.Contains(out, obPath) || !strings.Contains(out, "# My Onboard\nBe kind.") {
		t.Fatalf("onboard with file: %q", out)
	}

	// Case 2: onboarding file missing → "no onboarding (PATH missing)".
	if err := os.Remove(obPath); err != nil {
		t.Fatal(err)
	}
	out = run(t, "autopilot", "local", "onboard")
	if !strings.Contains(out, "no onboarding") || !strings.Contains(out, obPath) {
		t.Fatalf("onboard missing file: %q", out)
	}

	// Case 3: onboard path empty → "onboarding off".
	cfg := filepath.Join(dir, "autopilot.json")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(`{"local_lane": {"onboard": ""}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTIC_AUTOPILOT_CONFIG", cfg)
	out = run(t, "autopilot", "local", "onboard")
	if !strings.Contains(out, "onboarding off") {
		t.Fatalf("onboard off: %q", out)
	}
}

func TestMountedCommands(t *testing.T) {
	var b bytes.Buffer
	if c := ExitCode(centrala.ErrRefused, &b); c != 3 {
		t.Fatalf("refused: exit %d, the centrala binary uses 3", c)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CENTRALA_ROOT", t.TempDir())
	if out := run(t, "centrala", "ls", "--json"); strings.TrimSpace(out) == "" {
		t.Fatal("centrala ls printed nothing")
	}
	root := NewRoot(&b, &b)
	for _, p := range [][]string{{"budget", "plan"}, {"centrala", "perm"}, {"hq", "resume"}, {"ap", "tick"}} {
		if c, _, err := root.Find(p); err != nil || c.Name() != p[1] {
			t.Errorf("%v: %v %v", p, c.CommandPath(), err)
		}
	}
	if c, _, _ := root.Find([]string{"budget", "completion"}); c.Name() == "completion" {
		t.Error("mounted commands must not have their own completion")
	}
}

func TestAutopilotViewArgs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	for _, c := range []struct{ args, want string }{
		{"view nope", "panel is one of budget, workers, queue, log, all"},
		{"loop budget 0", "SECONDS must be a positive number"},
		{"view budget --watch 1s --json", "does not combine with --json"},
	} {
		var out, errb bytes.Buffer
		root := NewRoot(&out, &errb)
		root.SetArgs(append([]string{"autopilot"}, strings.Fields(c.args)...))
		err := root.Execute()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", c.args, err, c.want)
		}
	}
}
