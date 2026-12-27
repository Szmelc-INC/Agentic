package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

var loc, _ = time.LoadLocation("Europe/Warsaw")

// atomicSizes mimics ATOMIC's 2,210 chunks: median ~4 KB, 1,579 of them <= 8 KB.
func atomicSizes() []int {
	var s []int
	for i := 0; i < 2210; i++ {
		switch {
		case i < 1105:
			s = append(s, 2500+i%1500) // 2.5-4 KB
		case i < 1579:
			s = append(s, 4000+(i%4000)) // 4-8 KB
		default:
			s = append(s, 8200+(i%20000)) // bigger
		}
	}
	return s
}

func opts() Opts {
	return Opts{PromptChars: 3400, AnswerTokens: 900, Levels: 1, Retry: 1, MaxPack: 8, MinQuality: 0.85, TopShare: 0.1, Lang: "code", CPT: 2.7}
}

func find(p Plan, w string) Option {
	for _, o := range p.Options {
		if o.Worker == w {
			return o
		}
	}
	return Option{}
}

func TestAtomicAsRunVsPacked(t *testing.T) {
	r, _ := roster.Load("")
	r = multiKey(r)
	st := &quota.State{Entries: map[string]*quota.Entry{}}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, loc) // just after the 09:00 Gemini reset
	in := FromSizes(atomicSizes())
	if in.Items != 2210 || in.P50 < 3500 || in.P50 > 4500 {
		t.Fatalf("input %+v", in)
	}

	o := opts()
	o.MaxPack = 1
	g := find(Make(in, o, r, st, now, loc), "gemini")
	// ARMY.md §5: 2,210 requests, 4 days at 560/day.
	if g.Requests != 2210 || g.Today != 560 || g.PerDay != 560 || g.Days != 3 {
		t.Fatalf("as run: %+v", g)
	}
	// 4 quota days = today + 3 resets: the last batch starts at the third 09:00 reset, ~71h from 10:00.
	if g.ETA < 71*time.Hour || g.ETA > 72*time.Hour {
		t.Fatalf("as run ETA %s", Dur(g.ETA))
	}

	packed := find(Make(in, opts(), r, st, now, loc), "gemini")
	if packed.Pack != 8 || packed.Requests != 277 || packed.Days != 0 {
		t.Fatalf("packed: %+v", packed)
	}
}

func TestPrivateOnlyLocal(t *testing.T) {
	r, _ := roster.Load("")
	r = multiKey(r)
	st := &quota.State{Entries: map[string]*quota.Entry{}}
	o := opts()
	o.Private = true
	p := Make(FromSizes(atomicSizes()), o, r, st, time.Now(), loc)
	for _, op := range p.Options {
		if op.Skip == "" && !op.Private {
			t.Errorf("%s offered for a private job", op.Worker)
		}
	}
	if len(p.Recommend) == 0 || p.Recommend[len(p.Recommend)-1].Worker != "gemma12-local" {
		t.Fatalf("private mass should go to gemma12-local: %+v %v", p.Recommend, p.Notes)
	}
}

func TestRecommendStrongAndMass(t *testing.T) {
	r, _ := roster.Load("")
	r = multiKey(r)
	st := &quota.State{Entries: map[string]*quota.Entry{}}
	p := Make(FromSizes(atomicSizes()), opts(), r, st, time.Date(2026, 12, 25, 10, 0, 0, 0, loc), loc)
	if len(p.Recommend) != 2 || p.Recommend[0].Role != "strong" || p.Recommend[0].Worker != "gemini" || p.Recommend[0].Items != 221 {
		t.Fatalf("recommend %+v notes %v", p.Recommend, p.Notes)
	}
	if m := p.Recommend[1]; m.Role != "mass" || m.Items != 2210-221 || m.Worker == "flash-lite" {
		t.Fatalf("mass %+v (unknown caps must not carry the mass without --allow-unknown)", m)
	}
}

func TestDeadlineAndTooBig(t *testing.T) {
	r, _ := roster.Load("")
	r = multiKey(r)
	st := &quota.State{Entries: map[string]*quota.Entry{}}
	o := opts()
	o.Deadline = time.Hour
	o.Only = []string{"gemma12-local"}
	p := Make(FromSizes(atomicSizes()), o, r, st, time.Now(), loc)
	if op := find(p, "gemma12-local"); op.Feasible || len(p.Recommend) != 0 {
		t.Fatalf("local cannot do 2,210 items in 1h: %+v", op)
	}
	o = opts()
	o.Only = []string{"google-ai"}
	op := find(Make(FromSizes([]int{100, 200, 50000}), o, r, st, time.Now(), loc), "google-ai")
	if op.TooBig != 1 {
		t.Fatalf("google-ai 8K-char cap: too big = %d", op.TooBig)
	}
}

func TestMeasureFilesAndLines(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "a.md"), []byte(strings.Repeat("ż", 100)), 0o644))
	must(os.WriteFile(filepath.Join(dir, "b.txt"), []byte("hello"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{1, 0, 2}, 0o644))
	must(os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	must(os.WriteFile(filepath.Join(dir, ".git", "x.md"), []byte("hidden"), 0o644))
	in, err := Measure([]string{dir}, MeasureOpts{})
	must(err)
	if in.Items != 2 || in.Total != 105 || in.Max != 100 {
		t.Fatalf("files: %+v", in)
	}
	in, err = Measure([]string{dir}, MeasureOpts{Exts: []string{"md"}})
	must(err)
	if in.Items != 1 {
		t.Fatalf("ext filter: %+v", in)
	}
	j := filepath.Join(dir, "items.jsonl")
	must(os.WriteFile(j, []byte("{\"a\":1}\n\n{\"b\":22}\n"), 0o644))
	in, err = Measure([]string{j}, MeasureOpts{Lines: true})
	must(err)
	if in.Items != 2 || in.Max != 8 {
		t.Fatalf("lines: %+v", in)
	}
}

func TestDur(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "0s", 45 * time.Second: "45s", 12 * time.Minute: "12m",
		200 * time.Minute: "3h20m", 3 * time.Hour: "3h", 52 * time.Hour: "2d4h"} {
		if got := Dur(d); got != want {
			t.Errorf("Dur(%s) = %s, want %s", d, got, want)
		}
	}
}

// multiKey gives the built-in "1"-key workers seven keys, as a real overlay would.
func multiKey(r roster.Roster) roster.Roster {
	for i := range r.Workers {
		if len(r.Workers[i].Keys) == 1 && r.Workers[i].Keys[0] == "1" {
			r.Workers[i].Keys = []string{"1", "2", "3", "5", "6", "7", "8"}
		}
	}
	return r
}
