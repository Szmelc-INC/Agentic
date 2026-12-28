package source

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/calc"
)

// The usage endpoint allows about 30 reads per clock hour (measured
// 2026-12-27: 30 answers by 12:29, then only 429s until 13:00).
const (
	// MinGap is the least time between two endpoint requests, even with
	// fresh: about 20 per hour. Just under 3 min, so that a job running every
	// minute reads on each third run despite timer jitter.
	MinGap = 170 * time.Second
	// HoldGood is how old the last good reading may be to stand in for a
	// rate-limited one.
	HoldGood = 5 * time.Minute

	backoffFirst = 2 * time.Minute  // after the first 429 without Retry-After, then doubled
	backoffMax   = 16 * time.Minute // cap of the doubling
	retryMax     = time.Hour        // cap of a Retry-After
)

// ErrRateLimited means the usage endpoint answered 429, now or recently.
var ErrRateLimited = errors.New("usage endpoint: rate limited (HTTP 429)")

// backoff is the state after a 429, kept in a file next to the cache so that
// every process honors it.
type backoff struct {
	Until int64 `json:"until"`                   // unix: no request before this
	N     int   `json:"n"`                       // 429s in a row
	At    int64 `json:"at"`                      // unix: the last 429
	Retry int64 `json:"retry_after_s,omitempty"` // what the endpoint asked for
}

func (o *OAuthSource) backoffPath() string {
	return strings.TrimSuffix(o.Cache, ".json") + "-backoff.json"
}

// loadBackoff returns the state and whether requests are still held at now.
// An end further away than any we write (clock moved) does not count.
func (o *OAuthSource) loadBackoff(now time.Time) (backoff, bool) {
	var b backoff
	if o.Cache == "" {
		return b, false
	}
	raw, err := os.ReadFile(o.backoffPath())
	if err != nil || json.Unmarshal(raw, &b) != nil {
		return backoff{}, false
	}
	left := time.Unix(b.Until, 0).Sub(now)
	return b, left > 0 && left <= retryMax+time.Minute
}

// limited records a 429 and returns when the next request may go out.
func (o *OAuthSource) limited(h http.Header, now time.Time) time.Time {
	b, _ := o.loadBackoff(now)
	b.N++
	wait := backoffFirst
	for i := 1; i < b.N && wait < backoffMax; i++ {
		wait *= 2
	}
	b.Retry = 0
	if d := retryAfter(h.Get("Retry-After"), now); d > 0 {
		b.Retry = int64(d / time.Second)
		wait = min(max(d, time.Minute), retryMax)
	}
	until := now.Add(wait)
	b.At, b.Until = now.Unix(), until.Unix()
	if o.Cache != "" {
		if raw, err := json.Marshal(b); err == nil {
			_ = writeAtomic(o.backoffPath(), raw)
		}
	}
	return until
}

// retryAfter parses the header: seconds or an HTTP date. 0 = absent or unusable.
func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if s, err := strconv.Atoi(v); err == nil {
		return time.Duration(min(max(s, 0), 24*3600)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}

// recent returns the cached reading when it is younger than ttl and both of
// its windows still run.
func (o *OAuthSource) recent(ttl time.Duration, now time.Time) (calc.Reading, bool) {
	if o.Cache == "" || ttl <= 0 {
		return calc.Reading{}, false
	}
	r, ok := readCache(o.Cache, ttl, now, OAuthSrc)
	return r, ok && r.R5.After(now) && r.R7.After(now)
}

// lock serializes requests between processes; call the result to release.
// Without a lock the reading still works.
func (o *OAuthSource) lock() func() {
	if o.Cache == "" {
		return func() {}
	}
	return Lock(o.Cache + ".lock")
}

// Lock waits for the exclusive lock file path and returns its release. Without
// a usable file it does not lock.
func Lock(path string) func() {
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return func() {}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}
	}
	_ = lockFile(f)
	return func() { f.Close() }
}
