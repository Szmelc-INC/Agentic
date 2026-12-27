package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/alert"
	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/events"
	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/budget/promo"
	"github.com/Szmelc-INC/Agentic/internal/budget/snap"
)

func TestMergeSnaps(t *testing.T) {
	at := func(ts ...int64) (out []snap.Snapshot) {
		for _, x := range ts {
			out = append(out, snap.Snapshot{TS: x})
		}
		return
	}
	got := mergeSnaps(at(10000, 10060), at(9000, 10010, 11000, 12000))
	var ts []int64
	for _, s := range got {
		ts = append(ts, s.TS)
	}
	if fmt.Sprint(ts) != "[10000 10060 9000 12000]" { // before the first and past the 30 min hole
		t.Fatal(ts)
	}
}

// A free 7d reset between two watch runs is announced once and re-arms the
// 7d thresholds; a failed delivery is retried.
func TestWatchEvents(t *testing.T) {
	e, _ := testEnv(t, "free", nil, nil)
	log := filepath.Join(t.TempDir(), "log")
	bin := filepath.Join(t.TempDir(), "notify")
	e.cfg.NotifyCmd = bin
	script := func(body string) {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	r5, r7 := now.Add(4*time.Hour).Unix(), now.Add(72*time.Hour).Unix()
	add := func(ago time.Duration, d7 float64) {
		p := config.OAuthSamplesPath()
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fmt.Fprintf(f, `{"ts":%d,"session":"oauth","h5":20,"h5_reset":%d,"d7":%v,"d7_reset":%d}`+"\n", now.Add(-ago).Unix(), r5, d7, r7)
	}
	st := alert.State{Fired: map[string]bool{"d7-50": true}}
	run := func(wantFailed int) {
		t.Helper()
		if n, err := e.watchEvents(now, &st, false); err != nil || n != wantFailed {
			t.Fatalf("failed=%d err=%v", n, err)
		}
	}
	add(30*time.Minute, 60)
	add(29*time.Minute, 60)
	script(`echo "$2" >> ` + log)
	run(0) // seeds
	add(10*time.Minute, 5)
	add(9*time.Minute, 5)
	script("exit 1")
	run(1)
	if !st.Fired["d7-50"] {
		t.Error("thresholds re-armed although nothing was delivered")
	}
	script(`echo "$2" >> ` + log)
	run(0)
	run(0)
	b, _ := os.ReadFile(log)
	if strings.TrimSpace(string(b)) != "Free Claude 7d reset: +55 pp" {
		t.Errorf("notifications: %q", b)
	}
	if len(st.Fired) != 0 {
		t.Errorf("thresholds not re-armed: %v", st.Fired)
	}
	if _, ok := events.LoadMeasured(config.RegimePath(), now, time.Hour); ok {
		t.Error("ratio published as confirmed from 4 samples")
	}
}

// An announced promo has no effect until the ratio changes too (or the owner
// confirms it); a running confirmed one is not replaced.
func TestWatchPromo(t *testing.T) {
	e, _ := testEnv(t, "free", nil, nil)
	e.cfg.NotifyCmd = "true"
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.Local)
	page := "2x usage until January 3, 2027"
	e.fetch = func(_ context.Context, u string) ([]byte, error) {
		if strings.HasSuffix(u, "sitemap.xml") {
			return []byte("<loc>https://claude.com/blog/double-usage-" + fmt.Sprint(len(page)) + "</loc>"), nil
		}
		return []byte(page), nil
	}
	step := func(now, changed time.Time) promo.Promo {
		t.Helper()
		if n, err := e.watchPromo(now, changed, false); n != 0 || err != nil {
			t.Fatal(n, err)
		}
		st, err := promo.Load(config.PromoPath())
		if err != nil || st.Current == nil {
			t.Fatal(st, err)
		}
		return *st.Current
	}
	if p := step(now, time.Time{}); p.Active(now) || p.Factor != 2 || !p.Notified {
		t.Fatalf("announced: %+v", p)
	}
	if p := step(now.Add(time.Hour), now); p.Confirmed != promo.ByRatio || !p.Active(now) {
		t.Fatalf("ratio changed: %+v", p)
	}
	page = "3x usage until January 9, 2027"
	page += " " // another address
	if p := step(now.Add(13*time.Hour), time.Time{}); p.Factor != 2 {
		t.Fatalf("running promo replaced: %+v", p)
	}
}

// A pace set by hand (BP_RATIO) must not distort the burn window.
func TestBurnUsesMeasuredRatio(t *testing.T) {
	testEnv(t, "free", nil, nil)
	now := time.Now()
	r := plan.Result{U7: 0.05, H7: 160, M5: 300}
	k := plan.Defaults()
	k.Ratio = 0.05
	if b := burn(r, now, k); b.Need != 17 { // nothing measured: (0.9-0.05)/0.05
		t.Fatalf("fallback: %+v", b)
	}
	if err := events.SaveMeasured(config.RegimePath(), events.Measured{R: 0.125, Confirmed: true, Updated: now}); err != nil {
		t.Fatal(err)
	}
	if b := burn(r, now, k); b.Need != 6.8 {
		t.Fatalf("measured: %+v", b)
	}
}
