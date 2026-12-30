// Package roster describes the AI workers: their quota buckets, limits,
// windows, speed and measured quality. The built-in roster (default.toml) is
// compute/ARMY.md turned into data; a user overlay replaces workers by name.
package roster

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

//go:embed default.toml
var defaultTOML string

// Default returns the built-in roster source.
func DefaultTOML() string { return defaultTOML }

// Limit is one quota of a bucket, e.g. 20 requests per day or 16,000 tokens per minute.
type Limit struct {
	Per   string `toml:"per" json:"per"`     // minute | day | month
	Unit  string `toml:"unit" json:"unit"`   // requests | tokens
	Value int64  `toml:"value" json:"value"` // > 0
	Reset string `toml:"reset" json:"reset"` // day: "HH:MM" (config zone) or "HH:MM UTC"; month: day of month; minute: ignored
	Src   string `toml:"src" json:"src"`     // M | 429 | DOC | C | ? (ARMY.md source tags)
}

// Bucket is what a provider actually counts: several model names may spend one bucket.
type Bucket struct {
	Name   string   `toml:"name" json:"name"`
	Models []string `toml:"models" json:"models"`
	Limits []Limit  `toml:"limits" json:"limits"`
}

// Worker is one AI worker: a local model, an API, a guest web chat or an agent CLI.
type Worker struct {
	Name          string   `toml:"name" json:"name"`
	Title         string   `toml:"title" json:"title"`
	Covers        []string `toml:"covers" json:"covers,omitempty"` // live resources this worker stands for: "ollama:TAG", "router:NAME", "wrapi:DRIVER"
	Kind          string   `toml:"kind" json:"kind"`               // local | api | guest | cli
	Tier          string   `toml:"tier" json:"tier"`               // strong | mass | short | skip
	Keys          []string `toml:"keys" json:"keys"`               // independent keys/accounts; each has its own buckets
	Buckets       []Bucket `toml:"buckets" json:"buckets"`
	LimitsUnknown bool     `toml:"limits_unknown" json:"limits_unknown"` // no cap seen yet: do not plan on it alone
	Window        int      `toml:"window" json:"window"`                 // input tokens one request may carry
	Output        int      `toml:"output" json:"output"`                 // output tokens per request
	MaxChars      int      `toml:"max_chars" json:"max_chars"`           // per-message character cap (0 = none)
	Latency       float64  `toml:"latency" json:"latency"`               // seconds per request of RefTokens
	RefTokens     int      `toml:"ref_tokens" json:"ref_tokens"`         // request size the latency was measured at
	Parallel      int      `toml:"parallel" json:"parallel"`             // concurrent requests per key
	Quality       float64  `toml:"quality" json:"quality"`               // pass rate 0-1 on L1-like checks (0 = unknown)
	QualityN      int      `toml:"quality_n" json:"quality_n"`           // sample size of Quality
	Private       bool     `toml:"private" json:"private"`               // nothing leaves the machine
	Cost          string   `toml:"cost" json:"cost"`                     // free | trial | paid
	Status        string   `toml:"status" json:"status"`                 // ok | locked | broken | flaky | signin | untested
	Until         string   `toml:"until" json:"until"`                   // locked until "2006-01-02 15:04"
	Use           string   `toml:"use" json:"use"`                       // one line: what it is for
	Notes         string   `toml:"notes" json:"notes"`                   // markdown
	Disabled      bool     `toml:"disabled" json:"disabled"`             // overlay: drop a built-in worker
}

// Roster is the whole list.
type Roster struct {
	Workers []Worker `toml:"worker" json:"workers"`
}

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	kinds    = set("local", "api", "guest", "cli")
	tiers    = set("strong", "mass", "short", "skip")
	statuses = set("ok", "locked", "broken", "flaky", "signin", "untested")
	pers     = set("minute", "day", "month")
	units    = set("requests", "tokens")
	srcs     = set("M", "429", "DOC", "C", "?")
	hhmmRe   = regexp.MustCompile(`^([01]?[0-9]|2[0-3]):([0-5][0-9])( UTC)?$`)
)

func set(v ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range v {
		m[s] = true
	}
	return m
}

// Parse decodes and validates one roster document (unknown keys are errors).
func Parse(src, name string) (Roster, error) {
	var r Roster
	md, err := toml.Decode(src, &r)
	if err != nil {
		return r, fmt.Errorf("%s: %w", name, err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		var keys []string
		for _, k := range und {
			keys = append(keys, k.String())
		}
		return r, fmt.Errorf("%s: unknown keys: %s", name, strings.Join(keys, ", "))
	}
	for i := range r.Workers {
		r.Workers[i].fill()
	}
	return r, nil
}

// Load returns the built-in roster with the overlay at path merged over it
// (a missing overlay is fine). Overlay workers replace built-in ones of the
// same name; `disabled = true` removes one.
func Load(path string) (Roster, error) { return LoadWith(path, "") }

// LoadWith is Load plus the workers discovered on this machine (the cache file
// written by `army roster --sync`, "" = none). They rank below everything else:
// one whose resource a built-in or overlay worker covers is left out.
func LoadWith(path, discovered string) (Roster, error) {
	base, err := Parse(defaultTOML, "built-in roster")
	if err != nil {
		return base, err
	}
	var over Roster
	if path != "" {
		b, err := os.ReadFile(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return base, err
		default:
			if over, err = Parse(string(b), path); err != nil {
				return base, err
			}
		}
	}
	known := Roster{Workers: append(append([]Worker(nil), base.Workers...), over.Workers...)}
	for _, w := range readDiscovered(discovered).Workers {
		if _, dup := base.Find(w.Name); !dup && !known.coversAny(w.Covers) {
			base.Workers = append(base.Workers, w)
		}
	}
	base = Merge(base, over)
	return base, base.Validate()
}

// readDiscovered reads the cache. It can be rebuilt at any time, so a missing
// or damaged one counts as empty instead of blocking `army take`.
func readDiscovered(path string) Roster {
	var r Roster
	if path == "" {
		return r
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &r) != nil {
		return Roster{}
	}
	for i := range r.Workers {
		r.Workers[i].fill()
	}
	if r.Validate() != nil {
		return Roster{}
	}
	return r
}

// Covering returns the worker that stands for a live resource: "ollama:TAG",
// "router:NAME" or "wrapi:DRIVER". A router provider or WRAPI driver is also
// covered by a worker of the same name.
func (r Roster) Covering(resource string) (Worker, bool) {
	for _, w := range r.Workers {
		for _, c := range w.Covers {
			if c == resource {
				return w, true
			}
		}
	}
	if via, name, _ := strings.Cut(resource, ":"); via == "router" || via == "wrapi" {
		return r.Find(name)
	}
	return Worker{}, false
}

func (r Roster) coversAny(resources []string) bool {
	for _, c := range resources {
		if _, ok := r.Covering(c); ok {
			return true
		}
	}
	return false
}

// Merge applies over on top of base (replace by name, drop disabled, append new).
// A replacement without `covers` keeps the list of the worker it replaces.
func Merge(base, over Roster) Roster {
	idx := map[string]int{}
	for i, w := range base.Workers {
		idx[w.Name] = i
	}
	out := Roster{Workers: append([]Worker(nil), base.Workers...)}
	for _, w := range over.Workers {
		if i, ok := idx[w.Name]; ok {
			if w.Covers == nil {
				w.Covers = out.Workers[i].Covers
			}
			out.Workers[i] = w
		} else {
			idx[w.Name] = len(out.Workers)
			out.Workers = append(out.Workers, w)
		}
	}
	kept := out.Workers[:0]
	for _, w := range out.Workers {
		if !w.Disabled {
			kept = append(kept, w)
		}
	}
	out.Workers = kept
	return out
}

func (w *Worker) fill() {
	if len(w.Keys) == 0 {
		w.Keys = []string{"-"}
	}
	if w.Parallel == 0 {
		w.Parallel = 1
	}
	if w.Status == "" {
		w.Status = "ok"
	}
	if w.Cost == "" {
		w.Cost = "free"
	}
	if w.Tier == "" {
		w.Tier = "mass"
	}
	if w.Title == "" {
		w.Title = w.Name
	}
	for i := range w.Buckets {
		for j := range w.Buckets[i].Limits {
			if w.Buckets[i].Limits[j].Src == "" {
				w.Buckets[i].Limits[j].Src = "?"
			}
		}
	}
}

// Validate checks names, enums and numbers.
func (r Roster) Validate() error {
	var errs []string
	seen := map[string]bool{}
	for _, w := range r.Workers {
		bad := func(f string, a ...any) { errs = append(errs, w.Name+": "+fmt.Sprintf(f, a...)) }
		if !nameRe.MatchString(w.Name) {
			bad("bad name (want [a-z0-9._-])")
		}
		if seen[w.Name] {
			bad("duplicate worker")
		}
		seen[w.Name] = true
		if !kinds[w.Kind] {
			bad("kind %q: want local|api|guest|cli", w.Kind)
		}
		if !tiers[w.Tier] {
			bad("tier %q: want strong|mass|short|skip", w.Tier)
		}
		if !statuses[w.Status] {
			bad("status %q: want ok|locked|broken|flaky|signin|untested", w.Status)
		}
		if w.Status == "locked" && w.Until != "" {
			if _, err := ParseUntil(w.Until, time.UTC); err != nil {
				bad("until %q: want \"2006-01-02 15:04\"", w.Until)
			}
		}
		if w.Window < 0 || w.Output < 0 || w.MaxChars < 0 || w.Latency < 0 || w.Parallel < 1 {
			bad("negative window/output/max_chars/latency or parallel < 1")
		}
		if w.Quality < 0 || w.Quality > 1 {
			bad("quality %.2f: want 0-1", w.Quality)
		}
		keys := map[string]bool{}
		for _, k := range w.Keys {
			if keys[k] || strings.ContainsAny(k, "/| ") {
				bad("key %q duplicate or contains '/', '|' or space", k)
			}
			keys[k] = true
		}
		bnames := map[string]bool{}
		models := map[string]string{}
		for _, b := range w.Buckets {
			if b.Name == "" || bnames[b.Name] || strings.ContainsAny(b.Name, "/| ") {
				bad("bucket %q empty, duplicate or contains '/', '|' or space", b.Name)
			}
			bnames[b.Name] = true
			for _, m := range b.Models {
				if o, ok := models[m]; ok {
					bad("model %q in buckets %s and %s", m, o, b.Name)
				}
				models[m] = b.Name
			}
			for _, l := range b.Limits {
				if !pers[l.Per] || !units[l.Unit] || l.Value <= 0 || !srcs[l.Src] {
					bad("bucket %s: limit %+v: per minute|day|month, unit requests|tokens, value > 0, src M|429|DOC|C|?", b.Name, l)
				}
				if l.Per == "day" && l.Reset != "" && !hhmmRe.MatchString(l.Reset) {
					bad("bucket %s: day reset %q: want \"HH:MM\" or \"HH:MM UTC\"", b.Name, l.Reset)
				}
				if l.Per == "month" && l.Reset != "" {
					if d, err := strconv.Atoi(l.Reset); err != nil || d < 1 || d > 28 {
						bad("bucket %s: month reset %q: want a day 1-28", b.Name, l.Reset)
					}
				}
			}
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return errors.New("roster: " + strings.Join(errs, "; "))
	}
	return nil
}

// Find returns the worker by name.
func (r Roster) Find(name string) (Worker, bool) {
	for _, w := range r.Workers {
		if w.Name == name {
			return w, true
		}
	}
	return Worker{}, false
}

// Names lists worker names in roster order.
func (r Roster) Names() []string {
	var out []string
	for _, w := range r.Workers {
		out = append(out, w.Name)
	}
	return out
}

// Bucket finds a bucket by its name or by any model name that spends it.
func (w Worker) Bucket(nameOrModel string) (Bucket, bool) {
	for _, b := range w.Buckets {
		if b.Name == nameOrModel {
			return b, true
		}
		for _, m := range b.Models {
			if m == nameOrModel {
				return b, true
			}
		}
	}
	return Bucket{}, false
}

// HasKey reports whether key belongs to the worker.
func (w Worker) HasKey(key string) bool {
	for _, k := range w.Keys {
		if k == key {
			return true
		}
	}
	return false
}

// Unlimited means no quota was found (wall-clock is the scarce unit).
func (w Worker) Unlimited() bool {
	for _, b := range w.Buckets {
		if len(b.Limits) > 0 {
			return false
		}
	}
	return true
}

// Usable reports whether the worker may get work at now, and why not.
func (w Worker) Usable(now time.Time, loc *time.Location) (bool, string) {
	switch w.Status {
	case "ok", "flaky":
		return true, ""
	case "locked":
		if w.Until != "" {
			if t, err := ParseUntil(w.Until, loc); err == nil && !now.Before(t) {
				return true, ""
			}
			return false, "locked until " + w.Until
		}
		return false, "locked"
	}
	return false, w.Status
}

// ParseUntil reads "2006-01-02 15:04" in loc (or RFC 3339).
func ParseUntil(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.ParseInLocation("2006-01-02 15:04", s, loc)
}

// Window returns the quota window containing now: [start, end).
// day: from the last reset time ("HH:MM", default 00:00) in loc, or UTC with " UTC";
// month: from the reset day of month (default 1) 00:00; minute: the current clock minute.
func (l Limit) Window(now time.Time, loc *time.Location) (time.Time, time.Time) {
	switch l.Per {
	case "minute":
		s := now.Truncate(time.Minute)
		return s, s.Add(time.Minute)
	case "month":
		day := 1
		if d, err := strconv.Atoi(l.Reset); err == nil && d >= 1 && d <= 28 {
			day = d
		}
		t := now.In(loc)
		s := time.Date(t.Year(), t.Month(), day, 0, 0, 0, 0, loc)
		if s.After(t) {
			s = s.AddDate(0, -1, 0)
		}
		return s, s.AddDate(0, 1, 0)
	default: // day
		h, m, z := 0, 0, loc
		if mm := hhmmRe.FindStringSubmatch(l.Reset); mm != nil {
			h, _ = strconv.Atoi(mm[1])
			m, _ = strconv.Atoi(mm[2])
			if mm[3] != "" {
				z = time.UTC
			}
		}
		t := now.In(z)
		s := time.Date(t.Year(), t.Month(), t.Day(), h, m, 0, 0, z)
		if s.After(t) {
			s = s.AddDate(0, 0, -1)
		}
		return s, s.AddDate(0, 0, 1)
	}
}

// Label is a short human form, e.g. "20 req/day" or "16K tok/min".
func (l Limit) Label() string {
	u := "req"
	if l.Unit == "tokens" {
		u = "tok"
	}
	return Short(l.Value) + " " + u + "/" + l.Per
}

// Short formats 16000 as 16K, 32768 as 32.8K and 1000000 as 1M.
func Short(v int64) string {
	f := func(x float64, unit string) string {
		t := strconv.FormatFloat(x, 'f', 1, 64)
		if x >= 100 {
			t = strconv.FormatFloat(x, 'f', 0, 64)
		}
		return strings.TrimSuffix(t, ".0") + unit
	}
	switch a := math.Abs(float64(v)); {
	case a >= 1e9:
		return f(float64(v)/1e9, "G")
	case a >= 1e6:
		return f(float64(v)/1e6, "M")
	case a >= 1e3:
		return f(float64(v)/1e3, "K")
	}
	return strconv.FormatInt(v, 10)
}
