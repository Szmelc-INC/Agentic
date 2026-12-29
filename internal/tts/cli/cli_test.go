package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	bconfig "github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
	"github.com/Szmelc-INC/Agentic/internal/tts"
)

func run(t *testing.T, in string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := NewRoot(strings.NewReader(in), &out, io.Discard)
	c.SetArgs(args)
	err := c.ExecuteContext(context.Background())
	return out.String(), err
}

func TestCommands(t *testing.T) {
	d := t.TempDir()
	t.Setenv("TTS_CONFIG", filepath.Join(d, "c.json"))
	t.Setenv("XDG_DATA_HOME", d)
	_ = os.WriteFile(filepath.Join(d, "c.json"), []byte(`{"listen":"127.0.0.1:1"}`), 0o600) // nothing listens there
	if out, err := run(t, "", "engines", "--json"); err != nil || !strings.Contains(out, `"server": false`) || !strings.Contains(out, "supertonic") {
		t.Errorf("%v %s", err, out)
	}
	if out, err := run(t, "", "stop"); err != nil || !strings.Contains(out, "no server") {
		t.Errorf("%v %s", err, out)
	}
	for _, sh := range []string{"zsh", "bash", "fish"} {
		if out, err := run(t, "", "completion", sh); err != nil || !strings.Contains(out, "tts") {
			t.Errorf("%s: %v", sh, err)
		}
	}
	_ = os.WriteFile(filepath.Join(d, "c.json"), []byte(`{`), 0o600)
	if _, err := run(t, "", "engines"); err == nil {
		t.Error("a broken config passes")
	}
	if out, err := run(t, "", "config", "path"); err != nil || !strings.Contains(out, "c.json") {
		t.Errorf("config path needs a good config: %v", err)
	}
}

func TestInput(t *testing.T) {
	e := &Env{In: strings.NewReader("from stdin")}
	if s, err := input(e, "", []string{"a", "b"}); err != nil || s != "a b" {
		t.Errorf("%q %v", s, err)
	}
	if s, err := input(e, "", nil); err != nil || s != "from stdin" {
		t.Errorf("%q %v", s, err)
	}
	if _, err := input(e, "x", []string{"a"}); err == nil {
		t.Error("text and file")
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("cut") }

func TestStoreKeepsTheOldFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.mp3")
	_ = os.WriteFile(p, []byte("old"), 0o600)
	if err := store(p, "mp3", broken{}); err == nil {
		t.Error("no error")
	}
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Errorf("overwritten with %q", b)
	}
	if l, _ := os.ReadDir(filepath.Dir(p)); len(l) != 1 {
		t.Errorf("left %v", l)
	}
	if err := store(p, "mp3", strings.NewReader("new")); err != nil {
		t.Error(err)
	}
}

func TestTUI(t *testing.T) {
	e := &Env{Cfg: tts.DefaultConfig(), St: ui.New(bconfig.Default().Colors)}
	m := newModel(context.Background(), e)
	var said tts.Speech
	m.speak = func(_ context.Context, q tts.Speech) error { said = q; return errors.New("no sound") }
	var tm tea.Model = m
	send := func(k tea.KeyMsg) tea.Cmd { var c tea.Cmd; tm, c = tm.Update(k); return c }
	send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Hej")})
	send(tea.KeyMsg{Type: tea.KeyTab}) // supertonic
	send(tea.KeyMsg{Type: tea.KeyF2})
	send(tea.KeyMsg{Type: tea.KeyF3})
	cmd := send(tea.KeyMsg{Type: tea.KeyCtrlS})
	if cmd == nil || !strings.Contains(tm.View(), "speaking") {
		t.Fatal("does not speak")
	}
	tm, _ = tm.Update(cmd())
	if said.Input != "Hej" || said.Model != "supertonic" || said.Voice != "F1" || said.Language != "pl" {
		t.Errorf("%+v", said)
	}
	if !strings.Contains(tm.View(), "no sound") {
		t.Error("the error is not shown")
	}
	send(tea.KeyMsg{Type: tea.KeyF1})
	if !strings.Contains(tm.View(), "next engine") {
		t.Error("no help")
	}
}
