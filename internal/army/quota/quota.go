// Package ledger is the shared quota ledger: (worker, key, bucket, limit) ->
// used, window, exhausted-until. Every script that calls a quota'd worker asks
// it first ("take"), so no job starts a request without allowance and no
// refused call is repeated after a restart. The file is JSON, guarded by an
// exclusive flock on <ledger>.lock and replaced atomically on every write.
package quota

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

// Entry is the state of one limit of one bucket of one key.
type Entry struct {
	Worker         string    `json:"worker"`
	Key            string    `json:"key"`
	Bucket         string    `json:"bucket"`
	Per            string    `json:"per"`
	Unit           string    `json:"unit"`
	Limit          int64     `json:"limit"`
	Used           int64     `json:"used"`
	WindowStart    time.Time `json:"window_start"`
	WindowEnd      time.Time `json:"window_end"`
	ExhaustedUntil time.Time `json:"exhausted_until,omitzero"` // set by a 429 / provider refusal
	Last           time.Time `json:"last,omitzero"`
	Note           string    `json:"note,omitempty"`
}

// State is the whole ledger file.
type State struct {
	Version int               `json:"version"`
	Entries map[string]*Entry `json:"entries"`
}

// Event is one line of the append-only event log (<ledger>-events.jsonl).
type Event struct {
	Time     time.Time `json:"time"`
	Op       string    `json:"op"` // take | deny | free | mark | reset
	Worker   string    `json:"worker"`
	Key      string    `json:"key"`
	Bucket   string    `json:"bucket"`
	Requests int64     `json:"requests,omitempty"`
	Tokens   int64     `json:"tokens,omitempty"`
	Until    time.Time `json:"until,omitzero"`
	Reason   string    `json:"reason,omitempty"`
}

// ID is the entry key: worker/key/bucket/per.unit.
func ID(worker, key, bucket string, l roster.Limit) string {
	return worker + "/" + key + "/" + bucket + "/" + l.Per + "." + l.Unit
}

// Decision is the answer to a take.
type Decision struct {
	OK     bool      `json:"ok"`
	Until  time.Time `json:"until,omitzero"`  // when room returns (deny)
	Never  bool      `json:"never,omitempty"` // the request can never pass this bucket (too big)
	Reason string    `json:"reason,omitempty"`
}

const eventsCap = 4 << 20 // rotate the event log at 4 MiB (one .1 kept)

// EventsPath is the event log next to the ledger.
func EventsPath(ledgerPath string) string {
	return strings.TrimSuffix(ledgerPath, filepath.Ext(ledgerPath)) + "-events.jsonl"
}

// Read loads the ledger without locking (for display). Missing file = empty.
func Read(path string) (*State, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &State{Version: 1, Entries: map[string]*Entry{}}, nil
	}
	if err != nil {
		return nil, err
	}
	st := &State{}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("ledger %s: %w", path, err)
	}
	if st.Entries == nil {
		st.Entries = map[string]*Entry{}
	}
	return st, nil
}

// Update runs fn on the ledger under an exclusive lock and writes the result
// atomically. Events returned by fn are appended to the event log.
func Update(path string, fn func(*State) ([]Event, error)) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	lf, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) //nolint:errcheck

	st, err := Read(path)
	if err != nil {
		return err
	}
	evs, err := fn(st)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return appendEvents(EventsPath(path), evs)
}

func appendEvents(path string, evs []Event) error {
	if len(evs) == 0 {
		return nil
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() > eventsCap {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, e := range evs {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	return nil
}

// entry returns the (rolled-over) entry for a limit, creating it if needed.
func (st *State) entry(w roster.Worker, key, bucket string, l roster.Limit, now time.Time, loc *time.Location) *Entry {
	id := ID(w.Name, key, bucket, l)
	e := st.Entries[id]
	s, end := l.Window(now, loc)
	if e == nil {
		e = &Entry{Worker: w.Name, Key: key, Bucket: bucket, Per: l.Per, Unit: l.Unit}
		st.Entries[id] = e
	}
	e.Limit = l.Value // the roster is the truth for limits
	if !now.Before(e.WindowEnd) || e.WindowStart.IsZero() {
		e.Used, e.WindowStart, e.WindowEnd = 0, s, end
	}
	if !e.ExhaustedUntil.IsZero() && !now.Before(e.ExhaustedUntil) {
		e.ExhaustedUntil = time.Time{}
	}
	return e
}

// Peek returns the current entry for a limit (rolled over, without saving).
func (st *State) Peek(w roster.Worker, key, bucket string, l roster.Limit, now time.Time, loc *time.Location) Entry {
	tmp := &State{Entries: map[string]*Entry{}}
	if e, ok := st.Entries[ID(w.Name, key, bucket, l)]; ok {
		c := *e
		tmp.Entries[ID(w.Name, key, bucket, l)] = &c
	}
	return *tmp.entry(w, key, bucket, l, now, loc)
}

func need(l roster.Limit, requests, tokens int64) int64 {
	if l.Unit == "tokens" {
		return tokens
	}
	return requests
}

// Check answers whether a request of (requests, tokens) fits now, without spending.
func (st *State) Check(w roster.Worker, key string, b roster.Bucket, requests, tokens int64, now time.Time, loc *time.Location) Decision {
	d := Decision{OK: true}
	for _, l := range limitsOf(b) {
		e := st.Peek(w, key, b.Name, l, now, loc)
		n := need(l, requests, tokens)
		switch {
		case l.Per == "minute" && n > l.Value:
			return Decision{Never: true, Reason: fmt.Sprintf("%s %s: one request of %d %s exceeds %s", w.Name, b.Name, n, l.Unit, l.Label())}
		case !e.ExhaustedUntil.IsZero() && now.Before(e.ExhaustedUntil):
			d.OK = false
			d.Until = later(d.Until, e.ExhaustedUntil)
			d.Reason = join(d.Reason, fmt.Sprintf("%s refused by provider until %s", l.Label(), e.ExhaustedUntil.In(loc).Format("01-02 15:04:05")))
		case e.Used+n > e.Limit:
			d.OK = false
			d.Until = later(d.Until, e.WindowEnd)
			d.Reason = join(d.Reason, fmt.Sprintf("%s full (%d/%d), resets %s", l.Label(), e.Used, e.Limit, e.WindowEnd.In(loc).Format("01-02 15:04:05")))
		}
	}
	return d
}

// Take spends (requests, tokens) on every limit of the bucket if all of them have room.
func (st *State) Take(w roster.Worker, key string, b roster.Bucket, requests, tokens int64, now time.Time, loc *time.Location) (Decision, Event) {
	ev := Event{Time: now, Worker: w.Name, Key: key, Bucket: b.Name, Requests: requests, Tokens: tokens}
	d := st.Check(w, key, b, requests, tokens, now, loc)
	if !d.OK {
		ev.Op, ev.Until, ev.Reason = "deny", d.Until, d.Reason
		return d, ev
	}
	for _, l := range limitsOf(b) {
		e := st.entry(w, key, b.Name, l, now, loc)
		e.Used += need(l, requests, tokens)
		e.Last = now
	}
	ev.Op = "take"
	return d, ev
}

// Free gives back what a failed call did not really spend.
func (st *State) Free(w roster.Worker, key string, b roster.Bucket, requests, tokens int64, now time.Time, loc *time.Location) Event {
	for _, l := range limitsOf(b) {
		e := st.entry(w, key, b.Name, l, now, loc)
		e.Used = max(0, e.Used-need(l, requests, tokens))
	}
	return Event{Time: now, Op: "free", Worker: w.Name, Key: key, Bucket: b.Name, Requests: requests, Tokens: tokens}
}

// Mark records a provider refusal (429): the bucket is closed until `until`.
// daily=true without an explicit until closes it to the end of its day window
// and marks the day limit as used up (the provider knows better than our count).
func (st *State) Mark(w roster.Worker, key string, b roster.Bucket, until time.Time, daily bool, reason string, now time.Time, loc *time.Location) Event {
	for _, l := range limitsOf(b) {
		e := st.entry(w, key, b.Name, l, now, loc)
		u := until
		if daily && l.Per == "day" {
			e.Used = e.Limit
			if u.IsZero() {
				u = e.WindowEnd
			}
		}
		if u.IsZero() {
			continue
		}
		e.ExhaustedUntil = later(e.ExhaustedUntil, u)
		e.Note = reason
	}
	return Event{Time: now, Op: "mark", Worker: w.Name, Key: key, Bucket: b.Name, Until: until, Reason: reason}
}

// Reset forgets every entry of a worker (or one key / bucket of it).
func (st *State) Reset(worker, key, bucket string, now time.Time) (int, Event) {
	n := 0
	for id, e := range st.Entries {
		if e.Worker == worker && (key == "" || e.Key == key) && (bucket == "" || e.Bucket == bucket) {
			delete(st.Entries, id)
			n++
		}
	}
	return n, Event{Time: now, Op: "reset", Worker: worker, Key: key, Bucket: bucket, Reason: fmt.Sprintf("%d entries", n)}
}

// Row is one line of the status view.
type Row struct {
	Worker    string    `json:"worker"`
	Key       string    `json:"key"`
	Bucket    string    `json:"bucket"`
	Limit     string    `json:"limit"`
	Used      int64     `json:"used"`
	Max       int64     `json:"max"`
	Remaining int64     `json:"remaining"`
	Pct       float64   `json:"pct"`
	Resets    time.Time `json:"resets"`
	Closed    time.Time `json:"closed_until,omitzero"`
	State     string    `json:"state"` // room | full | exhausted
	Src       string    `json:"src"`
	Imported  bool      `json:"imported,omitempty"`
}

// Rows lists every limit of every quota'd worker (filter by worker name if set).
func (st *State) Rows(r roster.Roster, only string, now time.Time, loc *time.Location) []Row {
	var out []Row
	for _, w := range r.Workers {
		if only != "" && w.Name != only {
			continue
		}
		for _, key := range w.Keys {
			for _, b := range w.Buckets {
				for _, l := range limitsOf(b) {
					e := st.Peek(w, key, b.Name, l, now, loc)
					row := Row{Worker: w.Name, Key: key, Bucket: b.Name, Limit: l.Label(), Used: e.Used, Max: e.Limit,
						Remaining: max(0, e.Limit-e.Used), Resets: e.WindowEnd, Src: l.Src, State: "room"}
					if l.Value == unknownCap {
						row.Limit, row.Max, row.Remaining = "no cap known", 0, -1
					}
					if row.Max > 0 {
						row.Pct = 100 * float64(e.Used) / float64(e.Limit)
					}
					if row.Max > 0 && e.Used >= e.Limit {
						row.State = "full"
					}
					if !e.ExhaustedUntil.IsZero() && now.Before(e.ExhaustedUntil) {
						row.State, row.Closed = "exhausted", e.ExhaustedUntil
					}
					out = append(out, row)
				}
			}
		}
	}
	return out
}

// Remaining is what a worker has left right now in requests, assuming each
// request carries reqTokens tokens; ok=false means no quota (unlimited).
func (st *State) Remaining(w roster.Worker, reqTokens int64, now time.Time, loc *time.Location) (today, perDay int64, limited bool) {
	for _, key := range w.Keys {
		for _, b := range w.Buckets {
			bt, bd, bl := int64(-1), int64(-1), false
			closed := false
			for _, l := range limitsOf(b) {
				e := st.Peek(w, key, b.Name, l, now, loc)
				if !e.ExhaustedUntil.IsZero() && now.Before(e.ExhaustedUntil) {
					closed = true
				}
				if l.Per == "minute" || l.Value == unknownCap {
					continue // a pace, or no known budget
				}
				div := int64(1)
				if l.Unit == "tokens" {
					div = max(1, reqTokens)
				}
				left, lim := max(0, e.Limit-e.Used)/div, e.Limit/div
				if l.Per == "month" { // spread a monthly allowance over the days left in it
					days := max(1, int64(e.WindowEnd.Sub(now).Hours()/24+0.999))
					left, lim = left/days, lim/30
					left = max(left, 0)
				}
				bt, bd, bl = minPos(bt, left), minPos(bd, lim), true
			}
			if closed {
				bt = 0
			}
			if bl {
				limited = true
				today += max(0, bt)
				perDay += max(0, bd)
			}
		}
	}
	return today, perDay, limited
}

// AtomicImport reads ATOMIC's gemini-ledger.json ({"IDX|model": unix_until})
// and closes the matching buckets until then (read-only: ATOMIC's file is not touched).
func (st *State) AtomicImport(path string, r roster.Roster, now time.Time, loc *time.Location) (int, error) {
	if path == "" {
		return 0, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var m map[string]float64
	if err := json.Unmarshal(b, &m); err != nil {
		return 0, fmt.Errorf("atomic ledger %s: %w", path, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	n := 0
	for _, k := range keys {
		idx, model, ok := strings.Cut(k, "|")
		if !ok {
			continue
		}
		until := time.Unix(int64(m[k]), 0)
		if !now.Before(until) {
			continue
		}
		for _, w := range r.Workers {
			bk, found := w.Bucket(model)
			if !found || !w.HasKey(idx) {
				continue
			}
			st.Mark(w, idx, bk, until, false, "imported from ATOMIC", now, loc)
			n++
		}
	}
	return n, nil
}

// unknownCap stands in for the limits of a bucket nobody has measured yet: it
// never fills up, but a provider refusal still closes it.
const unknownCap = int64(1) << 50

func limitsOf(b roster.Bucket) []roster.Limit {
	if len(b.Limits) > 0 {
		return b.Limits
	}
	return []roster.Limit{{Per: "day", Unit: "requests", Value: unknownCap, Src: "?"}}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func minPos(a, b int64) int64 {
	if a < 0 || b < a {
		return b
	}
	return a
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// ReadEvents loads the event log (missing file = none).
func ReadEvents(path string) ([]Event, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var ev Event
		if json.Unmarshal(sc.Bytes(), &ev) == nil {
			out = append(out, ev)
		}
	}
	return out, sc.Err()
}
