package source

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/calc"
)

// limitedServer answers with the fixture, or 429 while limit is set.
type limitedServer struct {
	hits  atomic.Int32
	limit atomic.Bool
	retry string
}

func newLimited(t *testing.T) (*limitedServer, *OAuthSource, time.Time) {
	t.Helper()
	s, body := &limitedServer{}, usageFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.hits.Add(1)
		if s.limit.Load() {
			if s.retry != "" {
				w.Header().Set("Retry-After", s.retry)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	r, err := ParseUsage(body, now)
	if err != nil {
		t.Fatal(err)
	}
	start := r.R5.Add(-4 * time.Hour) // both fixture windows run
	dir := t.TempDir()
	creds := writeCreds(t, `{"claudeAiOauth":{"accessToken":"tok-123","expiresAt":`+itoa(start.Add(24*time.Hour).UnixMilli())+`}}`)
	return s, &OAuthSource{Creds: creds, URL: srv.URL, Cache: filepath.Join(dir, "oauth.json"),
		Samples: filepath.Join(dir, "samples.jsonl"), TTL: 3 * time.Minute}, start
}

func TestRateLimitBackoff(t *testing.T) {
	s, o, start := newLimited(t)
	read := func(after time.Duration) (calc.Reading, error) {
		return o.Read(context.Background(), start.Add(after), true)
	}
	if _, err := read(0); err != nil {
		t.Fatal(err)
	}
	s.limit.Store(true)
	// 429 at 3 min: the last good reading stands in, with its own time.
	r, err := read(3 * time.Minute)
	if err != nil || !r.Cached || !r.At.Equal(start) || s.hits.Load() != 2 {
		t.Fatalf("hold: %+v %v hits %d", r, err, s.hits.Load())
	}
	if _, err := read(4 * time.Minute); err != nil || s.hits.Load() != 2 {
		t.Fatalf("backoff sent a request: %v hits %d", err, s.hits.Load())
	}
	// Second 429 at 5 min: too old to hold, and the wait doubles to 4 min.
	if _, err := read(5 * time.Minute); !errors.Is(err, ErrRateLimited) || s.hits.Load() != 3 {
		t.Fatalf("stale: %v hits %d", err, s.hits.Load())
	}
	if _, err := read(8 * time.Minute); !errors.Is(err, ErrRateLimited) || s.hits.Load() != 3 {
		t.Fatalf("doubled wait: %v hits %d", err, s.hits.Load())
	}
	s.limit.Store(false)
	if r, err := read(9 * time.Minute); err != nil || r.Cached || s.hits.Load() != 4 {
		t.Fatalf("recovery: %+v %v hits %d", r, err, s.hits.Load())
	}
	if _, err := os.Stat(o.backoffPath()); !os.IsNotExist(err) {
		t.Fatalf("backoff file left: %v", err)
	}
	if b, _ := os.ReadFile(o.Samples); bytes.Count(b, []byte("\n")) != 2 {
		t.Fatalf("samples (want the 2 real readings): %s", b)
	}
}

func TestRetryAfterHonored(t *testing.T) {
	s, o, start := newLimited(t)
	s.retry = "1500"
	s.limit.Store(true)
	for _, m := range []time.Duration{0, 10, 24} {
		if _, err := o.Read(context.Background(), start.Add(m*time.Minute), true); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("%d min: %v", m, err)
		}
	}
	if s.hits.Load() != 1 {
		t.Fatalf("hits %d (want 1 within Retry-After)", s.hits.Load())
	}
	_, _ = o.Read(context.Background(), start.Add(25*time.Minute), true)
	if s.hits.Load() != 2 {
		t.Fatalf("hits %d (want 2 after Retry-After)", s.hits.Load())
	}
	date := start.Add(90 * time.Second).UTC().Format(http.TimeFormat)
	if d := retryAfter(date, start); d < 89*time.Second || d > 90*time.Second {
		t.Fatalf("HTTP date: %v", d)
	}
}

func TestHoldEndsWithWindow(t *testing.T) {
	s, o, start := newLimited(t)
	end := start.Add(4 * time.Hour) // the 5h reset
	if _, err := o.Read(context.Background(), end.Add(-time.Minute), true); err != nil {
		t.Fatal(err)
	}
	s.limit.Store(true)
	if _, err := o.Read(context.Background(), end.Add(time.Second), true); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("a reading of the old window was served: %v", err)
	}
}

func TestOneRequestForSimultaneousReads(t *testing.T) {
	s, o, start := newLimited(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := o.Read(context.Background(), start, true); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if s.hits.Load() != 1 {
		t.Fatalf("hits %d (want 1)", s.hits.Load())
	}
}

func TestFallbackKeepsProbeCacheWhenLimited(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{{ErrRateLimited, false}, {ErrNoToken, true}} {
		var got bool
		f := &Fallback{
			Primary: Func{OAuth, func(context.Context, time.Time, bool) (calc.Reading, error) { return calc.Reading{}, c.err }},
			Secondary: Func{Probe, func(_ context.Context, _ time.Time, fresh bool) (calc.Reading, error) {
				got = fresh
				return calc.Reading{}, nil
			}},
		}
		if _, err := f.Read(context.Background(), now, true); err != nil || got != c.want {
			t.Errorf("%v: fresh=%v err=%v", c.err, got, err)
		}
	}
}
