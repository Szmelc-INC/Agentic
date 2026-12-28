package cli

import (
	"os"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/calc"
	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
)

func TestShadowCap(t *testing.T) {
	testEnv(t, "free", nil, nil)
	now := time.Now()
	r := calc.Reading{Src: "snapshots", At: now, U5: 0.1, R5: now.Add(time.Hour), U7: 0.1, R7: now.Add(50 * time.Hour)}
	if c := shadowCap(r, now, plan.Defaults()); c != nil {
		t.Errorf("snapshots undercount and must not teach: %+v", c)
	}
	r.Src = "live-oauth"
	if c := shadowCap(r, now, plan.Defaults()); c == nil || c.NConst != plan.Plan(r, now, plan.Defaults()).Agents {
		t.Errorf("live: %+v", c)
	}
	if err := os.WriteFile(config.ShadowStatePath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := shadowCap(r, now, plan.Defaults()); c != nil {
		t.Errorf("a broken state must only switch the shadow off: %+v", c)
	}
}
