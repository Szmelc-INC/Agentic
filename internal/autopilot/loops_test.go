package autopilot

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
)

// regulateFixture is the TestRegulateWritesCapAndMode setup: one step that goes L1→L2.
func regulateFixture(t *testing.T) (*Engine, plan.Result) {
	t.Helper()
	e, _ := engine(t, plan.Result{Tier: "MAX", Agents: 5, U5: 0.32, U7: 0.5, H7: 20, M5: 170, Src: "live"})
	e.Cfg.Limits.RegulateEveryS = 1800
	prev := RegSample{At: e.St.Now().Unix() - 1800, U5: 0.30, U7: 0.5, H7: 20, M5: 200}
	b, _ := json.Marshal(RegState{Level: 1, Window: window(prev), Last: prev})
	if err := e.St.Put("regulate.json", string(b)); err != nil {
		t.Fatal(err)
	}
	p, _ := e.Budget.Plan(context.Background(), true)
	return e, p
}

func TestRegulateLogsLoopRecord(t *testing.T) {
	e, p := regulateFixture(t)
	if _, ok := e.Regulate(context.Background(), p, 1, true); !ok {
		t.Fatal("did not run")
	}
	rs := e.Loops("L1", 0)
	if len(rs) != 1 {
		t.Fatalf("records %+v", e.Loops("", 0))
	}
	r := rs[0]
	if r.Loop != LoopScheduler || r.From != "L1" || r.To != "L2" || !r.Measured || r.Frozen ||
		r.Sensor["u5"] != 0.32 || r.Error <= 0 || r.CadenceS != 1800 || r.Actuator != "ladder" {
		t.Fatalf("record %+v", r)
	}
}

func TestKillSwitchHoldsLevel(t *testing.T) {
	e, p := regulateFixture(t)
	if err := e.St.Put("max", 3); err != nil {
		t.Fatal(err)
	}
	if err := e.SetLoopsOff(true); err != nil {
		t.Fatal(err)
	}
	d, ok := e.Regulate(context.Background(), p, 1, true)
	if !ok || d.To != 1 || !strings.Contains(d.Why, "kill switch") || !strings.Contains(d.Why, "L1→L2") {
		t.Fatalf("decision %v %s", ok, d)
	}
	if e.MaxWorkers() != 3 {
		t.Fatalf("cap %d: the kill switch must not actuate", e.MaxWorkers())
	}
	var st RegState
	_ = json.Unmarshal([]byte(e.St.Get("regulate.json")), &st)
	if st.Level != 1 || st.Last.U5 != 0.32 {
		t.Fatalf("state %+v: level kept, sample taken", st)
	}
	if r := e.Loops(LoopScheduler, 1); len(r) != 1 || !r[0].Frozen {
		t.Fatalf("records %+v", r)
	}
	if err := e.SetLoopsOff(false); err != nil || e.LoopsOff() {
		t.Fatalf("clear: %v", err)
	}
}

func TestKillSwitchKeepsGuards(t *testing.T) {
	e, _ := engine(t, plan.Result{Tier: "MAX", Agents: 5, U5: 0.5, U7: 0.99, H7: 20, M5: 60, Src: "live"})
	if err := e.SetLoopsOff(true); err != nil {
		t.Fatal(err)
	}
	p, _ := e.Budget.Plan(context.Background(), true)
	if e.guard(context.Background(), p, nil) || !e.St.Has("hold") {
		t.Fatal("hold guard silenced by the kill switch")
	}
}

func TestHoldStepNewWindowClearsReversals(t *testing.T) {
	old := RegState{Level: 3, Window: 1000, LastDir: 1, Reversals: 3}
	st, d := holdStep(old, RegState{Level: 1, Window: 20000}, RegDecision{From: 3, To: 1, Why: "new 5h window → default level"})
	if st.Level != 3 || st.Reversals != 0 || st.LastDir != 0 || d.To != 3 || d.From != 3 {
		t.Fatalf("%+v %s", st, d)
	}
}

func TestLoopsTailAndBrokenLines(t *testing.T) {
	e, _ := engine(t, plan.Result{Src: "live"})
	for i, l := range []string{LoopScheduler, LoopPace, LoopScheduler} {
		e.loopLog(LoopRecord{At: int64(i + 1), Loop: l, Why: "x"})
	}
	if err := e.St.Append(LoopsFile, "{broken\n\n"); err != nil {
		t.Fatal(err)
	}
	e.loopLog(LoopRecord{At: 9, Loop: LoopScheduler})
	if got := e.Loops("", 0); len(got) != 4 {
		t.Fatalf("all: %+v", got)
	}
	got := e.Loops(LoopScheduler, 2)
	if len(got) != 2 || got[0].At != 3 || got[1].At != 9 {
		t.Fatalf("tail: %+v", got)
	}
	if got := e.Loops("L2", 0); len(got) != 1 || got[0].Loop != LoopPace {
		t.Fatalf("prefix: %+v", got)
	}
}

func TestPaceRecord(t *testing.T) {
	c := DefaultConfig()
	p := Pace{At: 5, Ratio: 0.1, Source: "measured", Burn: plan.Burn{Need: 6, Have: 4, Now: true}}
	r := c.paceRecord(0.4, 30, Pace{}, true, p)
	if r.Loop != LoopPace || r.From != "steady" || r.To != "speedrun" || !r.Measured || r.Error != 0.5 {
		t.Fatalf("%+v", r)
	}
	if r := c.paceRecord(0.4, 30, Pace{}, false, Pace{}); r.Measured || r.From != "" {
		t.Fatalf("no have: %+v", r)
	}
}
