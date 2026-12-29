package autopilot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/gpulease"
)

// Another program's model in use pauses the run; it resumes once that model
// was idle for `yield` or is gone, and stayed so for resume_after.
func TestLocalYieldsToOtherModel(t *testing.T) {
	e, clk, _, l, _, _ := healEngine(t)
	ctx := context.Background()
	own := GPUModel{Name: e.Cfg.Local.Model, Expires: "a"}
	models := []GPUModel{own}
	e.Loaded = func(context.Context) ([]GPUModel, error) { return models, nil }
	tick := func(d time.Duration) {
		t.Helper()
		clk.add(d)
		if err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tick(0)
	if len(l.stops) != 0 {
		t.Fatalf("yielded to its own model: %v", l.stops)
	}
	models = []GPUModel{{Name: "other:q6", Expires: "b"}}
	tick(time.Minute)
	if !slices.Equal(l.stops, []string{"loc-1"}) || row(t, e, "loc-1").Status != "paused" {
		t.Fatalf("other model: stops %v row %+v", l.stops, row(t, e, "loc-1"))
	}
	models[0].Expires = "c" // used again
	tick(9 * time.Minute)
	if v, err := e.LocalStatus(ctx); err != nil || v.Gate.Open || v.Gate.Reason != "model:other:q6" {
		t.Fatalf("status %+v %v", v, err)
	}
	tick(9 * time.Minute) // 9 min idle: still held
	if len(l.resumes) != 0 {
		t.Fatal("resumed while the other model was in use")
	}
	tick(61 * time.Second) // idle for yield, last held back 61 s ago
	if !slices.Equal(l.resumes, []string{"loc-1"}) {
		t.Fatalf("idle other model: resumes %v", l.resumes)
	}

	models = []GPUModel{{Name: "other:q6", Expires: "d"}} // back again, then unloaded
	tick(5 * time.Minute)
	models = nil
	tick(30 * time.Second)
	if len(l.stops) != 2 || len(l.resumes) != 1 {
		t.Fatalf("not debounced: stops %v resumes %v", l.stops, l.resumes)
	}
	tick(31 * time.Second)
	if len(l.resumes) != 2 || len(l.starts) != 0 {
		t.Fatalf("other model gone: resumes %v starts %d", l.resumes, len(l.starts))
	}
}

func TestLocalYieldOffOrUnknown(t *testing.T) {
	e, _, _, _, _, _ := healEngine(t)
	ctx := context.Background()
	e.Loaded = func(context.Context) ([]GPUModel, error) { return nil, errors.New("down") }
	if !e.localGate(ctx, true).Open {
		t.Error("an ollama that does not answer closed the gate")
	}
	e.Loaded = func(context.Context) ([]GPUModel, error) { return []GPUModel{{Name: "other", Expires: "x"}}, nil }
	if e.localGate(ctx, false).Open || e.St.Has("local/foreign") {
		t.Error("a look must see the other model and write nothing")
	}
	e.Loaded = func(context.Context) ([]GPUModel, error) {
		return []GPUModel{{Name: "qwen3-embedding:0.6b", Expires: "x"}}, nil
	}
	if !e.localGate(ctx, true).Open {
		t.Error("yielded to an embedding model")
	}
	e.Loaded = func(context.Context) ([]GPUModel, error) { return []GPUModel{{Name: "other", Expires: "x"}}, nil }
	e.Cfg.Local.Yield = "0"
	if !e.localGate(ctx, true).Open {
		t.Error(`yield "0" still yields`)
	}
}

// A lease on another model, held or only waited for, pauses the run at once;
// one on the lane's model does not.
func TestLocalYieldsToLease(t *testing.T) {
	e, clk, _, l, _, _ := healEngine(t)
	ctx := context.Background()
	leases := []gpulease.Entry{{Model: e.Cfg.Local.Model, Owner: "wrapi ollama-qwen", Holding: true}}
	e.Leases = func() []gpulease.Entry { return leases }
	tick := func(d time.Duration) {
		t.Helper()
		clk.add(d)
		if err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tick(0)
	if len(l.stops) != 0 {
		t.Fatalf("yielded to a lease on its own model: %v", l.stops)
	}
	leases = append(leases, gpulease.Entry{Owner: "python3 ab.py", Since: clk.now()})
	tick(time.Minute)
	if v, err := e.LocalStatus(ctx); err != nil || v.Gate.Open || v.Gate.Reason != "lease:python3 ab.py" {
		t.Fatalf("status %+v %v", v, err)
	}
	if !slices.Equal(l.stops, []string{"loc-1"}) || row(t, e, "loc-1").Status != "paused" {
		t.Fatalf("lease waited for: stops %v row %+v", l.stops, row(t, e, "loc-1"))
	}
	leases = nil
	tick(30 * time.Second)
	if len(l.resumes) != 0 {
		t.Fatal("not debounced")
	}
	tick(31 * time.Second)
	if !slices.Equal(l.resumes, []string{"loc-1"}) {
		t.Fatalf("lease gone: resumes %v", l.resumes)
	}
}

func TestLoadedModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"name":"cpu:1","size_vram":0},{"name":"a/b:q4","size_vram":5,"expires_at":"2026-12-29T17:55:58+01:00"}]}`))
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)
	got, err := loadedModels(context.Background())
	if err != nil || !slices.Equal(got, []GPUModel{{Name: "a/b:q4", Expires: "2026-12-29T17:55:58+01:00"}}) {
		t.Fatalf("%+v %v", got, err)
	}
}
