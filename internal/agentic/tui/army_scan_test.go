package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/Szmelc-INC/Agentic/internal/army/scan"
)

// scanDisks makes n temp dirs the mounted disks, each with a key file.
func scanDisks(t *testing.T, n int) []string {
	t.Helper()
	armyFiles(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	mi := ""
	for i := range n {
		d := filepath.Join(root, fmt.Sprintf("disk%02d", i))
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, ".env"), []byte(fmt.Sprintf("DISK%02d_API_KEY=hunter2\n", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		mi += fmt.Sprintf("%d 1 8:%d / %s rw - ext4 /dev/none%d rw\n", i+10, i, d, i)
		out = append(out, d)
	}
	p := filepath.Join(root, "mountinfo")
	if err := os.WriteFile(p, []byte(mi), 0o644); err != nil {
		t.Fatal(err)
	}
	old := scanHost
	scanHost = scan.Host{MountInfo: p, SysBlock: root, Usage: func(string) (int64, int64, error) { return 6000000, 1 << 40, nil }}
	t.Cleanup(func() { scanHost = old })
	return out
}

func scanned(t *testing.T) int {
	t.Helper()
	c, err := scan.Load(scan.CachePath())
	if err != nil {
		t.Fatal(err)
	}
	return len(c.Roots)
}

func TestArmyScanConsent(t *testing.T) {
	disks := scanDisks(t, 2)
	m := send(t, newModel(t, fixture(t)), typ("5")...)
	m = press(t, m, typ("s")[0])
	want(t, view(m), "[Scan]", "Scan these 2 disks now?", "about 4m00s", "y start", disks[0], disks[1], "never values", "file count")

	// no key but y starts, and none leaks to the core
	for _, k := range append(typ("r1:/?"), key(tea.KeyEnter), key(tea.KeyTab)) {
		m = press(t, m, k)
	}
	a := m.activeScreen().(*armyScreen)
	if a.workers.scan.run != nil || a.workers.scan.consent == nil || m.help {
		t.Fatal("the question must stay open and nothing may start")
	}
	m = press(t, m, key(tea.KeyEsc))
	m = send(t, m, readScan())
	want(t, view(m), "no scan yet")
	m = send(t, m, reportMsg{fixture(t)})
	if a.workers.scan.run != nil || scanned(t) != 0 {
		t.Fatal("scanned without consent")
	}

	// the second disk is taken off; y scans the first only
	m = press(t, m, typ("s")[0])
	m = send(t, m, typ("j ")...)
	want(t, view(m), "Scan these 1 disks now?", "[ ]")
	nm, cmd := m.Update(typ("y")[0])
	m = nm.(Model)
	want(t, view(m), "scanning 1/1 "+disks[0], "x stop")
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("want scan + tick, got %T", cmd())
	}
	done := batch[0]()
	m = send(t, m, typ("1")...) // lands after a tab switch
	nm, cmd = m.Update(done)
	m = send(t, nm.(Model), cmd())
	m = send(t, m, typ("5")...)
	want(t, view(m), "scan finished", "DISK00_API_KEY", "Keys (names only)")
	notWant(t, view(m), "DISK01_API_KEY", "hunter2", "--all")
	if scanned(t) != 1 {
		t.Error("want one cached disk")
	}
	m = send(t, m, append(typ("/nomatch"), key(tea.KeyEnter))...)
	notWant(t, view(m), "DISK00_API_KEY")
}

func TestArmyScanStop(t *testing.T) {
	scanDisks(t, 1)
	m := press(t, send(t, newModel(t, fixture(t)), typ("5")...), typ("s")[0])
	nm, cmd := m.Update(typ("y")[0])
	batch := cmd().(tea.BatchMsg)
	m = send(t, nm.(Model), typ("x")...) // before the walk begins
	m = send(t, m, batch[0]())
	want(t, view(m), "scan stopped", "0 of 1 disks done")
	if scanned(t) != 0 {
		t.Error("a stopped scan must not be cached")
	}
}

func TestArmyScanFits(t *testing.T) {
	scanDisks(t, 30)
	for _, w := range []int{80, 120} {
		m := send(t, newModel(t, fixture(t)), tea.WindowSizeMsg{Width: w, Height: 24})
		m = press(t, send(t, m, typ("5")...), typ("s")[0])
		for _, keys := range []string{"", strings.Repeat("j", 40)} {
			m = send(t, m, typ(keys)...)
			want(t, view(m), "Scan these 30 disks now?", "▶")
			ls := strings.Split(m.View(), "\n")
			if len(ls) != 24 {
				t.Errorf("width %d: %d lines, want 24", w, len(ls))
			}
			for _, l := range ls {
				if ansi.StringWidth(l) > w {
					t.Errorf("width %d: line too wide: %q", w, ansi.Strip(l))
				}
			}
		}
	}
}
