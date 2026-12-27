package events

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/snap"
)

// The real night of 2026-12-25: both windows were reset for free around 05:50
// and the 7d one kept its resets_at. Several statusline sessions interleave.
func TestRealFreeReset(t *testing.T) {
	in, err := snap.Load("testdata/free-reset-20261225.jsonl", 0)
	if err != nil || len(in) < 100 {
		t.Fatalf("fixture: %d samples, %v", len(in), err)
	}
	s := FromSnapshots(in)
	ev := Detect(s, Config{})
	if n5, n7, nl := kinds(ev); n5 != 1 || n7 != 1 || nl != 0 {
		t.Fatalf("want one 5h and one 7d free reset, got %v", ev)
	}
	for _, k := range Chunks(s, Config{}) {
		// whole percents: a 4 pp chunk is ±1 pp wide; the leak gave 0.012
		if r := k.R(); r < 0.06 || r > 0.2 {
			t.Errorf("chunk %v → %v: r %.3f, the reset leaked into the ratio", k.Start, k.End, r)
		}
	}
}

func TestFree7dKeepsRatio(t *testing.T) {
	s := usage(14, 0.8, flat(0.125), 0, 1)
	at := t0.Add(32 * time.Hour)
	for i := range s {
		if !s[i].At.Before(at) {
			s[i].U7 = q(s[i].U7 - 0.60)
		}
	}
	ev := Detect(s, Config{})
	if n5, n7, nl := kinds(ev); n7 != 1 || n5+nl != 0 {
		t.Fatalf("want one 7d free reset only, got %v", ev)
	}
	for _, k := range Chunks(s, Config{}) {
		if r := k.R(); r < 0.1 || r > 0.15 {
			t.Errorf("chunk from %v: r %.3f", k.Start, r)
		}
	}
}

func TestStoreMerge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d", "events.jsonl")
	base := Regime{R: 0.125}
	reset := Event{Kind: FreeReset, Window: "7d", At: t0, Gained: 0.4}
	round := func(found []Event, cur Regime, ok bool) int {
		t.Helper()
		st, err := LoadStore(path)
		if err != nil {
			t.Fatal(err)
		}
		st.Merge(found, cur, ok, Config{})
		p := st.Pending()
		for _, i := range p {
			st.Records[i].Notified = true
		}
		if err := st.Save(path); err != nil {
			t.Fatal(err)
		}
		return len(p)
	}
	later := func(e Event, d time.Duration) Event { e.At = e.At.Add(d); return e }
	promo := Regime{At: t0.Add(50 * time.Hour), R: 0.06}
	for _, c := range []struct {
		name  string
		found []Event
		cur   Regime
		ok    bool
		want  int
	}{
		{"first run seeds silently", []Event{reset}, base, true, 0},
		{"same reset, re-dated", []Event{later(reset, 40*time.Minute)}, base, true, 0},
		{"other window", []Event{{Kind: FreeReset, Window: "5h", At: t0}}, base, true, 1},
		{"next reset", []Event{reset, later(reset, 30*time.Hour)}, base, true, 1},
		{"promo unconfirmed", nil, promo, false, 0},
		{"promo", nil, promo, true, 1},
		{"promo, chunk start moved", nil, Regime{At: promo.At.Add(9 * time.Hour), R: 0.065}, true, 0},
		{"history too short: no fake end", nil, base, false, 0},
		{"promo end", nil, base, true, 1},
		{"steady", nil, base, true, 0},
	} {
		if n := round(c.found, c.cur, c.ok); n != c.want {
			t.Errorf("%s: %d notifications, want %d", c.name, n, c.want)
		}
	}
}

func TestMeasured(t *testing.T) {
	path := filepath.Join(t.TempDir(), "regime.json")
	now := t0
	for _, c := range []struct {
		m    Measured
		want bool
	}{
		{Measured{R: 0.125, Confirmed: true, Updated: now.Add(-time.Hour)}, true},
		{Measured{R: 0.125, Updated: now}, false},
		{Measured{R: 0.125, Confirmed: true, Updated: now.Add(-30 * time.Hour)}, false},
		{Measured{R: 0.001, Confirmed: true, Updated: now}, false},
	} {
		if err := SaveMeasured(path, c.m); err != nil {
			t.Fatal(err)
		}
		if _, ok := LoadMeasured(path, now, 24*time.Hour); ok != c.want {
			t.Errorf("%+v: ok=%v", c.m, ok)
		}
	}
	if _, ok := LoadMeasured(path+".missing", now, time.Hour); ok {
		t.Error("missing file accepted")
	}
}
