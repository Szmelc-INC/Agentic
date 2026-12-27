package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/source"
)

func TestWatchKeys(t *testing.T) {
	e, _ := testEnv(t, "free", nil, nil)
	log := filepath.Join(t.TempDir(), "log")
	bin := filepath.Join(t.TempDir(), "notify")
	e.cfg.NotifyCmd = bin
	script := func(body string) {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ok := `printf '%s|%s|%s\n' "$2" "$6" "$(echo "$4" | tr '\n' ' ')" >> ` + log
	script(ok)
	rec := func(body string) {
		t.Helper()
		if err := source.Record([]byte(body), time.Now(), "", config.OAuthKeysPath()); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want int) {
		t.Helper()
		if n, err := e.watchKeys(false); err != nil || n != want {
			t.Fatalf("failed=%d err=%v", n, err)
		}
	}
	sent := func() string { b, _ := os.ReadFile(log); return string(b) }

	run(0) // no reading yet
	rec(`{"five_hour":{"utilization":1},"promo_credits":null}`)
	run(0) // seeds
	run(0)
	if sent() != "" {
		t.Fatalf("seeding must not announce: %q", sent())
	}
	rec(`{"five_hour":{"utilization":1,"bonus":2},"promo_credits":{"x":1}}`)
	script("exit 1")
	run(1) // retried next run
	script(ok)
	run(0)
	got := sent()
	for _, w := range []string{"possible promo (promo_credits set)", "New keys: five_hour.bonus, promo_credits.x", "|warn"} {
		if !strings.Contains(got, w) {
			t.Errorf("alert lacks %q: %q", w, got)
		}
	}
	if strings.Contains(got, `"x"`) || strings.Contains(got, ":1") {
		t.Errorf("values leaked: %q", got)
	}
	run(0)
	rec(`{"five_hour":null,"promo_credits":{"x":1}}`)
	run(0)
	rec(`{"five_hour":{"utilization":1,"bonus":2},"promo_credits":{"x":1}}`)
	run(0) // a non-promo key toggling is not announced
	rec(`{"five_hour":{"utilization":1,"bonus":2},"promo_credits":null}`)
	run(0) // back to null: re-armed silently
	rec(`{"five_hour":{"utilization":1,"bonus":2},"promo_credits":{"x":1}}`)
	run(0)
	if n := strings.Count(sent(), "\n"); n != 2 {
		t.Fatalf("want 2 alerts, got %d: %q", n, sent())
	}
}
