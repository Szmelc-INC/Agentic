// Package events detects usage-limit events in a series of usage samples:
// free (early) window resets and changes of the 5h:7d limit ratio (promos).
//
// Detect is pure and deterministic over the whole history: callers re-run it
// on every tick and dedupe by Event.Key (history is append-only).
//
// Known blind spot: the ratio r = Δu7/Δu5 only sees a change in the
// *relative* size of the two windows. A promo that scales both limits by the
// same factor leaves r unchanged; that needs a tokens-per-pp signal or an
// announcement source.
package events

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/snap"
)

// Sample is one usage reading. U5/U7 are 0..1. A zero R5/R7 means the reset
// time is unknown (never fabricate now+length here); such samples are ignored.
type Sample struct {
	At     time.Time
	U5, U7 float64
	R5, R7 time.Time
	Src    string // reporting session; a statusline session repeats its last reading until it calls the API again
}

// FromSnapshots converts statusline/oauth snapshots (percent, epoch seconds).
func FromSnapshots(in []snap.Snapshot) []Sample {
	out := make([]Sample, 0, len(in))
	for _, s := range in {
		x := Sample{At: time.Unix(s.TS, 0), Src: s.Session}
		if s.HasH5() {
			x.U5, x.R5 = *s.H5/100, time.Unix(*s.H5Reset, 0)
		}
		if s.HasD7() {
			x.U7, x.R7 = *s.D7/100, time.Unix(*s.D7Reset, 0)
		}
		out = append(out, x)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// Kind of an event.
const (
	FreeReset     = "free_reset"
	LimitsChanged = "limits_changed"
)

// Event is one detection. Window is "5h" or "7d" for free resets.
type Event struct {
	Kind     string    `json:"kind"`
	Window   string    `json:"window,omitempty"`
	At       time.Time `json:"at"`
	Gained   float64   `json:"gained,omitempty"`   // free_reset: allowance returned (0..1)
	OldReset time.Time `json:"old_reset,omitzero"` // free_reset: the reset that was still ahead
	NewReset time.Time `json:"new_reset,omitzero"` // free_reset: reset after the event
	Factor   float64   `json:"factor,omitempty"`   // limits_changed: r / base
	R        float64   `json:"r,omitempty"`        // limits_changed: new Δu7/Δu5
	Base     float64   `json:"base,omitempty"`     // limits_changed: baseline r
}

// Key identifies an event across re-runs (for notify dedupe).
func (e Event) Key() string { return fmt.Sprintf("%s|%s|%d", e.Kind, e.Window, e.At.Unix()) }

// String is a one-line human summary (numbers only, safe for public mirrors).
func (e Event) String() string {
	at := e.At.Local().Format("01-02 15:04")
	switch e.Kind {
	case FreeReset:
		return fmt.Sprintf("%s free %s reset: +%.0f pp, reset %s → %s", at, e.Window, e.Gained*100,
			e.OldReset.Local().Format("01-02 15:04"), e.NewReset.Local().Format("01-02 15:04"))
	case LimitsChanged:
		return fmt.Sprintf("%s limits changed: r=%.3f (base %.3f, ×%.2f)", at, e.R, e.Base, e.Factor)
	}
	return at + " " + e.Kind
}

// Config tunes the detector. Zero fields take Defaults.
type Config struct {
	Drop     float64       // free reset: u drop that counts (0..1)
	Lead     time.Duration // free reset: the old reset must still be this far ahead
	Tol5     time.Duration // 5h resets_at jitter tolerance
	Tol7     time.Duration // 7d resets_at jitter tolerance
	Confirm  int           // samples (incl. the first) that must agree on a reset
	Base     float64       // baseline r = Δu7/Δu5 (measured 2026-12: ~0.125)
	ChunkD5  float64       // ratio chunk closes after this much Δu5 ...
	ChunkD7  float64       // ... and this much Δu7 (integer pct quantization)
	ChunkMax time.Duration // a chunk spanning longer is dropped (sparse data)
	Band     float64       // factor outside [1/Band, Band] of the regime = off-regime
	Dwell    int           // consecutive agreeing off-regime chunks before a change
}

// Defaults are the tuned detector constants.
func Defaults() Config {
	return Config{Drop: 0.05, Lead: time.Hour, Tol5: 15 * time.Minute, Tol7: time.Hour, Confirm: 2,
		Base: 0.125, ChunkD5: 0.40, ChunkD7: 0.04, ChunkMax: 48 * time.Hour, Band: 1.5, Dwell: 2}
}

func (c Config) fill() Config {
	d := Defaults()
	if c.Drop <= 0 {
		c.Drop = d.Drop
	}
	if c.Lead <= 0 {
		c.Lead = d.Lead
	}
	if c.Tol5 <= 0 {
		c.Tol5 = d.Tol5
	}
	if c.Tol7 <= 0 {
		c.Tol7 = d.Tol7
	}
	if c.Confirm <= 0 {
		c.Confirm = d.Confirm
	}
	if c.Base <= 0 {
		c.Base = d.Base
	}
	if c.ChunkD5 <= 0 {
		c.ChunkD5 = d.ChunkD5
	}
	if c.ChunkD7 <= 0 {
		c.ChunkD7 = d.ChunkD7
	}
	if c.ChunkMax <= 0 {
		c.ChunkMax = d.ChunkMax
	}
	if c.Band <= 1 {
		c.Band = d.Band
	}
	if c.Dwell <= 0 {
		c.Dwell = d.Dwell
	}
	return c
}

// Detect returns every event in samples (sorted by At), oldest first.
func Detect(samples []Sample, c Config) []Event {
	c = c.fill()
	ev := resets(samples, "5h", c)
	ev = append(ev, resets(samples, "7d", c)...)
	_, ch := Regimes(samples, c)
	ev = append(ev, ch...)
	sort.SliceStable(ev, func(i, j int) bool { return ev[i].At.Before(ev[j].At) })
	return ev
}

type win struct {
	u float64
	r time.Time
}

func pick(s Sample, w string) win {
	if w == "5h" {
		return win{s.U5, s.R5}
	}
	return win{s.U7, s.R7}
}

func near(a, b time.Time, tol time.Duration) bool { return absDur(a.Sub(b)) <= tol }

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// resets finds early resets of one window. Statusline sessions repeat stale
// readings, so a drop or a moved resets_at counts only when the reporting
// source itself saw the old state (per-source change = fresh API response)
// and Confirm samples of that source agree. The old reset must still be Lead
// ahead. Samples whose reset already passed are stale and ignored.
func resets(samples []Sample, w string, c Config) []Event {
	tol := c.Tol5
	if w == "7d" {
		tol = c.Tol7
	}
	valid := func(s Sample) bool { x := pick(s, w); return !x.r.IsZero() && !x.r.Before(s.At) }
	var out []Event
	var cur win
	have := false
	last := map[string]win{}
	for i := 0; i < len(samples); i++ {
		s := samples[i]
		if !valid(s) {
			continue
		}
		x := pick(s, w)
		prev, seen := last[s.Src]
		last[s.Src] = x
		if !have || !s.At.Before(cur.r.Add(-tol)) { // first sample or scheduled reset passed
			cur, have = x, true
			continue
		}
		if !seen {
			continue
		}
		moved := !near(x.r, cur.r, tol) && !near(x.r, prev.r, tol)
		dropped := near(x.r, prev.r, tol) && x.u <= prev.u-c.Drop && x.u <= cur.u-c.Drop
		if !moved && !dropped {
			if near(x.r, cur.r, tol) {
				cur.u = math.Max(cur.u, x.u)
			}
			continue
		}
		if cur.r.Sub(s.At) < c.Lead { // too close to the scheduled reset to tell
			cur = x
			continue
		}
		agree := 1
		for j := i + 1; j < len(samples) && agree < c.Confirm; j++ {
			if samples[j].Src != s.Src || !valid(samples[j]) {
				continue
			}
			y := pick(samples[j], w)
			if !near(y.r, x.r, tol) || y.u > x.u+c.Drop/2 {
				break
			}
			agree++
		}
		if agree < c.Confirm {
			continue // outlier: keep cur
		}
		out = append(out, Event{Kind: FreeReset, Window: w, At: s.At, Gained: math.Max(0, cur.u-x.u),
			OldReset: cur.r, NewReset: x.r})
		cur = x
	}
	return out
}

// Chunk is a pooled ratio estimate over a stretch of samples.
type Chunk struct {
	Start, End time.Time
	D5, D7     float64
}

// R is Δu7/Δu5 of the chunk.
func (k Chunk) R() float64 { return k.D7 / k.D5 }

// staleAfterReset is how long after a free 7d reset a jump back towards the old
// level is taken for an idle session repeating its last reading.
const staleAfterReset = 5 * time.Hour

// Chunks pools usage growth into estimates of r. Growth is measured against a
// per-window high-water mark (lagging samples never count twice); a step that
// crosses either window's reset counts for neither. A free 7d reset can keep
// its resets_at, so the marks restart there and the open chunk is dropped.
func Chunks(samples []Sample, c Config) []Chunk {
	c = c.fill()
	free := resets(samples, "7d", c)
	var lastFree Event
	var out []Chunk
	var cur Chunk
	var hw5, hw7 float64
	var r5, r7 time.Time
	have := false
	for _, s := range samples {
		if len(free) > 0 && !s.At.Before(free[0].At) {
			lastFree, free = free[0], free[1:]
			have, cur = false, Chunk{}
		}
		if s.R5.IsZero() || s.R7.IsZero() || s.R5.Before(s.At) || s.R7.Before(s.At) {
			continue
		}
		if have && s.At.Sub(lastFree.At) < staleAfterReset && s.U7-hw7 > lastFree.Gained/2 {
			continue
		}
		if !have || !near(s.R5, r5, c.Tol5) || !near(s.R7, r7, c.Tol7) {
			if have && near(s.R7, r7, c.Tol7) {
				hw7 = math.Max(hw7, s.U7)
			} else {
				hw7 = s.U7
			}
			hw5, r5, r7, have = s.U5, s.R5, s.R7, true
			continue
		}
		d5, d7 := math.Max(0, s.U5-hw5), math.Max(0, s.U7-hw7)
		hw5, hw7 = math.Max(hw5, s.U5), math.Max(hw7, s.U7)
		if d5 == 0 && d7 == 0 {
			continue
		}
		if cur.D5 == 0 && cur.D7 == 0 {
			cur.Start = s.At
		}
		cur.D5 += d5
		cur.D7 += d7
		cur.End = s.At
		if cur.End.Sub(cur.Start) > c.ChunkMax {
			cur = Chunk{Start: s.At, End: s.At, D5: d5, D7: d7}
		}
		if cur.D5 >= c.ChunkD5-1e-9 && cur.D7 >= c.ChunkD7-1e-9 {
			out = append(out, cur)
			cur = Chunk{}
		}
	}
	return out
}

// Regime is the ratio in force since At.
type Regime struct {
	At time.Time
	R  float64
}

// Regimes walks the chunks with hysteresis: Dwell consecutive chunks that
// agree with each other and sit outside Band of the current regime switch it.
// The first regime is the configured Base. Returns the current regime and the
// change events.
func Regimes(samples []Sample, c Config) (Regime, []Event) {
	c = c.fill()
	cur := Regime{R: c.Base}
	var out []Event
	var pend []Chunk
	off := func(r, ref float64) bool { f := r / ref; return f > c.Band || f < 1/c.Band }
	for _, k := range Chunks(samples, c) {
		if !off(k.R(), cur.R) {
			pend = nil
			continue
		}
		if len(pend) > 0 && off(k.R(), pooled(pend)) {
			pend = nil
		}
		pend = append(pend, k)
		if len(pend) < c.Dwell {
			continue
		}
		r := pooled(pend)
		if !off(r, c.Base) {
			r = c.Base // back to baseline
		}
		cur = Regime{At: pend[0].Start, R: r}
		out = append(out, Event{Kind: LimitsChanged, At: cur.At, R: round3(r), Base: c.Base, Factor: round3(r / c.Base)})
		pend = nil
	}
	return cur, out
}

// Confirmed reports whether the last Dwell chunks agree with regime r, i.e. the
// history really measured it (a short or sparse one only assumes the baseline).
func Confirmed(samples []Sample, r Regime, c Config) bool {
	c = c.fill()
	ks := Chunks(samples, c)
	if len(ks) < c.Dwell {
		return false
	}
	for _, k := range ks[len(ks)-c.Dwell:] {
		if f := k.R() / r.R; f > c.Band || f < 1/c.Band {
			return false
		}
	}
	return true
}

func pooled(ks []Chunk) float64 {
	var d5, d7 float64
	for _, k := range ks {
		d5 += k.D5
		d7 += k.D7
	}
	return d7 / d5
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }
