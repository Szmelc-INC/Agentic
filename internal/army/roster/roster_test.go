package roster

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuiltinParsesAndValidates(t *testing.T) {
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Workers) < 20 {
		t.Fatalf("only %d workers", len(r.Workers))
	}
	g, ok := r.Find("gemini")
	if !ok || len(g.Keys) != 1 || len(g.Buckets) != 4 {
		t.Fatalf("gemini: %+v", g)
	}
	for alias, bucket := range map[string]string{"gemini-3.7-flash": "gemini-3.8-flash", "gemini-flash-latest": "gemini-3.8-flash", "gemini-3.5-flash": "gemini-3.6-flash"} {
		b, ok := g.Bucket(alias)
		if !ok || b.Name != bucket {
			t.Errorf("%s -> %q, want %s", alias, b.Name, bucket)
		}
	}
	if !r.Workers[0].Unlimited() {
		t.Error("first worker (local gemma) should have no quota")
	}
}

func TestMergeReplaceDisableAppend(t *testing.T) {
	base, _ := Load("")
	over, err := Parse(`
[[worker]]
name = "mercury"
kind = "guest"
window = 1000
[[worker]]
name = "codex"
disabled = true
kind = "cli"
[[worker]]
name = "my-local"
kind = "local"
private = true
window = 8000
`, "test")
	if err != nil {
		t.Fatal(err)
	}
	m := Merge(base, over)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if w, _ := m.Find("mercury"); w.Window != 1000 {
		t.Errorf("mercury not replaced: %d", w.Window)
	}
	if _, ok := m.Find("codex"); ok {
		t.Error("codex not dropped")
	}
	if w, ok := m.Find("my-local"); !ok || !w.Private || w.Keys[0] != "-" || w.Parallel != 1 {
		t.Errorf("my-local: %+v", w)
	}
}

func TestValidateRejects(t *testing.T) {
	for name, src := range map[string]string{
		"unknown key": "[[worker]]\nname = \"x\"\nkind = \"api\"\nbogus = 1\n",
		"bad kind":    "[[worker]]\nname = \"x\"\nkind = \"robot\"\n",
		"bad reset":   "[[worker]]\nname = \"x\"\nkind = \"api\"\nbuckets = [{ name = \"b\", limits = [{ per = \"day\", unit = \"requests\", value = 1, reset = \"25:00\" }] }]\n",
		"dup model":   "[[worker]]\nname = \"x\"\nkind = \"api\"\nbuckets = [{ name = \"a\", models = [\"m\"] }, { name = \"b\", models = [\"m\"] }]\n",
	} {
		r, err := Parse(src, name)
		if err == nil {
			err = r.Validate()
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestWindows(t *testing.T) {
	waw, _ := time.LoadLocation("Europe/Warsaw")
	now := time.Date(2026, 12, 25, 5, 0, 0, 0, waw)
	s, e := Limit{Per: "day", Reset: "09:00"}.Window(now, waw)
	if !s.Equal(time.Date(2026, 12, 24, 9, 0, 0, 0, waw)) || !e.Equal(time.Date(2026, 12, 25, 9, 0, 0, 0, waw)) {
		t.Errorf("09:00 window: %v %v", s, e)
	}
	s, _ = Limit{Per: "day", Reset: "00:00 UTC"}.Window(now, waw)
	if !s.Equal(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("UTC window start %v", s)
	}
	s, e = Limit{Per: "month", Reset: "1"}.Window(now, waw)
	if s.Day() != 1 || s.Month() != 12 || e.Month() != 1 {
		t.Errorf("month window: %v %v", s, e)
	}
	s, e = Limit{Per: "minute"}.Window(now.Add(30*time.Second), waw)
	if e.Sub(s) != time.Minute || !s.Equal(now) {
		t.Errorf("minute window: %v %v", s, e)
	}
}

func TestShort(t *testing.T) {
	for v, want := range map[int64]string{999: "999", 16000: "16K", 32768: "32.8K", 1000000: "1M", 220000: "220K", 6007603: "6M", 25404697: "25.4M"} {
		if got := Short(v); got != want {
			t.Errorf("Short(%d) = %s, want %s", v, got, want)
		}
	}
}

func TestUsable(t *testing.T) {
	loc := time.UTC
	w := Worker{Status: "locked", Until: "2027-01-15 08:02"}
	if ok, _ := w.Usable(time.Date(2027, 1, 15, 8, 1, 0, 0, loc), loc); ok {
		t.Error("usable before until")
	}
	if ok, _ := w.Usable(time.Date(2027, 1, 15, 8, 2, 0, 0, loc), loc); !ok {
		t.Error("not usable after until")
	}
}

func TestReplacementKeepsCovers(t *testing.T) {
	base, _ := Load("")
	over, err := Parse("[[worker]]\nname = \"gemini\"\nkind = \"api\"\n", "test")
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := Merge(base, over).Covering("router:google"); w.Name != "gemini" {
		t.Errorf("router:google covered by %q", w.Name)
	}
}

func TestDamagedDiscoveryIsIgnored(t *testing.T) {
	p := filepath.Join(t.TempDir(), "discovered.json")
	for _, src := range []string{"{", `{"workers":[{"name":"BAD NAME","kind":"robot"}]}`} {
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		r, err := LoadWith("", p)
		base, _ := Load("")
		if err != nil || len(r.Workers) != len(base.Workers) {
			t.Errorf("%s: %d workers, %v", src, len(r.Workers), err)
		}
	}
}
