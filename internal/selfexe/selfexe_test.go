package selfexe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func fakeExe(t *testing.T) (Exe, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(p, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	return Exe{Path: p, ino: inode(fi), mtime: fi.ModTime(), size: fi.Size()}, p
}

func TestStaleOnReplace(t *testing.T) {
	e, p := fakeExe(t)
	if e.Stale() {
		t.Fatal("fresh binary reported stale")
	}
	// install(1)-style replace: new file, rename over the old path.
	tmp := p + ".new"
	os.WriteFile(tmp, []byte("v2-longer"), 0o755)
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
	if !e.Stale() {
		t.Fatal("replaced binary not reported stale")
	}
}

func TestStaleOnMtime(t *testing.T) {
	e, p := fakeExe(t)
	os.Chtimes(p, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	if !e.Stale() {
		t.Fatal("touched binary not reported stale")
	}
}

func TestMissingIsNotStale(t *testing.T) {
	e, p := fakeExe(t)
	os.Remove(p)
	if e.Stale() || (Exe{}).Stale() {
		t.Fatal("missing/unknown binary must not be stale")
	}
}

func TestDeletedProcLink(t *testing.T) {
	e, _ := fakeExe(t)
	link := filepath.Join(t.TempDir(), "exe")
	os.Symlink(e.Path+" (deleted)", link)
	e.procExe = link
	if !e.Stale() {
		t.Fatal("'(deleted)' link not reported stale")
	}
}

type inner struct{ h int }

func (i *inner) Init() tea.Cmd { return nil }
func (i *inner) Update(m tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := m.(tea.WindowSizeMsg); ok {
		i.h = ws.Height
	}
	return i, nil
}
func (i *inner) View() string { return "INNER" }

func TestWrapBannerAndRestart(t *testing.T) {
	e, p := fakeExe(t)
	in := &inner{}
	m := Wrap(in, e)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	if m.restart || in.h != 24 || m.View() != "INNER" {
		t.Fatal("fresh: no banner, no restart, full height")
	}
	os.Chtimes(p, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	m.Update(checkMsg{})
	if in.h != 23 || !strings.Contains(m.View(), "ctrl+r") {
		t.Fatalf("stale: want banner and height 23, got h=%d", in.h)
	}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	if in.h != 29 {
		t.Fatalf("resize while stale: want 29, got %d", in.h)
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	if !m.restart || cmd == nil {
		t.Fatal("ctrl+r must request restart and quit")
	}
}
