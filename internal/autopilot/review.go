package autopilot

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ReviewRecord is the state-dir record of the newest daily review ("review.json").
type ReviewRecord struct {
	At      time.Time `json:"at"`
	Summary string    `json:"summary"` // one line
}

const defaultLookback = 24 * time.Hour

// LastReview reads the record; ok=false when no review has run yet (or the file is unreadable).
func (s State) LastReview() (r ReviewRecord, ok bool) {
	if json.Unmarshal([]byte(s.Get("review.json")), &r) != nil || r.At.IsZero() {
		return ReviewRecord{}, false
	}
	return r, true
}

// lookbackSince is how far back a review at now must look: back to the previous
// review, or 24h when there is none.
func lookbackSince(last ReviewRecord, ok bool, now time.Time) time.Duration {
	if !ok || !last.At.Before(now) {
		return defaultLookback
	}
	return now.Sub(last.At)
}

// lookbackText renders a lookback for the prompt: "24h" or, past two days, "3d 4h".
func lookbackText(d time.Duration) string {
	h := int(d.Round(time.Hour) / time.Hour)
	if h < 1 {
		h = 1
	}
	if h > 48 {
		return fmt.Sprintf("%dd %dh", h/24, h%24)
	}
	return fmt.Sprintf("%dh", h)
}

// RecordReview stores the run's start and a one-line summary, and returns the lookback for its prompt.
func (e *Engine) recordReview(now time.Time, summary string) string {
	last, ok := e.St.LastReview()
	look := lookbackText(lookbackSince(last, ok, now))
	rec := ReviewRecord{At: now, Summary: strings.Join(strings.Fields(summary+" (lookback "+look+")"), " ")}
	if b, err := json.Marshal(rec); err == nil {
		_ = e.St.Put("review.json", string(b))
	}
	return look
}
