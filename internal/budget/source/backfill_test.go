package source

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/calc"
)

func sampleLines(t *testing.T, o *OAuthSource) []string {
	t.Helper()
	b, err := os.ReadFile(o.Samples)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

// A process without sample recording refreshed the cache: whoever reads it
// from the cache records it, once.
func TestBackfillForeignCache(t *testing.T) {
	s, o, start := newLimited(t)
	foreign := func(at time.Time, r5 time.Time) {
		t.Helper()
		if err := writeCache(o.Cache, calc.Reading{Src: OAuthSrc, At: at, U5: 0.071, R5: r5,
			U7: 0.32899999999999996, R7: start.Add(72 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	at := start.Add(time.Minute + 855*time.Millisecond)
	foreign(at, start.Add(4*time.Hour))
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, err := o.Read(context.Background(), at.Add(time.Minute), true); err != nil || !r.Cached {
				t.Errorf("read: %+v %v", r, err)
			}
		}()
	}
	wg.Wait()
	want := `{"d7":32.9,"d7_reset":` + itoa(start.Add(72*time.Hour).Unix()) + `,"h5":7.1,"h5_reset":` +
		itoa(start.Add(4*time.Hour).Unix()) + `,"session":"oauth","ts":` + itoa(at.Unix()) + `}`
	if l := sampleLines(t, o); len(l) != 1 || l[0] != want {
		t.Fatalf("samples %v, want one %s", l, want)
	}

	// A 5h window that has not started has a made-up reset: left out.
	at = at.Add(2 * time.Minute)
	foreign(at, at.Add(5*time.Hour))
	if _, err := o.Read(context.Background(), at.Add(time.Second), true); err != nil {
		t.Fatal(err)
	}
	if l := sampleLines(t, o); len(l) != 2 || strings.Contains(l[1], "h5") || !strings.Contains(l[1], `"d7":32.9`) {
		t.Fatalf("idle window: %v", l)
	}
	if s.hits.Load() != 0 {
		t.Fatalf("%d requests, want none", s.hits.Load())
	}
}

func TestBackfillSkipsOwnReading(t *testing.T) {
	_, o, start := newLimited(t)
	for i := range 3 { // one live, two cached
		if _, err := o.Read(context.Background(), start.Add(time.Duration(i)*time.Minute), true); err != nil {
			t.Fatal(err)
		}
	}
	if l := sampleLines(t, o); len(l) != 1 {
		t.Fatalf("samples %v, want 1", l)
	}
	o.Samples = "" // recording off
	if r, err := o.Read(context.Background(), start.Add(2*time.Minute), true); err != nil || !r.Cached {
		t.Fatalf("no samples file: %+v %v", r, err)
	}
}
