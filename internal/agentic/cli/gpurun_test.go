package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Szmelc-INC/Agentic/internal/gpugate"
	"github.com/Szmelc-INC/Agentic/internal/gpulease"
)

func TestGateRun(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(leaseEnv, "")
	if err := gpugate.SetOverride(gpugate.StateDir(), "on"); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(run, "out")
	code := func(args ...string) int {
		t.Helper()
		root := NewRoot(io.Discard, io.Discard)
		root.SetArgs(append([]string{"gpu-gate", "run"}, args...))
		return ExitCode(root.Execute(), io.Discard)
	}
	// The command's own flags and exit code come through, the lease is held meanwhile.
	if got := code("--", "sh", "-c", `ls "$1" > "$2"; exit 7`, "x", gpulease.Dir(), out); got != 7 {
		t.Fatalf("exit %d, want 7", got)
	}
	if b, _ := os.ReadFile(out); len(b) == 0 || string(b) == "mutex\n" {
		t.Errorf("no lease while the command ran: %q", b)
	}
	if left := gpulease.List(gpulease.Dir()); len(left) != 0 {
		t.Errorf("leases left: %v", left)
	}
	if got := code("sh", "-c", "kill -TERM $$"); got != 143 {
		t.Errorf("killed command: exit %d, want 143", got)
	}
	if got := code("no-such-command"); got != 127 {
		t.Errorf("no such command: exit %d", got)
	}

	l, err := gpulease.Acquire(t.Context(), gpulease.Dir(), gpulease.Entry{Model: "a", Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if got := code("--timeout", "50ms", "--", "true"); got != 1 {
		t.Errorf("GPU taken: exit %d, want 1", got)
	}
	if got := code("--timeout", "5s", "-m", "a:latest", "--", "true"); got != 0 {
		t.Errorf("same model: exit %d, want 0", got)
	}
	l.Release()
}

func TestOuterLease(t *testing.T) {
	all := []gpulease.Entry{{ID: "whole", Holding: true}, {ID: "a", Model: "a", Holding: true}, {ID: "w", Model: "a"}}
	for _, c := range []struct {
		id, model string
		in, fail  bool
	}{{"", "a", false, false}, {"gone", "a", false, false}, {"w", "a", false, false}, {"whole", "a", true, false},
		{"whole", "", true, false}, {"a", "a:latest", true, false}, {"a", "b", false, true}, {"a", "", false, true}} {
		if in, err := outerLease(all, c.id, c.model); in != c.in || (err != nil) != c.fail {
			t.Errorf("%+v: %v %v", c, in, err)
		}
	}
	if got := commandName([]string{"/usr/bin/curl", "https://user:secret@host"}); got != "curl" {
		t.Errorf("commandName: %q", got)
	}
}
