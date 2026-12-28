// Package shadow runs the learned 5h cap (plan.Learned) next to the constant
// one without acting on it. Every check of about 15 minutes it compares what
// the running agents really burnt with both forecasts, corrects the belief and
// logs one line, so that the log can decide whether the learned cap is better.
package shadow

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/calc"
	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/budget/source"
)

const (
	// Check is how far apart two corrections are at least. It is fixed: the
	// forgetting and the calibration loop count checks, not minutes.
	Check = 15 * time.Minute
	// maxGap is the longest check that still teaches: after a longer silence
	// the readings say little about when the burn happened.
	maxGap = 2 * Check
	// full is where the window counts as exhausted: the real demand is unknown.
	full = 0.99
)

// Reasons why a check taught nothing.
const (
	SkipReset = "reset" // new 5h window, or the usage fell (free reset)
	SkipFull  = "full"  // the window ran out
	SkipGap   = "gap"   // no reading for too long
)

// State is kept between runs.
type State struct {
	Learned plan.Learned `json:"learned"`
	At      time.Time    `json:"at"` // reading that ended the last check
	U5      float64      `json:"u5"`
	R5      time.Time    `json:"r5"`
}

// Row is one check in the log. Forecasts are made before the check corrects
// the belief; the caps are computed after it.
type Row struct {
	From     time.Time `json:"from"`
	At       time.Time `json:"at"`
	U5       float64   `json:"u5"`
	Skip     string    `json:"skip,omitempty"`
	AgentMin float64   `json:"agent_min"`
	MainMin  float64   `json:"main_min"` // agent_min without subagents: what the autopilot counts as workers
	Spent    float64   `json:"spent"`
	Const    float64   `json:"const"` // forecast of the constant
	Mean     float64   `json:"mean"`  // learned mean
	Upper    float64   `json:"upper"` // learned 95% bound
	B5       float64   `json:"b5"`
	Pause5   float64   `json:"pause5"`
	Margin   float64   `json:"margin"`
	Cap
}

// Cap compares both 5h caps and the agents each one leads to.
type Cap struct {
	N5Const int `json:"n5_const"`
	N5      int `json:"n5"`
	NConst  int `json:"agents_const"`
	N       int `json:"agents"`
}

// Caps computes both plans for the reading.
func Caps(l plan.Learned, r calc.Reading, now time.Time, c plan.Consts) Cap {
	t5 := plan.MinTo5h(r, now)
	k := Cap{N5Const: c.N5(r.U5, t5), N5: l.N5(r.U5, t5, c)}
	k.NConst = plan.WithN5(r, now, c, k.N5Const).Agents
	k.N = plan.WithN5(r, now, c, k.N5).Agents
	return k
}

// Step feeds one reading. It returns a row when the reading ends a check, else
// nil and an unchanged state. active counts the agent-minutes of an interval;
// when it fails the state stays as it was.
func Step(s State, r calc.Reading, now time.Time, c plan.Consts, active func(from, to time.Time) (all, main float64, err error)) (State, *Row, error) {
	anchor := State{Learned: s.Learned, At: r.At, U5: r.U5, R5: r.R5}
	if s.Learned.B <= 0 || s.At.IsZero() {
		anchor.Learned = plan.NewLearned(c.B5)
		return anchor, nil, nil
	}
	gap := r.At.Sub(s.At)
	if gap <= 0 {
		return s, nil, nil
	}
	if r.U5 == 0 && s.U5 == 0 { // no window runs: its reset is made up and moves with the clock
		return anchor, nil, nil
	}
	row := &Row{From: s.At, At: r.At, U5: r.U5, B5: c.B5, Pause5: c.Pause5}
	switch {
	case !calc.SameWindow(r.R5.Unix(), s.R5.Unix()) || r.U5 < s.U5-0.005:
		row.Skip = SkipReset
	case gap < Check:
		return s, nil, nil
	case gap > maxGap:
		row.Skip = SkipGap
	case r.U5 >= full:
		row.Skip = SkipFull
	default:
		am, mm, err := active(s.At, r.At)
		if err != nil {
			return s, nil, err
		}
		row.AgentMin, row.MainMin, row.Spent = am, mm, max(0, r.U5-s.U5)
		row.Const = c.B5 * am
		row.Mean, row.Upper = s.Learned.Mean(am), s.Learned.Upper(am)
		anchor.Learned.Observe(am, row.Spent)
	}
	row.Margin = anchor.Learned.Margin
	row.Cap = Caps(anchor.Learned, r, now, c)
	return anchor, row, nil
}

// Files are the paths of the shadow mode.
type Files struct {
	State, Log string
	Projects   string // Claude Code transcripts
}

// Run feeds one live reading into the stored state and logs a finished check.
// Any number of processes may call it: a lock serializes them.
func (f Files) Run(r calc.Reading, now time.Time, c plan.Consts) (Cap, error) {
	defer source.Lock(f.State + ".lock")()
	s, err := loadState(f.State)
	if err != nil {
		return Cap{}, err
	}
	next, row, err := Step(s, r, now, c, func(from, to time.Time) (float64, float64, error) {
		t, err := ReadTracks(f.Projects, from)
		all, main := t.AgentMinutes(from, to)
		return all, main, err
	})
	if err != nil {
		return Cap{}, err
	}
	if next != s {
		if err := saveState(f.State, next); err != nil {
			return Cap{}, err
		}
	}
	if row != nil {
		if err := appendRow(f.Log, *row); err != nil {
			return Cap{}, err
		}
	}
	return Caps(next.Learned, r, now, c), nil
}

func loadState(path string) (State, error) {
	var s State
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	return s, err
}

func saveState(path string, s State) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func appendRow(path string, r Row) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// LoadRows reads the log; a missing file is an empty one.
func LoadRows(path string) ([]Row, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Row
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Row
		if json.Unmarshal(sc.Bytes(), &r) == nil && !r.At.IsZero() {
			out = append(out, r)
		}
	}
	return out, sc.Err()
}

// Replay runs the same steps over past readings, starting from the prior.
func Replay(rs []calc.Reading, c plan.Consts, t Tracks) []Row {
	var (
		s   State
		out []Row
	)
	for _, r := range rs {
		next, row, _ := Step(s, r, r.At, c, func(from, to time.Time) (float64, float64, error) {
			all, main := t.AgentMinutes(from, to)
			return all, main, nil
		})
		if s = next; row != nil {
			out = append(out, *row)
		}
	}
	return out
}

// Summary is the evidence for or against the learned cap.
type Summary struct {
	From      time.Time `json:"from,omitzero"`
	To        time.Time `json:"to,omitzero"`
	Rows      int       `json:"rows"`
	Skipped   int       `json:"skipped"`
	Idle      int       `json:"idle"`       // checks without an active agent
	IdleSpent float64   `json:"idle_spent"` // burnt during them: other devices, claude.ai
	Active    int       `json:"active"`     // checks that taught something
	AgentMin  float64   `json:"agent_min"`
	MainMin   float64   `json:"main_min"`
	// Sums over the active checks, in 5h windows.
	Spent float64 `json:"spent"`
	Const float64 `json:"const"`
	Mean  float64 `json:"mean"`
	Upper float64 `json:"upper"`
	// Shares of the active checks that burnt more than the forecast.
	MissConst float64 `json:"miss_const"`
	MissUpper float64 `json:"miss_upper"`
	// Checks after which the learned plan ran fewer or more agents.
	Fewer int `json:"fewer"`
	More  int `json:"more"`
}

// Summarize adds the log up.
func Summarize(rows []Row) Summary {
	s := Summary{Rows: len(rows)}
	var mc, mu int
	for i, r := range rows {
		if i == 0 {
			s.From = r.From
		}
		s.To = r.At
		if r.N < r.NConst {
			s.Fewer++
		} else if r.N > r.NConst {
			s.More++
		}
		switch {
		case r.Skip != "":
			s.Skipped++
			continue
		case r.AgentMin <= 0:
			s.Idle++
			s.IdleSpent += r.Spent
			continue
		}
		s.Active++
		s.AgentMin += r.AgentMin
		s.MainMin += r.MainMin
		s.Spent += r.Spent
		s.Const += r.Const
		s.Mean += r.Mean
		s.Upper += r.Upper
		if r.Spent > r.Const {
			mc++
		}
		if r.Spent > r.Upper {
			mu++
		}
	}
	if s.Active > 0 {
		s.MissConst, s.MissUpper = float64(mc)/float64(s.Active), float64(mu)/float64(s.Active)
	}
	return s
}
