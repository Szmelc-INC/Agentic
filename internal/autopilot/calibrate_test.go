package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
)

func TestErrClass(t *testing.T) {
	for line, want := range map[string]string{
		`12-26 23:34:04 225 waiting 30s: Post "http://127.0.0.1:8787/v1/ask": dial tcp 127.0.0.1:8787: connect: connection refused`: ClassInfra,
		`12-26 23:34:04 225 moving to another site: mercury: the prompt was not submitted (no new turn appeared)`:                   ClassSite,
		`12-26 10:00:00 3 chatgpt: rate limit reached`:                                                                              ClassSite,
		`captcha on the page`:       ClassSite,
		`      FAILED: exit code 1`: ClassTool,
		`      FAILED: statat notes/x.md: no such file or directory`:       ClassTool,
		`12-26 23:02:20  50 run cd bench && timeout 100 python3 -I ppo.py`: ClassNoise,
		`run timed out after 1h0m0s`:                                       ClassRun,
		`something odd happened`:                                           ClassOther,
	} {
		if got := ErrClass(line); got != want {
			t.Errorf("%q: %s, want %s", line, got, want)
		}
	}
	if s := errSite(WrapiError{Driver: "pool", Error: "12-26 23:34:04 225 moving to another site: ecosia: not submitted"}); s != "ecosia" {
		t.Errorf("pool site: %q", s)
	}
	if s := errSite(WrapiError{Driver: "mercury", Error: "rate limit"}); s != "mercury" {
		t.Errorf("concrete site: %q", s)
	}
	if s := errSite(WrapiError{Driver: "pool", Error: "rate limit"}); s != "" {
		t.Errorf("pool without a name: %q", s)
	}
	if w := infraWait([]string{"x waiting 30s: dial tcp 127.0.0.1:8787: refused", "x waiting 1m0s: dial tcp 127.0.0.1:8787: connection refused", "x waiting 9s: dial tcp 1.2.3.4:443: connection refused",
		"x waiting 5m: mercury: rate limit"}); w != 90 {
		t.Errorf("infra wait %v", w)
	}
}

func calibEngine(t *testing.T) (*Engine, *time.Time) {
	t.Helper()
	e, _, _, _ := laneEngine(t, plan.Result{})
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.Local)
	e.St.Now = func() time.Time { return now }
	return e, &now
}

func appendErr(t *testing.T, e *Engine, xs ...WrapiError) {
	t.Helper()
	var b strings.Builder
	for _, x := range xs {
		j, _ := json.Marshal(x)
		b.Write(append(j, '\n'))
	}
	if err := e.St.Append("wrapi/errors.jsonl", b.String()); err != nil {
		t.Fatal(err)
	}
}

func TestCalibrateIngest(t *testing.T) {
	e, now := calibEngine(t)
	ts := now.Format(time.RFC3339)
	rows := []laneRun{{Task: "T-1", Run: "r1", Driver: "mercury", Status: "done"}, {Task: "T-2", Run: "r2", Driver: "ecosia", Status: "failed"}}
	appendErr(t, e,
		WrapiError{TS: ts, Run: "r1", Driver: "mercury", Error: "mercury: the prompt was not submitted"},
		WrapiError{TS: ts, Run: "r1", Driver: "mercury", Error: "FAILED: exit code 1"},
		WrapiError{TS: ts, Run: "r1", Driver: "mercury", Error: "mercury: rate limit"}, // same run: one error per request
		WrapiError{TS: ts, Run: "r2", Driver: "ecosia", Error: "rate limit"},
		WrapiError{TS: ts, Run: "r3", Driver: "pool", Error: "moving to another site: chatgpt: not submitted"})
	e.calibrate(context.Background(), rows)
	c := e.counts()
	if c["mercury"].err != 1 || c["ecosia"].err != 0 || c["chatgpt"].err != 0 {
		t.Errorf("counts: %+v (failed runs and pool runs are not booked again)", c)
	}
	if p := e.penalties(); p["mercury"] != 2 || p["ecosia"] != 1 || p["chatgpt"] != 1 {
		t.Errorf("penalties: %v", p)
	}
	e.calibrate(context.Background(), rows) // idempotent: the cursor moved on
	if p := e.penalties(); p["mercury"] != 2 || e.counts()["mercury"].err != 1 {
		t.Errorf("second pass booked again: %v %+v", p, e.counts())
	}
	*now = now.Add(6 * time.Hour) // one half-life
	if p := e.Penalty("mercury"); p < 1.99 || p > 2.01 {
		t.Errorf("decayed penalty %v, want 2×2×0.5", p)
	}
	// a shrunk journal (moved away) is read from the start
	_ = os.WriteFile(e.St.path("wrapi/errors.jsonl"), nil, 0o644)
	appendErr(t, e, WrapiError{TS: ts, Run: "r1", Driver: "mercury", Error: "captcha"}) // 6 h old: counts half
	e.calibrate(context.Background(), rows)
	if p := e.penalties(); p["mercury"] < 1.49 || p["mercury"] > 1.51 {
		t.Errorf("after shrink: %v", p)
	}
}

func TestCalibrateInfraAlarm(t *testing.T) {
	e, now := calibEngine(t)
	n := &recNotify{}
	e.Notify = n
	var xs []WrapiError
	for range 3 {
		xs = append(xs, WrapiError{TS: now.Format(time.RFC3339), Run: "r", Driver: "mercury", Error: "waiting 30s: dial tcp 127.0.0.1:8787: connection refused"})
	}
	appendErr(t, e, xs...)
	e.calibrate(context.Background(), nil)
	if len(n.titles) != 1 || e.counts()["mercury"].err != 0 || len(e.penalties()) != 0 {
		t.Errorf("alarm %v, counts %+v, penalties %v (infra is never a site's fault)", n.titles, e.counts(), e.penalties())
	}
	appendErr(t, e, xs...)
	e.calibrate(context.Background(), nil)
	if len(n.titles) != 1 {
		t.Errorf("alarm repeated within the hour: %v", n.titles)
	}
}

func bookRuns(e *Engine, n int, status string, secs, waited float64) {
	for range n {
		now := e.St.Now().Unix()
		_ = e.St.Append("wrapi/runtimes.tsv", fmt.Sprintf("%d\tmercury\t%s\t%.0f\t%.0f\n", now, status, secs, waited))
	}
}

func TestCalibrateTimeout(t *testing.T) {
	e, now := calibEngine(t)
	bookRuns(e, 4, "done", 600, 0)
	e.calibrate(context.Background(), nil)
	if e.LaneTimeout() != "1h" {
		t.Fatalf("moved before %d runs: %s", calibMinRuns, e.LaneTimeout())
	}
	bookRuns(e, 1, "done", 600, 0) // 5 runs of 10 min: target 15m → bound 30m; one step: 1h·√0.5 ≈ 42m
	e.calibrate(context.Background(), nil)
	if e.LaneTimeout() != "42m0s" {
		t.Fatalf("timeout %s, want 42m0s", e.LaneTimeout())
	}
	e.calibrate(context.Background(), nil) // no new runs since the change: holds
	if e.LaneTimeout() != "42m0s" {
		t.Fatalf("moved without new runs: %s", e.LaneTimeout())
	}
	*now = now.Add(time.Minute)
	bookRuns(e, 5, "stalled", 41*60, 0) // stopped for a site wait near the limit: no timeout
	e.calibrate(context.Background(), nil)
	if e.LaneTimeout() != "42m0s" {
		t.Fatalf("stalled runs fired the guard: %s", e.LaneTimeout())
	}
	*now = now.Add(time.Minute)
	bookRuns(e, 5, StatusTimeout, 42*60, 0) // the guard: every run hit the timeout → up
	e.calibrate(context.Background(), nil)
	if d, _ := time.ParseDuration(e.LaneTimeout()); d <= 42*time.Minute {
		t.Fatalf("guard did not raise the timeout: %s", e.LaneTimeout())
	}
	if _, rev, _ := e.knobDir("wrapi/timeout"); rev != 1 {
		t.Errorf("reversals %d, want 1", rev)
	}
	recs := e.Loops(LoopWrapiTimeout, 0)
	if len(recs) != 3 || recs[2].Loop != LoopWrapiTimeout || !recs[2].Measured {
		t.Errorf("loop records: %+v", recs)
	}
	if err := e.ResetCalibration(); err != nil || e.LaneTimeout() != "1h" {
		t.Errorf("reset: %v %s", err, e.LaneTimeout())
	}
}

func TestCalibrateHolds(t *testing.T) {
	e, now := calibEngine(t)
	bookRuns(e, 5, "done", 40*60, 0) // 1.5 × 40m = 60m = the value: in band
	e.calibrate(context.Background(), nil)
	if e.LaneTimeout() != "1h" || e.LanePatience() != "10m" {
		t.Fatalf("in band moved: %s %s (patience never below config)", e.LaneTimeout(), e.LanePatience())
	}
	_ = e.SetLoopsOff(true)
	*now = now.Add(time.Minute)
	bookRuns(e, 45, "done", 5*60, 0)
	e.calibrate(context.Background(), nil)
	if r := e.Loops(LoopWrapiTimeout, 1); e.LaneTimeout() != "1h" || len(r) != 1 || !r[0].Frozen {
		t.Fatalf("loops-off moved the timeout: %s %+v", e.LaneTimeout(), r)
	}
	_ = e.SetLoopsOff(false)
	_ = e.St.Put("wrapi/calib.timeout", "1 3 0") // flapping: alarm, hold
	e.calibrate(context.Background(), nil)
	if e.LaneTimeout() != "1h" {
		t.Fatalf("alarm did not hold: %s", e.LaneTimeout())
	}
	if r := e.Loops(LoopWrapiTimeout, 1); len(r) != 1 || !strings.HasPrefix(r[0].Why, "ALARM") {
		t.Errorf("alarm record: %+v", r)
	}
}

func TestCalibratePatience(t *testing.T) {
	e, _ := calibEngine(t)
	bookRuns(e, 4, "done", 600, 0)
	bookRuns(e, 1, "failed", 900, 590) // gave up after waiting the whole patience for wrapi serve
	e.calibrate(context.Background(), nil)
	if d, _ := time.ParseDuration(e.LanePatience()); d <= 10*time.Minute || d > patienceHi {
		t.Fatalf("patience %s", e.LanePatience())
	}
}

func TestPickDriverPenalty(t *testing.T) {
	e, _, _, w := laneEngine(t, plan.Result{})
	w.drivers = []WrapiDriver{{Site: "mercury", Score: 90}, {Site: "ecosia", Score: 85}}
	ds := func() ([]WrapiDriver, error) { return w.drivers, nil }
	if d := e.pickDriver(nil, "T-1", ds); d != "mercury" {
		t.Fatalf("without penalty: %s", d)
	}
	e.savePenalties(map[string]float64{"mercury": 3}) // −6 in the key
	if d := e.pickDriver(nil, "T-1", ds); d != "ecosia" {
		t.Fatalf("with penalty: %s", d)
	}
}
