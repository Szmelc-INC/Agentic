package quota

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

var loc, _ = time.LoadLocation("Europe/Warsaw")

func worker(t *testing.T, name string) (roster.Worker, roster.Bucket) {
	t.Helper()
	r, err := roster.Load("")
	r = multiKey(r)
	if err != nil {
		t.Fatal(err)
	}
	w, ok := r.Find(name)
	if !ok {
		t.Fatal(name)
	}
	if len(w.Buckets) == 0 {
		return w, roster.Bucket{}
	}
	return w, w.Buckets[0]
}

func TestTakeUntilFullThenRollover(t *testing.T) {
	w, b := worker(t, "chatgpt") // 50 req/day, reset 00:00
	st := &State{Entries: map[string]*Entry{}}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, loc)
	for i := 0; i < 50; i++ {
		if d, _ := st.Take(w, "-", b, 1, 0, now, loc); !d.OK {
			t.Fatalf("take %d denied: %s", i, d.Reason)
		}
	}
	d, ev := st.Take(w, "-", b, 1, 0, now, loc)
	if d.OK || ev.Op != "deny" || !d.Until.Equal(time.Date(2026, 12, 26, 0, 0, 0, 0, loc)) {
		t.Fatalf("51st: %+v", d)
	}
	st.Free(w, "-", b, 1, 0, now, loc)
	if d, _ := st.Take(w, "-", b, 1, 0, now, loc); !d.OK {
		t.Fatal("free did not give room back")
	}
	if d, _ := st.Take(w, "-", b, 1, 0, now.Add(14*time.Hour), loc); !d.OK {
		t.Fatal("no rollover after the reset")
	}
}

func TestMinuteTokens(t *testing.T) {
	w, b := worker(t, "gemma31-api") // 16K tok/min
	st := &State{Entries: map[string]*Entry{}}
	now := time.Date(2026, 12, 25, 10, 0, 5, 0, loc)
	if d, _ := st.Take(w, "1", b, 1, 20000, now, loc); d.OK || !d.Never {
		t.Fatalf("20K tokens should never pass: %+v", d)
	}
	if d, _ := st.Take(w, "1", b, 1, 12000, now, loc); !d.OK {
		t.Fatal(d.Reason)
	}
	d, _ := st.Take(w, "1", b, 1, 6000, now, loc)
	if d.OK || !d.Until.Equal(time.Date(2026, 12, 25, 10, 1, 0, 0, loc)) {
		t.Fatalf("second take: %+v", d)
	}
	if d, _ := st.Take(w, "2", b, 1, 6000, now, loc); !d.OK {
		t.Fatal("other key should be independent")
	}
}

func TestMarkDailyAndUnknownCap(t *testing.T) {
	w, b := worker(t, "gemini")
	st := &State{Entries: map[string]*Entry{}}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, loc)
	st.Mark(w, "3", b, time.Time{}, true, "quotaValue 20", now, loc)
	d := st.Check(w, "3", b, 1, 0, now, loc)
	if d.OK || !d.Until.Equal(time.Date(2026, 12, 26, 9, 0, 0, 0, loc)) {
		t.Fatalf("after daily mark: %+v", d)
	}
	lite, lb := worker(t, "flash-lite") // no known cap
	for i := 0; i < 1000; i++ {
		if d, _ := st.Take(lite, "1", lb, 1, 0, now, loc); !d.OK {
			t.Fatal("unknown cap filled up")
		}
	}
	st.Mark(lite, "1", lb, now.Add(time.Hour), false, "429", now, loc)
	if d := st.Check(lite, "1", lb, 1, 0, now, loc); d.OK {
		t.Fatal("a 429 did not close a bucket with unknown caps")
	}
	if d := st.Check(lite, "1", lb, 1, 0, now.Add(61*time.Minute), loc); !d.OK {
		t.Fatal("bucket did not reopen")
	}
}

func TestRemaining(t *testing.T) {
	w, _ := worker(t, "gemini")
	st := &State{Entries: map[string]*Entry{}}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, loc)
	today, perDay, limited := st.Remaining(w, 1000, now, loc)
	if !limited || today != 560 || perDay != 560 {
		t.Fatalf("gemini remaining %d/%d %v", today, perDay, limited)
	}
	st.Mark(w, "1", w.Buckets[0], time.Time{}, true, "", now, loc)
	if today, _, _ = st.Remaining(w, 1000, now, loc); today != 540 {
		t.Fatalf("after closing one bucket: %d", today)
	}
	m, _ := worker(t, "mercury")
	if _, _, limited := st.Remaining(m, 1000, now, loc); limited {
		t.Fatal("mercury has no quota")
	}
}

func TestUpdateIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	w, b := worker(t, "deepai") // 100/day
	now := time.Now()
	var mu sync.Mutex
	granted := 0
	var wg sync.WaitGroup
	for i := 0; i < 130; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := Update(path, func(st *State) ([]Event, error) {
				d, ev := st.Take(w, "-", b, 1, 0, now, loc)
				if d.OK {
					mu.Lock()
					granted++
					mu.Unlock()
				}
				return []Event{ev}, nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if granted != 100 {
		t.Fatalf("granted %d of 130 with a 100/day cap", granted)
	}
	evs, err := ReadEvents(EventsPath(path))
	if err != nil || len(evs) != 130 {
		t.Fatalf("events: %d %v", len(evs), err)
	}
}

func TestAtomicImport(t *testing.T) {
	r, _ := roster.Load("")
	r = multiKey(r)
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, loc)
	until := now.Add(3 * time.Hour).Unix()
	past := now.Add(-time.Hour).Unix()
	src := `{"3|gemini-3.7-flash": ` + itoa(until) + `, "5|gemma-4-31b-it": ` + itoa(until) + `, "4|gemini-3.8-flash": ` + itoa(until) + `, "1|gemini-helium": ` + itoa(past) + `}`
	p := filepath.Join(dir, "gemini-ledger.json")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	st := &State{Entries: map[string]*Entry{}}
	n, err := st.AtomicImport(p, r, now, loc)
	if err != nil || n != 2 { // key 4 is not ours, helium has passed
		t.Fatalf("imported %d, %v", n, err)
	}
	g, _ := r.Find("gemini")
	b, _ := g.Bucket("gemini-3.8-flash")
	if d := st.Check(g, "3", b, 1, 0, now, loc); d.OK {
		t.Fatal("ATOMIC refusal not applied (alias 3.7 -> 3.8 bucket)")
	}
}

func itoa(v int64) string {
	b := []byte{}
	if v == 0 {
		return "0"
	}
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	return string(b)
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
