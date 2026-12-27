package events

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// sameReset is how far apart two detections of one free reset may lie: a
// denser source or a pruned history moves the first sample that shows it.
const sameReset = 3 * time.Hour

// Record is a stored event. Notified marks a delivered (or seeded) one.
type Record struct {
	Event
	Notified bool `json:"notified"`
}

// Store is the persistent event log. Seeded is false until its first save.
type Store struct {
	Records []Record
	Seeded  bool
}

// LoadStore reads the JSONL log at path; a missing file is an unseeded store.
func LoadStore(path string) (Store, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Store{}, nil
	}
	if err != nil {
		return Store{}, err
	}
	defer f.Close()
	st := Store{Seeded: true}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Kind != "" {
			st.Records = append(st.Records, r)
		}
	}
	return st, sc.Err()
}

// Merge adds what the detector found and the log does not know yet. Free
// resets match on window and time (Detect re-dates them slightly as history
// moves); a ratio change is new only when the confirmed current regime differs
// from the last logged one. The first merge seeds silently.
func (s *Store) Merge(found []Event, cur Regime, confirmed bool, c Config) {
	c = c.fill()
	for _, e := range found {
		if e.Kind == FreeReset && !s.has(e) {
			s.Records = append(s.Records, Record{Event: e, Notified: !s.Seeded})
		}
	}
	if confirmed {
		last := c.Base
		for _, r := range s.Records {
			if r.Kind == LimitsChanged {
				last = r.R
			}
		}
		if f := cur.R / last; f > c.Band || f < 1/c.Band {
			at := cur.At
			for _, e := range found {
				if at.IsZero() && e.Kind == LimitsChanged {
					at = e.At
				}
			}
			s.Records = append(s.Records, Record{Notified: !s.Seeded, Event: Event{Kind: LimitsChanged, At: at,
				R: round3(cur.R), Base: c.Base, Factor: round3(cur.R / c.Base)}})
		}
	}
	s.Seeded = true
}

func (s *Store) has(e Event) bool {
	for _, r := range s.Records {
		if r.Kind == e.Kind && r.Window == e.Window && absDur(r.At.Sub(e.At)) <= sameReset {
			return true
		}
	}
	return false
}

// Pending are the indexes of records not delivered yet.
func (s *Store) Pending() []int {
	var out []int
	for i, r := range s.Records {
		if !r.Notified {
			out = append(out, i)
		}
	}
	return out
}

// Save writes the log atomically.
func (s *Store) Save(path string) error {
	var b []byte
	for _, r := range s.Records {
		l, err := json.Marshal(r)
		if err != nil {
			return err
		}
		b = append(append(b, l...), '\n')
	}
	return writeFile(path, b)
}

// Measured is the ratio in force, published for other programs (autopilot).
type Measured struct {
	R         float64   `json:"r"`
	Confirmed bool      `json:"confirmed"` // the latest chunks measured it
	Since     time.Time `json:"since,omitzero"`
	Updated   time.Time `json:"updated"`
}

// SaveMeasured writes m to path atomically.
func SaveMeasured(path string, m Measured) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeFile(path, append(b, '\n'))
}

// LoadMeasured reads path; ok is false when it is missing, unconfirmed, out of
// range or older than maxAge.
func LoadMeasured(path string, now time.Time, maxAge time.Duration) (Measured, bool) {
	var m Measured
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &m) != nil {
		return m, false
	}
	age := now.Sub(m.Updated)
	return m, m.Confirmed && m.R >= 0.02 && m.R <= 1 && age >= -time.Minute && age <= maxAge
}

// RatioOr returns the measured ratio when set is only the built-in default def.
func RatioOr(path string, now time.Time, set, def float64) float64 {
	if set != def {
		return set
	}
	if m, ok := LoadMeasured(path, now, MeasuredAge); ok {
		return m.R
	}
	return set
}

// MeasuredAge is how long a published ratio may be used.
const MeasuredAge = 24 * time.Hour

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".events-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
