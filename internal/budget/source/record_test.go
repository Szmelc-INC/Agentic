package source

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordAppendsSampleAndKeys(t *testing.T) {
	dir := t.TempDir()
	samples := filepath.Join(dir, "sub", "oauth-samples.jsonl")
	keys := filepath.Join(dir, "oauth-keys.json")
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"five_hour":{"utilization":42.5,"resets_at":"2027-01-15T08:00:00Z"},` +
		`"seven_day":{"utilization":3,"resets_at":null},"extra_promo":{"factor":2},"promo_credits":null}`)
	for i := 0; i < 2; i++ {
		if err := Record(body, now, samples, keys); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(samples)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %d", len(lines))
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got["session"] != "oauth" || got["h5"] != 42.5 || got["ts"] != float64(now.Unix()) {
		t.Fatalf("bad sample %v", got)
	}
	if _, ok := got["d7"]; ok {
		t.Fatalf("window without resets_at must be skipped: %v", got)
	}
	kb, err := os.ReadFile(keys)
	if err != nil {
		t.Fatal(err)
	}
	var ks []string
	if err := json.Unmarshal(kb, &ks); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(ks, ","), "extra_promo.factor") {
		t.Fatalf("new fields must show up in keys: %v", ks)
	}
	if strings.Contains(string(kb), "42.5") {
		t.Fatal("keys file must not store values")
	}
	sb, err := os.ReadFile(SetPath(keys))
	if err != nil {
		t.Fatal(err)
	}
	var set []string
	if err := json.Unmarshal(sb, &set); err != nil {
		t.Fatal(err)
	}
	if strings.Join(set, ",") != "extra_promo,five_hour,seven_day" {
		t.Fatalf("set must list the non-null top-level keys only: %v", set)
	}
}

func TestRecordBadBodyWritesNothing(t *testing.T) {
	dir := t.TempDir()
	samples := filepath.Join(dir, "s.jsonl")
	if Record([]byte("not json"), time.Now(), samples, "") == nil {
		t.Fatal("want error")
	}
	if _, err := os.Stat(samples); !os.IsNotExist(err) {
		t.Fatal("no file expected")
	}
}
