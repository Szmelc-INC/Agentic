package live

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/army/plan"
	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

const tags = `{"models":[
 {"name":"workhorse:latest","size":17741872134,"details":{"context_length":262144},"capabilities":["completion"]},
 {"name":"hf.co/Acme/Tiny-1B-GGUF:Q4_K_M","size":1073741824,"details":{"context_length":8192},"capabilities":["completion"]},
 {"name":"acme/a:b","size":10737418240,"details":{"context_length":131072},"capabilities":["completion","tools"]},
 {"name":"acme-a:b","size":10737418240,"details":{"context_length":131072},"capabilities":["completion"]},
 {"name":"embed:1b","size":639150858,"details":{"context_length":32768},"capabilities":["embedding"]}]}`

func models(t *testing.T) []Model {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			t.Errorf("unexpected call %s", r.URL)
		}
		_, _ = w.Write([]byte(tags))
	}))
	defer srv.Close()
	ms, err := Models(context.Background(), srv.URL+"/")
	if err != nil || len(ms) != 5 {
		t.Fatalf("%d models, %v", len(ms), err)
	}
	return ms
}

func synced(t *testing.T, overlay string) (roster.Roster, []Model) {
	t.Helper()
	ms, dir := models(t), t.TempDir()
	cache, over := filepath.Join(dir, "state", "discovered.json"), filepath.Join(dir, "roster.toml")
	if _, err := Sync(cache, ms); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(over, []byte(overlay), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := roster.LoadWith(over, cache)
	if err != nil {
		t.Fatal(err)
	}
	return r, ms
}

func TestDiscoveredWorkers(t *testing.T) {
	r, _ := synced(t, "")
	w, ok := r.Find("ollama-hf.co-acme-tiny-1b-gguf-q4_k_m")
	if !ok || w.Window != 8192 || w.Output != 2048 || w.Latency != minLatency || !w.Private || w.Status != "untested" {
		t.Fatalf("tiny: %v %+v", ok, w)
	}
	if b, ok := w.Bucket("hf.co/Acme/Tiny-1B-GGUF:Q4_K_M"); !ok || b.Name != "gpu" {
		t.Error("the exact tag does not find the bucket")
	}
	if w, _ := r.Covering("ollama:workhorse:latest"); w.Name != "qwen27-local" {
		t.Errorf("workhorse covered by %q, want the measured worker", w.Name)
	}
	if _, ok := r.Covering("ollama:embed:1b"); ok {
		t.Error("an embedding model became a worker")
	}
	a, _ := r.Covering("ollama:acme/a:b")
	b, _ := r.Covering("ollama:acme-a:b")
	if a.Name == "" || b.Name == "" || a.Name == b.Name || a.Window != maxWindow || a.Latency != 20 {
		t.Errorf("same slug: %+v / %+v", a, b)
	}
}

func TestOverlayBeatsDiscovery(t *testing.T) {
	r, _ := synced(t, `
[[worker]]
name = "tiny"
kind = "local"
covers = ["ollama:hf.co/Acme/Tiny-1B-GGUF:Q4_K_M"]
[[worker]]
name = "qwen27-local"
kind = "local"
disabled = true
`)
	if w, _ := r.Covering("ollama:hf.co/Acme/Tiny-1B-GGUF:Q4_K_M"); w.Name != "tiny" {
		t.Errorf("covered by %q", w.Name)
	}
	if w, ok := r.Covering("ollama:workhorse:latest"); ok {
		t.Errorf("a disabled worker came back as %q", w.Name)
	}
}

func TestPlanUsesDiscoveredOnlyByName(t *testing.T) {
	r, _ := synced(t, "")
	in := plan.FromSizes([]int{4000, 4000, 4000})
	o := plan.Opts{PromptChars: 1000, AnswerTokens: 200, Retry: 1, MaxPack: 1, MinQuality: 0.85, AllowUnknown: true, CPT: 4}
	name := "ollama-hf.co-acme-tiny-1b-gguf-q4_k_m"
	for _, op := range plan.Make(in, o, r, &quota.State{}, time.Now(), time.UTC).Options {
		if op.Worker == name && op.Skip != "untested" {
			t.Errorf("used without --only: %+v", op)
		}
		if op.Skip == "" && op.ETA <= 0 {
			t.Errorf("%s: ETA %v", op.Worker, op.ETA)
		}
	}
	o.Only = []string{name}
	p := plan.Make(in, o, r, &quota.State{}, time.Now(), time.UTC)
	if len(p.Options) != 1 || p.Options[0].Skip != "" || p.Options[0].Requests != 3 || p.Options[0].Wall <= 0 {
		t.Errorf("--only: %+v", p.Options)
	}
}

func TestCollect(t *testing.T) {
	r, ms := synced(t, "[[worker]]\nname = \"gemini\"\nkind = \"api\"\nkeys = [\"secret-a\", \"secret-b\"]\n"+
		"buckets = [{ name = \"b\", limits = [{ per = \"day\", unit = \"requests\", value = 20, src = \"429\" }] }]\n")
	out := map[string]string{
		"claude-budget plan --json":           `{"tier":"SLOW","agents":3,"u5":0.4,"u7":0.8,"h_to_7d_reset":48}`,
		"szmelc-router usage --json":          `{"providers":[{"name":"kilo","keys":-1,"status":"ok"},{"name":"google","keys":1,"status":"ok"},{"name":"newone","keys":1,"status":"ok","last_24h":{"requests":0,"errors":2}},{"name":"nokey","keys":0},{"name":"stub","keys":1}]}`,
		"szmelc-router providers list --json": `[{"name":"kilo","kind":"keyless"},{"name":"google","kind":"keyed"},{"name":"newone","kind":"keyed"},{"name":"nokey","kind":"keyed"}]`,
		"wrapi drivers --json":                `[{"id":"idle","wrapi":{"excluded":"not in the pool"}}]`,
		"wrapi drivers --rank --json":         `[{"site":"mercury","success":100,"recent":50,"good":["a|b"]},{"site":"fresh","success":90,"recent":10,"daily":7},{"site":"idle","excluded":"not in the pool"}]`,
		"wrapi cloud providers --all --json":  `not json`,
	}
	d := Collect(context.Background(), Options{Roster: r, Models: ms, LocalHours: 12, Now: time.Now(),
		Run: func(_ context.Context, argv ...string) ([]byte, error) {
			if s, ok := out[strings.Join(argv, " ")]; ok {
				return []byte(s), nil
			}
			return nil, errors.New("unexpected " + strings.Join(argv, " "))
		}})
	if len(d.SourceErrors) != 1 || d.SourceErrors["cloud"] == "" {
		t.Errorf("source errors: %v", d.SourceErrors)
	}
	by := map[string]Entry{}
	for _, e := range d.Entries {
		by[e.ID] = e
	}
	for id, want := range map[string]string{
		"claude-pro": "10% of 7d window/day (20% left, 2.0 d to reset)", "gemini": "40 req/day", "wrapi:fresh": "7 req/day",
		"gemma12-local": "~1.4K req/day of 11.9K tok (12 GPU h)", "router:kilo": "best effort per IP",
	} {
		if got := by[id].Capacity.Text; got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
	if by["router:google"].Use != "army: gemini (ok)" {
		t.Errorf("google: %+v", by["router:google"])
	}
	want := []string{"WRAPI driver `fresh` is in the pool", "router `newone`: all calls failing",
		"router providers usable now but not army workers (army cannot size them): `newone`"}
	if len(d.Gaps) != len(want) {
		t.Errorf("gaps: %q", d.Gaps)
	}
	for i := range min(len(want), len(d.Gaps)) {
		if !strings.HasPrefix(d.Gaps[i], want[i]) {
			t.Errorf("gap %d: %q, want %q", i, d.Gaps[i], want[i])
		}
	}
	dir := filepath.Join(t.TempDir(), "out")
	if err := d.Write(dir); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"ROSTER.md", "roster.json"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil || strings.Contains(string(b), "secret-") {
			t.Errorf("%s: %v, or it holds a key id", f, err)
		}
		if f == "ROSTER.md" && !strings.Contains(string(b), "| a/b |") {
			t.Error("a | inside a cell breaks the table")
		}
	}
}
