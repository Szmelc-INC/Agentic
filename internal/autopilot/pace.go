package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/events"
	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/budget/promo"
)

// Automatic pace (limits.auto_pace). Before every regulator step the limits it
// works with are derived anew from what claude-budget measured and announced;
// the config file is never written, so a promo or a speedrun ends by itself:
//
//   - ratio: the measured 7d share of one 5h window. While limits.ratio is in
//     force, the lower of both: auto may only speed the manual pace up.
//   - speedrun: when the unspent 7d allowance fills (nearly) every 5h window
//     left before it expires, reg_max_workers is lifted to the whole ladder and
//     the ladder is entered at its top.
//
// Hold, kill, spawn stop and landing target are never touched.

// PaceFacts is what claude-budget knows beyond one plan reading.
type PaceFacts struct {
	Ratio float64 // measured, 0 = unknown
	Promo promo.State
}

// Pace is the outcome, kept in pace.json for status and the TUI.
type Pace struct {
	At     int64     `json:"at"`
	Ratio  float64   `json:"ratio"`
	Source string    `json:"source"` // measured, config or default
	Max    int       `json:"max"`    // worker cap for the regulator (0 = whole ladder)
	Burn   plan.Burn `json:"burn"`
}

// String is the status line.
func (p Pace) String() string {
	max := "whole ladder"
	if p.Max > 0 {
		max = fmt.Sprintf("up to %d", p.Max)
	}
	mode := "steady"
	if p.Burn.Now {
		mode = "SPEEDRUN"
	}
	return fmt.Sprintf("pace %s · %s workers · one 5h window = %.1f%% of 7d (%s) · %s", mode, max, p.Ratio*100, p.Source, p.Burn)
}

// budgetFacts reads what claude-budget watch published.
func budgetFacts(now time.Time) PaceFacts {
	var f PaceFacts
	if m, ok := events.LoadMeasured(config.RegimePath(), now, events.MeasuredAge); ok {
		f.Ratio = m.R
	}
	f.Promo, _ = promo.Load(config.PromoPath())
	return f
}

// pace derives the limits for one regulator step (pure).
func (c Config) pace(p plan.Result, now time.Time, f PaceFacts, was bool) (Config, Pace) {
	manual := c.manualRatio(now)
	out := Pace{At: now.Unix(), Ratio: c.ratioAt(now), Source: "default", Max: c.Limits.RegMaxWorkers}
	if manual {
		out.Source = "config"
	}
	truth := out.Ratio
	if f.Ratio > 0 {
		truth = f.Ratio
		if !manual || f.Ratio < out.Ratio {
			out.Ratio, out.Source = f.Ratio, "measured"
		}
	}
	end, note := f.Promo.Deadline(now, now.Add(time.Duration(p.H7*float64(time.Hour))))
	out.Burn = plan.NewBurn(p, now, end, truth, c.Limits.Land5, c.Limits.Hold7, was)
	out.Burn.Note = note
	if out.Burn.Now {
		out.Max = 0
		c.speedrun = math.Max(end.Sub(now).Hours(), 0.1)
	}
	c.Limits.RegMaxWorkers = out.Max
	return c, out
}

// lastPace is the stored outcome of the previous step.
func (e *Engine) lastPace() (Pace, bool) {
	var p Pace
	err := json.Unmarshal([]byte(e.St.Get("pace.json")), &p)
	return p, err == nil && p.At > 0
}

// autoPace returns the config and ratio for this regulator step, stores the
// pace and announces a change of it.
func (e *Engine) autoPace(ctx context.Context, p plan.Result) (Config, float64) {
	now := e.St.Now()
	if !e.Cfg.Limits.AutoPace || e.Facts == nil {
		return e.Cfg, e.Cfg.ratioAt(now)
	}
	old, seen := e.lastPace()
	c, pc := e.Cfg.pace(p, now, e.Facts(now), seen && old.Burn.Now)
	b, _ := json.Marshal(pc)
	_ = e.St.Put("pace.json", string(b))
	e.loopLog(e.Cfg.paceRecord(p.U7, p.H7, old, seen, pc))
	if old.Burn.Now != pc.Burn.Now || (seen && (old.Max != pc.Max || math.Abs(old.Ratio-pc.Ratio) > 0.2*old.Ratio)) {
		e.St.Log("%s", pc)
		title := "autopilot pace: steady"
		if pc.Burn.Now {
			title = "autopilot pace: speedrun, 7d allowance would expire"
		}
		e.notify(ctx, "run", title, "u7|"+num(p.U7), "one 5h window|"+fmt.Sprintf("%.1f%% of 7d (%s)", pc.Ratio*100, pc.Source),
			"plan|"+strings.ReplaceAll(pc.Burn.String(), "|", "/"))
	}
	return c, pc.Ratio
}
