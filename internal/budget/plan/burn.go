package plan

import (
	"fmt"
	"math"
	"time"
)

// Burn compares the 7d allowance still unspent with what the 5h windows left
// before the deadline can carry, both in full 5h windows (1 = 100% of one).
type Burn struct {
	Need     float64   `json:"need"`           // full windows that use the allowance up
	Have     float64   `json:"have"`           // full windows left until the deadline
	From     time.Time `json:"from,omitzero"`  // latest start of non-stop full windows that still uses it up
	Deadline time.Time `json:"deadline"`       // 7d reset, or an earlier promo end
	Now      bool      `json:"now,omitempty"`  // speedrun: allowance expires unless every window is filled
	Note     string    `json:"note,omitempty"` // promo that set the deadline
}

// Speedrun starts when the need reaches this share of what fits and ends below
// the second one (hysteresis, so readings near the line do not toggle it).
const (
	speedOn  = 0.90
	speedOff = 0.75
)

// NewBurn plans the end of the window. ratio = 7d share of one full 5h window,
// land = usable share of a 5h window, stop = usable share of the 7d one,
// was = the previous Now.
func NewBurn(r Result, now, deadline time.Time, ratio, land, stop float64, was bool) Burn {
	b := Burn{Deadline: deadline}
	left := deadline.Sub(now).Hours()
	if ratio <= 0 || land <= 0 || left <= 0 {
		return b
	}
	b.Need = math.Max(0, stop-r.U7) / ratio
	b.Have = math.Max(0, land-r.U5) + land*math.Max(0, left-float64(r.M5)/60)/5
	line := speedOn
	if was {
		line = speedOff
	}
	b.Now = b.Need > 0 && b.Need >= line*b.Have
	b.From = deadline.Add(-time.Duration(b.Need / land * 5 * float64(time.Hour)))
	if b.Now || b.From.Before(now) {
		b.From = now
	}
	b.Need, b.Have = round(b.Need, 2), round(b.Have, 2)
	return b
}

// String is the short text form.
func (b Burn) String() string {
	s := fmt.Sprintf("needs %.1f of %.1f 5h windows", b.Need, b.Have)
	switch {
	case b.Need == 0:
		return "7d allowance used up"
	case b.Now:
		s += ": burn now"
	default:
		s += ", burn from " + b.From.Local().Format("Mon 15:04") + " at the latest"
	}
	if b.Note != "" {
		s += " · " + b.Note
	}
	return s
}
