package autopilot

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Feedback loops (T-0210, docs/agentic-loops.md). Each regulating loop of the autopilot logs every
// step it takes as one LoopRecord line in loops.jsonl, so that the outer loops (and people) can
// measure the inner ones on real data: L0 worker, L1 scheduler (regulate.go), L2 budget pace
// (pace.go), L3 ranker, L4 meta. The file is the contract between the layers: an outer loop reads
// only records of the loops below it, never their state files.
//
// loops-off (state flag) is the global kill switch: every loop still measures and logs, but none
// actuates; the hold and kill limits of guard.go are not loops and stay in force.

// Loop names, in layer order.
const (
	LoopWorker    = "L0-worker"
	LoopScheduler = "L1-scheduler"
	LoopPace      = "L2-pace"
	LoopRanker    = "L3-ranker"
	LoopMeta      = "L4-meta"
)

// LoopsFile is the journal of loop steps in the state directory.
const LoopsFile = "loops.jsonl"

// loopsOffFlag is the kill switch flag file.
const loopsOffFlag = "loops-off"

// LoopRecord is one step of one loop.
type LoopRecord struct {
	At        int64              `json:"at"`                  // epoch seconds of the reading
	Loop      string             `json:"loop"`                // one of the Loop* names
	Sensor    map[string]float64 `json:"sensor"`              // raw readings the step used
	Setpoint  float64            `json:"setpoint"`            // what the loop steers to
	Error     float64            `json:"error"`               // setpoint − measured, sign as documented per loop
	Actuator  string             `json:"actuator"`            // what the loop moves (e.g. "ladder")
	From      string             `json:"from,omitempty"`      // actuator value before the step
	To        string             `json:"to,omitempty"`        // after it (= From when it held)
	Gain      float64            `json:"gain,omitempty"`      // step size used, 0 = discrete step
	CadenceS  int                `json:"cadence_s,omitempty"` // configured interval between steps
	Measured  bool               `json:"measured"`            // false = no valid error this step
	Frozen    bool               `json:"frozen,omitempty"`    // kill switch or freeze kept the actuator
	Reversals int                `json:"reversals,omitempty"` // direction reversals in the current window
	Why       string             `json:"why"`
}

// LoopsOff reports whether the kill switch is set.
func (e *Engine) LoopsOff() bool { return e.St.Has(loopsOffFlag) }

// SetLoopsOff sets or clears the kill switch.
func (e *Engine) SetLoopsOff(off bool) error {
	if err := e.St.Init(); err != nil {
		return err
	}
	if off {
		return e.St.Touch(loopsOffFlag)
	}
	return e.St.Remove(loopsOffFlag)
}

// loopLog appends one record; a failure is logged, never fatal (the loop already acted).
func (e *Engine) loopLog(r LoopRecord) {
	if r.At == 0 {
		r.At = e.St.Now().Unix()
	}
	b, err := json.Marshal(r)
	if err == nil {
		err = e.St.Append(LoopsFile, string(b)+"\n")
	}
	if err != nil {
		e.St.Log("%s FAILED: %v", LoopsFile, err)
	}
}

// Loops returns the newest n records (n ≤ 0: all), oldest first, of the named loop ("" = every
// loop). Broken lines are skipped.
func (e *Engine) Loops(loop string, n int) []LoopRecord {
	b, err := os.ReadFile(e.St.path(LoopsFile))
	if err != nil {
		return nil
	}
	var out []LoopRecord
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var r LoopRecord
		if json.Unmarshal(sc.Bytes(), &r) != nil || r.Loop == "" {
			continue
		}
		if loop == "" || r.Loop == loop || strings.HasPrefix(r.Loop, loop+"-") {
			out = append(out, r)
		}
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// schedulerRecord turns one regulator step into its loop record (pure).
func (c Config) schedulerRecord(s RegSample, st RegState, d RegDecision, frozen bool) LoopRecord {
	return LoopRecord{
		At:        s.At,
		Loop:      LoopScheduler,
		Sensor:    map[string]float64{"u5": s.U5, "u7": s.U7, "h7": s.H7, "m5": float64(s.M5), "rate": d.Rate, "proj": d.Proj},
		Setpoint:  d.Target,
		Error:     d.Target - d.Proj,
		Actuator:  "ladder",
		From:      fmt.Sprintf("L%d", d.From),
		To:        fmt.Sprintf("L%d", d.To),
		CadenceS:  c.Limits.RegulateEveryS,
		Measured:  d.Measured,
		Frozen:    frozen,
		Reversals: st.Reversals,
		Why:       d.Why,
	}
}

// paceRecord turns one pace step into its loop record (pure). Error = need/have − 1: above 0 the
// 7d allowance would expire unused even with every remaining 5h window full.
func (c Config) paceRecord(u7, h7 float64, old Pace, seen bool, p Pace) LoopRecord {
	r := LoopRecord{
		At:       p.At,
		Loop:     LoopPace,
		Sensor:   map[string]float64{"u7": u7, "h7": h7, "ratio": p.Ratio, "need": p.Burn.Need, "have": p.Burn.Have},
		Setpoint: 1,
		Actuator: "speedrun",
		To:       paceMode(p),
		CadenceS: c.Limits.RegulateEveryS,
		Why:      "ratio from " + p.Source,
	}
	if seen {
		r.From = paceMode(old)
	}
	if p.Burn.Have > 0 {
		r.Error, r.Measured = p.Burn.Need/p.Burn.Have-1, true
	}
	return r
}

func paceMode(p Pace) string {
	if p.Burn.Now {
		return "speedrun"
	}
	return "steady"
}
