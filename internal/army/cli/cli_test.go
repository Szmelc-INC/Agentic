package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "cfg"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("ARMY_LEDGER", "")
	// seven keys for the "1"-key built-in workers, as a real overlay has
	over := filepath.Join(dir, "roster.toml")
	src := strings.ReplaceAll(roster.DefaultTOML(), `keys = ["1"]`, `keys = ["1", "2", "3", "5", "6", "7", "8"]`)
	if err := os.WriteFile(over, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARMY_ROSTER", over)
	t.Setenv("NO_COLOR", "1")
	return dir
}

func TestExitCodes(t *testing.T) {
	dir := isolate(t)
	quiet(t)
	cases := []struct {
		args []string
		want int
	}{
		{[]string{"roster"}, ExitOK},
		{[]string{"show", "gemini"}, ExitOK},
		{[]string{"show", "nope"}, ExitUsage},
		{[]string{"take", "chatgpt", "-n", "50"}, ExitOK},
		{[]string{"take", "chatgpt"}, ExitNoRoom},
		{[]string{"free", "chatgpt"}, ExitOK},
		{[]string{"take", "chatgpt"}, ExitOK},
		{[]string{"take", "gemma31-api", "gemma-4-31b-it", "--tokens", "20000"}, ExitTooBig},
		{[]string{"take", "gemini"}, ExitUsage}, // which bucket?
		{[]string{"take", "gemini/4", "gemini-3.8-flash"}, ExitUsage},
		{[]string{"mark", "gemini", "gemini-3.8-flash", "--daily"}, ExitUsage}, // which key?
		{[]string{"mark", "gemini/3", "gemini-3.7-flash", "--daily", "--reason", "quotaValue 20"}, ExitOK},
		{[]string{"take", "gemini/3", "gemini-3.8-flash"}, ExitNoRoom},
		{[]string{"take", "gemini", "gemini-3.8-flash"}, ExitOK}, // another key
		{[]string{"quota", "--all"}, ExitOK},
		{[]string{"events", "-n", "3"}, ExitOK},
		{[]string{"reset", "chatgpt"}, ExitUsage},
		{[]string{"reset", "chatgpt", "--yes"}, ExitOK},
		{[]string{"plan", dir, "--lang", "xx"}, ExitUsage},
		{[]string{"config", "init"}, ExitOK},
		{[]string{"config", "init"}, ExitErr}, // never overwrites
		{[]string{"tui", "--render", "--size", "100x30", "--keys", "2"}, ExitOK},
		{[]string{"bogus"}, ExitUsage},
	}
	for _, c := range cases {
		if got := run(c.args); got != c.want {
			t.Errorf("army %v = %d, want %d", c.args, got, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "state", "army", "ledger.json")); err != nil {
		t.Error("ledger not written to XDG_STATE_HOME/army")
	}
}

func TestPlanRuns(t *testing.T) {
	dir := isolate(t)
	quiet(t)
	for i := 0; i < 30; i++ {
		if err := os.WriteFile(filepath.Join(dir, "item"+string(rune('a'+i%26))+string(rune('a'+i/26))+".md"), make([]byte, 0), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(dir, "data.jsonl")
	line := []byte(`{"text":"` + string(make([]byte, 0)) + `lorem ipsum dolor sit amet"}` + "\n")
	var b []byte
	for i := 0; i < 500; i++ {
		b = append(b, line...)
	}
	if err := os.WriteFile(data, b, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"plan", data, "--lines"},
		{"plan", data, "--lines", "--json"},
		{"plan", data, "--lines", "--private", "--deadline", "1h", "--all"},
		{"plan", data, "--lines", "--only", "mercury,gemini", "--levels", "3"},
	} {
		if got := run(args); got != ExitOK {
			t.Errorf("army %v = %d", args, got)
		}
	}
}

// quiet sends stdout/stderr of the commands to /dev/null for the test.
func quiet(t *testing.T) {
	t.Helper()
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	so, se := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = null, null
	t.Cleanup(func() { os.Stdout, os.Stderr = so, se; null.Close() })
}
