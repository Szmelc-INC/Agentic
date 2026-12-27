package autopilot

// WrAPI lane calibration (T-0234): the consumer of the error journal. Every
// lane tick it reads the new entries of wrapi/errors.jsonl and the ended runs
// of wrapi/runtimes.tsv and turns them into three slow, bounded actuators:
//
//	driver penalty  site errors (not submitted, rate limit, captcha, "moving to
//	                another site: X") of a site: +1 each, half-life 6 h, minus
//	                2×value (≤ 10) in the pickDriver key; also booked as errors
//	                in counts.tsv (→ rho of the ratings) for runs that did not fail
//	                (a failed run is already booked once by laneFail)
//	timeout         --timeout of new runs: 1.5 × p90 of done run times; ×1.5 when
//	                ≥ 20 % of the runs hit it (WrAPI: stopped, "the time is up")
//	patience        --patience of new runs: 1.5 × p90 of the time a run waited
//	                for an unreachable wrapi serve, never below the config value
//
// Only the journal classes site and infra steer: tool failures (the agent's own
// commands: exit codes, missing files) say nothing about a driver, and an
// unreachable wrapi serve (infra) is an alarm, never a site's fault.
//
// Loop card (docs/agentic-autopilot.md#calibration): error = ln(target/value);
// band ±ln 1.15; gain 0.5 (D = 0: a step waits for calibMinRuns runs that ended
// after it); bounds timeout 30m–2h, patience config–30m; 3 reversals in a row or
// a knob at its bound → alarm, the value holds; loops-off freezes every knob.
// Undo: `autopilot wrapi calibrate --reset` (the config values apply again).
//
// State, under <state_dir>/wrapi/: calib.pos (byte cursor into errors.jsonl,
// reset when the file shrinks), runtimes.tsv (ended run time driver status
// seconds waited_s), penalty.tsv (site value epoch), timeout, patience (the
// calibrated values; missing = config), calib.<knob> (last direction, reversals).

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Loop names of the calibration knobs (Loops("L1-wrapi") lists them all).
const (
	LoopWrapiTimeout  = "L1-wrapi-timeout"
	LoopWrapiPatience = "L1-wrapi-patience"
)

// Error classes of the journal.
const (
	ClassInfra = "infra" // the local wrapi serve is unreachable
	ClassSite  = "site"  // the site refused: not submitted, rate limit, captcha, failover
	ClassRun   = "run"   // the run itself: timeout, interruption
	ClassTool  = "tool"  // the agent's own command failed (exit code, missing file…)
	ClassNoise = "noise" // an action line that only mentions a keyword
	ClassOther = "other"
)

const (
	calibMinRuns   = 5    // ended runs after the last change before a knob moves
	calibGain      = 0.5  // share of ln(target/value) one step removes
	calibBand      = 0.14 // ≈ ln 1.15: inside, the knob holds
	calibMaxRev    = 3    // reversals in a row → alarm, hold
	calibCutShare  = 0.2  // runs cut near the timeout that make the guard fire
	calibWindow    = 50   // newest ended runs a knob looks at
	penaltyHalfS   = 6 * 3600
	penaltyMax     = 10.0
	calibInfraHour = 3 // infra errors within an hour that raise the alarm
)

var (
	timeoutLo, timeoutHi = 30 * time.Minute, 2 * time.Hour
	patienceHi           = 30 * time.Minute
)

// stamp + step of a text log line: "12-26 23:34:04 225 rest".
var logLineRe = regexp.MustCompile(`^(\d\d-\d\d \d\d:\d\d:\d\d) +(\d+) (.*)$`)

var (
	actionRe   = regexp.MustCompile(`^(run|read|edit|write|grep|ls|find|search|fetch|ask|list|cat|patch|mkdir|mv|rm) `)
	infraRe    = regexp.MustCompile(`(?i)127\.0\.0\.1|\[::1\]|localhost|wrapi serve`)
	siteRe     = regexp.MustCompile(`(?i)not submitted|moving to another site|rate.?limit|too many requests|\b429\b|captcha|logged out|sign.?in required|cloudflare`)
	runRe      = regexp.MustCompile(`(?i)the time is up|run timed out|deadline exceeded|interrupted|vanished|refuses: `)
	toolRe     = regexp.MustCompile(`(?i)^FAILED:|exit code|no such file|statat|not a regular file`)
	movingRe   = regexp.MustCompile(`moving to another site: ([a-z0-9._-]+):`)
	waitTimeRe = regexp.MustCompile(`\bwaiting ((?:\d+h)?(?:\d+m)?\d+(?:\.\d+)?(?:ms|s)): `)
)

// errText is the error line without its stamp and step.
func errText(line string) (text string, step int) {
	l := strings.TrimSpace(line)
	if m := logLineRe.FindStringSubmatch(l); m != nil {
		step, _ = strconv.Atoi(m[2])
		return m[3], step
	}
	return l, -1
}

// ErrClass sorts one error line of the journal (see the Class* constants).
func ErrClass(line string) string {
	t, step := errText(line)
	switch {
	case step >= 0 && actionRe.MatchString(t): // a logged action, not its failure
		return ClassNoise
	case infraRe.MatchString(t):
		return ClassInfra
	case siteRe.MatchString(t):
		return ClassSite
	case runRe.MatchString(t):
		return ClassRun
	case toolRe.MatchString(t):
		return ClassTool
	}
	return ClassOther
}

// errSite is the site an error belongs to: the run's concrete driver, else the
// site a pool run left ("moving to another site: X:"), else "".
func errSite(x WrapiError) string {
	if concrete(x.Driver) {
		return x.Driver
	}
	if m := movingRe.FindStringSubmatch(x.Error); m != nil {
		return m[1]
	}
	return ""
}

// waitedS is the wait of one log line in seconds (0 if it is no wait).
func waitedS(line string) float64 {
	if m := waitTimeRe.FindStringSubmatch(line); m != nil {
		if d, err := time.ParseDuration(m[1]); err == nil {
			return d.Seconds()
		}
	}
	return 0
}

// infraWait sums the waits for an unreachable wrapi serve in a run log.
func infraWait(lines []string) float64 {
	var s float64
	for _, l := range lines {
		if infraRe.MatchString(l) {
			s += waitedS(l)
		}
	}
	return s
}

// runtime is one row of runtimes.tsv.
type runtime struct {
	At      int64
	Driver  string
	Status  string
	Secs    float64
	WaitedS float64
}

// StatusTimeout is the runtimes.tsv status of a run WrAPI stopped at its
// --timeout (`stopped`, "the time is up").
const StatusTimeout = "timeout"

// runStatus is the runtimes.tsv status of an ended run.
func runStatus(x WrapiRun) string {
	if x.Status == "stopped" && strings.Contains(x.Text, "the time is up") {
		return StatusTimeout
	}
	return x.Status
}

// bookRuntime records an ended run for the timeout and patience knobs.
func (e *Engine) bookRuntime(r laneRun, drv, status string, waited float64) {
	now := e.St.Now().Unix()
	line := fmt.Sprintf("%d\t%s\t%s\t%d\t%.0f\n", now, drv, status, now-r.Started, waited)
	if err := e.St.Append("wrapi/runtimes.tsv", line); err != nil {
		e.St.Log("wrapi runtimes.tsv FAILED: %v", err)
	}
}

func (e *Engine) runtimes() []runtime {
	b, _ := os.ReadFile(e.St.path("wrapi/runtimes.tsv"))
	var out []runtime
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 5 {
			continue
		}
		at, err1 := strconv.ParseInt(f[0], 10, 64)
		s, err2 := strconv.ParseFloat(f[3], 64)
		w, _ := strconv.ParseFloat(f[4], 64)
		if err1 == nil && err2 == nil {
			out = append(out, runtime{at, f[1], f[2], s, w})
		}
	}
	return out
}

// LaneTimeout and LanePatience are the values new runs get: calibrated, else config.
func (e *Engine) LaneTimeout() string { return cmp.Or(e.St.Get("wrapi/timeout"), e.Cfg.Wrapi.Timeout) }
func (e *Engine) LanePatience() string {
	return cmp.Or(e.St.Get("wrapi/patience"), e.Cfg.Wrapi.Patience)
}

// penalties are the decayed site-error values, now.
func (e *Engine) penalties() map[string]float64 {
	b, _ := os.ReadFile(e.St.path("wrapi/penalty.tsv"))
	now := e.St.Now().Unix()
	out := map[string]float64{}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Split(l, "\t"); len(f) == 3 {
			v, _ := strconv.ParseFloat(f[1], 64)
			at, _ := strconv.ParseInt(f[2], 10, 64)
			if v = v * math.Exp2(-float64(now-at)/penaltyHalfS); v >= 0.01 {
				out[f[0]] = v
			}
		}
	}
	return out
}

// Penalty is what pickDriver subtracts from a site's key.
func (e *Engine) Penalty(site string) float64 { return math.Min(penaltyMax, 2*e.penalties()[site]) }

func (e *Engine) savePenalties(p map[string]float64) {
	now := e.St.Now().Unix()
	var b strings.Builder
	for _, s := range slices.Sorted(maps.Keys(p)) {
		fmt.Fprintf(&b, "%s\t%.3f\t%d\n", s, p[s], now)
	}
	if err := e.St.Put("wrapi/penalty.tsv", strings.TrimSuffix(b.String(), "\n")); err != nil {
		e.St.Log("wrapi penalty.tsv FAILED: %v", err)
	}
}

// newErrors reads the journal entries after the cursor; pos is the new cursor.
func (e *Engine) newErrors() (es []WrapiError, pos int64) {
	b, err := os.ReadFile(e.St.path("wrapi/errors.jsonl"))
	if err != nil {
		return nil, 0
	}
	from := e.St.Int("wrapi/calib.pos", 0)
	if from > int64(len(b)) || from < 0 { // the journal was moved or cut: read it again
		from = 0
	}
	end := bytes.LastIndexByte(b, '\n') + 1 // a half-written last line waits for the next tick
	if int64(end) <= from {
		return nil, from
	}
	return parseErrors(b[from:end]), int64(end)
}

func parseErrors(b []byte) []WrapiError {
	var out []WrapiError
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var x WrapiError
		if json.Unmarshal(sc.Bytes(), &x) == nil {
			out = append(out, x)
		}
	}
	return out
}

// calibrate is the lane tick's calibration step (under wrapi/lock). It never
// fails the tick: every problem is logged.
func (e *Engine) calibrate(ctx context.Context, rows []laneRun) {
	es, pos := e.newErrors()
	if len(es) > 0 {
		e.ingest(ctx, rows, es)
	}
	if pos != e.St.Int("wrapi/calib.pos", -1) {
		_ = e.St.Put("wrapi/calib.pos", pos)
	}
	rt := e.runtimes()
	e.tuneKnob(ctx, LoopWrapiTimeout, "wrapi/timeout", e.Cfg.Wrapi.Timeout, rt, timeoutTarget)
	e.tuneKnob(ctx, LoopWrapiPatience, "wrapi/patience", e.Cfg.Wrapi.Patience, rt, patienceTarget)
}

// ingest books the site errors of new journal entries and watches for infra outages.
func (e *Engine) ingest(ctx context.Context, rows []laneRun, es []WrapiError) {
	failed := map[[2]string]bool{} // by run and driver: a run moved to another driver keeps its id
	for _, r := range rows {
		failed[[2]string{r.Run, r.Driver}] = r.Status == "failed" || r.Status == "fastfail" || r.Status == "handed"
	}
	pen := e.penalties()
	booked, seen := map[string]int{}, map[string]bool{}
	infra, now := 0, e.St.Now()
	for _, x := range es {
		at, err := time.Parse(time.RFC3339, x.TS)
		if err != nil {
			at = now
		}
		switch ErrClass(x.Error) {
		case ClassSite:
			if s := errSite(x); s != "" {
				pen[s] += math.Exp2(-max(0, now.Sub(at).Seconds()) / penaltyHalfS) // as old as the error, not the ingestion
				// counts.tsv is errors per request (one per run): at most one per run, none for a failed run (laneFail booked it)
				if !failed[[2]string{x.Run, x.Driver}] && s == x.Driver && !seen[x.Run] {
					booked[s]++
					seen[x.Run] = true
				}
			}
		case ClassInfra:
			if now.Sub(at) < time.Hour {
				infra++
			}
		}
	}
	if !maps.Equal(pen, e.penalties()) {
		e.savePenalties(pen)
	}
	for s, n := range booked {
		e.count(s, 0, n)
	}
	if len(booked) > 0 {
		e.St.Log("wrapi calibrate: site errors %v booked, penalties %s", booked, fmtPenalties(pen))
	}
	if infra >= calibInfraHour && now.Sub(e.St.ModTime("wrapi/calib.alarm")) > time.Hour {
		_ = e.St.Touch("wrapi/calib.alarm")
		e.St.Log("wrapi calibrate ALARM: %d infra errors (wrapi serve unreachable) in the last hour", infra)
		e.notify(ctx, "warn", "WrAPI lane: wrapi serve unreachable", fmt.Sprintf("errors|%d infra errors in 1 h", infra))
	}
}

func fmtPenalties(p map[string]float64) string {
	var parts []string
	for _, s := range slices.Sorted(maps.Keys(p)) {
		parts = append(parts, fmt.Sprintf("%s=%.1f", s, p[s]))
	}
	return strings.Join(parts, " ")
}

// targetFn is a knob's setpoint from the runs since its last change: ok=false
// when the runs say nothing about it (the knob holds, unmeasured).
type targetFn func(cur time.Duration, rs []runtime, cfg time.Duration) (target time.Duration, lo, hi time.Duration, why string, ok bool)

func p90(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[int(math.Ceil(0.9*float64(len(s))))-1]
}

func timeoutTarget(cur time.Duration, rs []runtime, _ time.Duration) (time.Duration, time.Duration, time.Duration, string, bool) {
	var done []float64
	cut := 0
	for _, r := range rs {
		switch r.Status {
		case "done":
			done = append(done, r.Secs)
		case StatusTimeout:
			cut++
		}
	}
	if share := float64(cut) / float64(len(rs)); share >= calibCutShare {
		return time.Duration(1.5 * float64(cur)), timeoutLo, timeoutHi, fmt.Sprintf("guard: %d/%d runs hit the timeout %s", cut, len(rs), cur), true
	}
	if len(done) == 0 {
		return 0, 0, 0, "no done run", false
	}
	q := p90(done)
	return time.Duration(1.5 * q * float64(time.Second)), timeoutLo, timeoutHi,
		fmt.Sprintf("1.5 × p90 of %d done runs (%.0f min)", len(done), q/60), true
}

func patienceTarget(cur time.Duration, rs []runtime, cfg time.Duration) (time.Duration, time.Duration, time.Duration, string, bool) {
	var w []float64
	gaveUp := 0
	for _, r := range rs {
		w = append(w, r.WaitedS)
		if r.Status != "done" && r.WaitedS >= 0.9*cur.Seconds() {
			gaveUp++
		}
	}
	lo := cfg
	if gaveUp > 0 {
		return time.Duration(1.5 * float64(cur)), lo, max(lo, patienceHi), fmt.Sprintf("guard: %d runs gave up waiting for wrapi serve", gaveUp), true
	}
	q := p90(w)
	return time.Duration(1.5 * q * float64(time.Second)), lo, max(lo, patienceHi),
		fmt.Sprintf("1.5 × p90 of serve waits in %d runs (%.0f s)", len(rs), q), true
}

// tuneKnob is one step of one knob: measure the runs since its last change,
// compare with the target, move by gain × error inside the bounds.
func (e *Engine) tuneKnob(ctx context.Context, loop, file, cfgVal string, all []runtime, target targetFn) {
	cfg, err := time.ParseDuration(cfgVal)
	if err != nil {
		return
	}
	curS := cmp.Or(e.St.Get(file), cfgVal)
	cur, err := time.ParseDuration(curS)
	if err != nil {
		cur, curS = cfg, cfgVal
	}
	dir, rev, since := e.knobDir(file)
	if !e.St.Has(file) {
		since = 0 // reset or never moved: every run counts
	}
	var rs []runtime
	for _, r := range all {
		if r.At > since {
			rs = append(rs, r)
		}
	}
	if len(rs) > calibWindow {
		rs = rs[len(rs)-calibWindow:]
	}
	rec := LoopRecord{Loop: loop, Actuator: strings.TrimPrefix(file, "wrapi/"), From: curS, To: curS, Gain: calibGain,
		Sensor: map[string]float64{"runs": float64(len(rs)), "value_s": cur.Seconds()}}
	if len(rs) < calibMinRuns {
		// Not logged: a record per tick without news would flood loops.jsonl.
		return
	}
	tgt, lo, hi, why, ok := target(cur, rs, cfg)
	if !ok {
		rec.Why = why
		e.loopOnce(rec)
		return
	}
	tgt = min(max(tgt, lo), hi)
	errV := math.Log(tgt.Seconds() / cur.Seconds())
	rec.Setpoint, rec.Error, rec.Measured, rec.Sensor["target_s"] = tgt.Seconds(), errV, true, tgt.Seconds()
	rec.Reversals = rev
	switch {
	case math.Abs(errV) < calibBand:
		rec.Why = "in band: " + why
	case e.LoopsOff():
		rec.Frozen, rec.Why = true, "loops-off: "+why
	case rev >= calibMaxRev:
		rec.Why = fmt.Sprintf("ALARM %d reversals: holding (%s)", rev, why)
	default:
		next := time.Duration(float64(cur) * math.Exp(calibGain*errV)).Round(time.Minute)
		next = min(max(next, lo), hi)
		if next == cur {
			rec.Why = "at bound: " + why
			if next == lo || next == hi {
				rec.Why = "ALARM at bound: " + why
			}
			break
		}
		d := 1
		if next < cur {
			d = -1
		}
		if dir != 0 && d != dir {
			rev++
		} else {
			rev = 0
		}
		rec.To, rec.Reversals, rec.Why = next.String(), rev, why
		if err := e.St.Put(file, next.String()); err != nil {
			e.St.Log("wrapi calibrate %s FAILED: %v", file, err)
			return
		}
		_ = e.St.Put("wrapi/calib."+rec.Actuator, fmt.Sprintf("%d %d %d", d, rev, e.St.Now().Unix()))
		e.St.Log("wrapi calibrate %s %s → %s (%s)", rec.Actuator, curS, rec.To, why)
	}
	if strings.HasPrefix(rec.Why, "ALARM") {
		e.knobAlarm(ctx, rec)
	}
	e.loopOnce(rec)
}

// knobAlarm tells once per knob that it holds (flapping or at a bound); only
// `autopilot wrapi calibrate --reset` frees a flapping knob.
func (e *Engine) knobAlarm(ctx context.Context, rec LoopRecord) {
	flag := "wrapi/calib." + rec.Actuator + ".alarm"
	if e.St.Has(flag) {
		return
	}
	_ = e.St.Touch(flag)
	e.St.Log("wrapi calibrate ALARM %s holds at %s: %s", rec.Actuator, rec.From, rec.Why)
	e.notify(ctx, "warn", "WrAPI lane: calibration of "+rec.Actuator+" holds", "why|"+rec.Why, "undo|autopilot wrapi calibrate --reset")
}

// knobDir reads the last direction (+1/−1, 0 = none), the reversals in a row
// and when the knob last moved (epoch).
func (e *Engine) knobDir(file string) (d, rev int, at int64) {
	_, _ = fmt.Sscanf(e.St.Get("wrapi/calib."+strings.TrimPrefix(file, "wrapi/")), "%d %d %d", &d, &rev, &at)
	return d, rev, at
}

// loopOnce logs a record unless it repeats the last one of its loop (a held
// knob with the same reading every tick is one record, not hundreds).
func (e *Engine) loopOnce(r LoopRecord) {
	if last := e.Loops(r.Loop, 1); len(last) == 1 && last[0].To == r.To && last[0].Why == r.Why && last[0].From == r.From {
		return
	}
	e.loopLog(r)
}

// ResetCalibration drops every calibrated value: the config applies again.
func (e *Engine) ResetCalibration() error {
	return e.St.Remove("wrapi/timeout", "wrapi/patience", "wrapi/calib.timeout", "wrapi/calib.patience", "wrapi/penalty.tsv",
		"wrapi/calib.timeout.alarm", "wrapi/calib.patience.alarm")
}

// CalibReport is what `autopilot wrapi calibrate` shows: the patterns of the
// whole journal and the state of the knobs.
type CalibReport struct {
	Entries   int                       `json:"entries"`
	From      string                    `json:"from"`
	To        string                    `json:"to"`
	Classes   map[string]int            `json:"classes"`
	Sites     map[string]map[string]int `json:"sites"`         // site → class → n (attributable entries)
	Hours     map[string]int            `json:"hours"`         // "HH" → site+infra+run errors
	Steps     []int                     `json:"steps"`         // min, median, max step of site+infra errors
	Tools     map[string]int            `json:"tools"`         // tool failures, normalized
	Commands  map[string]int            `json:"commands"`      // the tool of a failed command
	Unknown   int                       `json:"unattributed"`  // site errors without a site
	Runs      int                       `json:"runs_ended"`    // rows of runtimes.tsv
	Timeout   string                    `json:"timeout"`       // value for new runs
	Patience  string                    `json:"patience"`      // value for new runs
	Penalties map[string]float64        `json:"penalties"`     // site → current pickDriver penalty
	Pending   int                       `json:"cursor_behind"` // entries not ingested yet
}

var digitsRe = regexp.MustCompile(`\d+`)

// Calibration builds the report (read-only).
func (e *Engine) Calibration() CalibReport {
	b, _ := os.ReadFile(e.St.path("wrapi/errors.jsonl"))
	es := parseErrors(b)
	rep := CalibReport{Entries: len(es), Classes: map[string]int{}, Sites: map[string]map[string]int{}, Hours: map[string]int{},
		Tools: map[string]int{}, Commands: map[string]int{}, Penalties: map[string]float64{},
		Timeout: e.LaneTimeout(), Patience: e.LanePatience(), Runs: len(e.runtimes())}
	var steps []int
	for _, x := range es {
		c := ErrClass(x.Error)
		rep.Classes[c]++
		if rep.From == "" || x.TS < rep.From {
			rep.From = x.TS
		}
		rep.To = max(rep.To, x.TS)
		t, step := errText(x.Error)
		switch c {
		case ClassTool:
			rep.Tools[clip(digitsRe.ReplaceAllString(t, "N"), 60)]++
			if f := strings.Fields(x.Command); len(f) > 0 {
				rep.Commands[f[0]]++
			}
		case ClassSite, ClassInfra, ClassRun:
			if len(x.TS) >= 13 {
				rep.Hours[x.TS[11:13]]++
			}
			if step >= 0 {
				steps = append(steps, step)
			}
		}
		if c == ClassSite || c == ClassRun {
			s := errSite(x)
			if s == "" {
				rep.Unknown++
				continue
			}
			if rep.Sites[s] == nil {
				rep.Sites[s] = map[string]int{}
			}
			rep.Sites[s][c]++
		}
	}
	if len(steps) > 0 {
		slices.Sort(steps)
		rep.Steps = []int{steps[0], steps[len(steps)/2], steps[len(steps)-1]}
	}
	for s := range e.penalties() {
		rep.Penalties[s] = e.Penalty(s)
	}
	if from := e.St.Int("wrapi/calib.pos", 0); from >= 0 && from <= int64(len(b)) {
		rep.Pending = bytes.Count(b[from:], []byte{'\n'})
	}
	return rep
}

// RenderCalibration is the report as text.
func RenderCalibration(r CalibReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "journal  %d entries  %s … %s  (not ingested yet: %d)\n", r.Entries, r.From, r.To, r.Pending)
	fmt.Fprintf(&b, "classes  %s\n", fmtCounts(r.Classes, 0))
	for _, s := range slices.Sorted(maps.Keys(r.Sites)) {
		fmt.Fprintf(&b, "site     %-12s %s\n", s, fmtCounts(r.Sites[s], 0))
	}
	if r.Unknown > 0 {
		fmt.Fprintf(&b, "site     %-12s %d site/run errors of pool runs (no site named)\n", "?", r.Unknown)
	}
	if len(r.Hours) > 0 {
		fmt.Fprintf(&b, "hours    %s\n", fmtCounts(r.Hours, 0))
	}
	if len(r.Steps) == 3 {
		fmt.Fprintf(&b, "steps    min %d  median %d  max %d (site/infra/run errors)\n", r.Steps[0], r.Steps[1], r.Steps[2])
	}
	if len(r.Tools) > 0 {
		fmt.Fprintf(&b, "tools    %s\n", fmtCounts(r.Tools, 6))
	}
	if len(r.Commands) > 0 {
		fmt.Fprintf(&b, "failed   %s\n", fmtCounts(r.Commands, 6))
	}
	fmt.Fprintf(&b, "knobs    timeout %s  patience %s  (%d ended runs on record, %d needed per step)\n", r.Timeout, r.Patience, r.Runs, calibMinRuns)
	if len(r.Penalties) > 0 {
		fmt.Fprintf(&b, "penalty  %s\n", fmtPenalties(r.Penalties))
	}
	return b.String()
}

// fmtCounts is "k n, k n" by count, biggest first (top > 0: only the first top).
func fmtCounts(m map[string]int, top int) string {
	ks := slices.Collect(maps.Keys(m))
	slices.SortFunc(ks, func(a, c string) int { return cmp.Or(cmp.Compare(m[c], m[a]), cmp.Compare(a, c)) })
	if top > 0 && len(ks) > top {
		ks = ks[:top]
	}
	var parts []string
	for _, k := range ks {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

// CalibrateNow runs one calibration step outside the tick (under wrapi/lock).
func (e *Engine) CalibrateNow(ctx context.Context) error {
	if err := e.St.Init(); err != nil {
		return err
	}
	release, _, err := e.St.lock("wrapi/lock", true)
	if err != nil {
		return err
	}
	defer release()
	e.calibrate(ctx, e.laneRuns())
	return nil
}
