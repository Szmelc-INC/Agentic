package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Szmelc-INC/Agentic/internal/army/scan"
)

func TestArmyScan(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MY_API_KEY=hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var out, errw bytes.Buffer
		c := NewRoot(&out, &errw)
		c.SetIn(strings.NewReader("y\n")) // a pipe is no consent
		c.SetArgs(append([]string{"army", "scan", "--no-color"}, args...))
		err := c.Execute()
		if s := out.String() + errw.String(); strings.Contains(s, "hunter2") {
			t.Errorf("value leaked: %s", s)
		}
		return out.String(), err
	}
	if o, err := run(dir, "--dry-run"); err != nil || !strings.Contains(o, "ESTIMATED FROM") {
		t.Errorf("dry run: %v\n%s", err, o)
	}
	if _, err := run(dir); err == nil || !strings.Contains(err.Error(), "consent") {
		t.Errorf("no terminal, no --yes: err = %v", err)
	}
	if _, err := os.Stat(scan.CachePath()); !os.IsNotExist(err) {
		t.Fatal("something was scanned without consent")
	}
	if o, err := run(dir, "--yes"); err != nil || !strings.Contains(o, "MY_API_KEY") {
		t.Errorf("scan: %v\n%s", err, o)
	}
	if o, err := run("--show", "--json"); err != nil || !strings.Contains(o, `"MY_API_KEY"`) {
		t.Errorf("show: %v\n%s", err, o)
	}
}
