package autopilot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Szmelc-INC/Agentic-101/internal/budget/plan"
)

// fakeRouter serves the szmelc-router shapes seen live (2026-12-27).
type fakeRouter struct {
	status  string  // totals status
	used    float64 // fraction of rpd used
	fail    bool    // chat answers HTTP 500
	chats   atomic.Int32
	prompts []string
}

func (f *fakeRouter) serve(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/usage":
			_ = json.NewEncoder(w).Encode(map[string]any{"live": true,
				"totals": map[string]any{"name": "total", "status": f.status, "limits": map[string]float64{"rpd": 100},
					"remaining": map[string]float64{"rpd": 100 * (1 - f.used)}, "today": map[string]int{"requests": 3}},
				"providers": []map[string]any{{"name": "google", "status": "ok", "keys": 1, "limits": map[string]float64{}}}})
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "" {
				t.Error("the lane must never send a key")
			}
			var in struct {
				Model    string                     `json:"model"`
				Messages []struct{ Content string } `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.chats.Add(1)
			if f.fail {
				http.Error(w, "upstream down", http.StatusInternalServerError)
				return
			}
			f.prompts = append(f.prompts, in.Model+"|"+in.Messages[0].Content)
			w.Header().Set("X-Freellm-Routed-Via", "google/gemini-2.5-flash")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Hello from the router."}}],` +
				`"freellm_via":"google/gemini-2.5-flash","usage":{"total_tokens":-1}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func routerEngine(t *testing.T, tasks ...Task) (*Engine, *recTasks, *fakeRouter) {
	t.Helper()
	e, _ := engine(t, plan.Result{})
	f := &fakeRouter{status: "ok"}
	s := f.serve(t)
	e.Cfg.Router.Enabled, e.Cfg.Router.OutDir, e.Cfg.Router.Max = true, t.TempDir(), 2
	rt := &recTasks{tasks: tasks, shows: map[string]string{}}
	e.Tasks, e.Router = rt, HTTPRouter{URL: s.URL + "/v1"}
	return e, rt, f
}

func TestRouterConfig(t *testing.T) {
	r := DefaultConfig().Router
	if r.Enabled || r.URL != "http://127.0.0.1:8788/v1" || r.Model != "auto" || !slices.Equal(r.Tags, []string{"via-router"}) || r.Max != 1 {
		t.Fatalf("defaults: %+v", r)
	}
	f := filepath.Join(t.TempDir(), "autopilot.json")
	for bad, want := range map[string]string{
		`{"router_lane": {"enabled": true, "timeout": "x"}}`:            "timeout",
		`{"router_lane": {"enabled": true, "hold": 0.99, "kill": 0.5}}`: "hold <= kill",
		`{"router_lane": {"enabled": true, "out_dir": "rel"}}`:          "absolute",
	} {
		_ = os.WriteFile(f, []byte(bad), 0o644)
		if _, err := LoadConfig(f); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestRouterTick(t *testing.T) {
	q := func(id string, tags ...string) Task {
		return Task{ID: id, Kind: "task", Status: "todo", Title: "say hello " + id, Tags: append([]string{"autopilot"}, tags...)}
	}
	priv := q("T-0003", "via-router")
	priv.Vis = "private"
	e, rt, f := routerEngine(t, q("T-0001", "via-router"), q("T-0002"), priv)
	rt.shows["T-0001"] = "---\nid: T-0001\n---\nSay hello.\n"
	if e.Cfg.LaneOf(q("T-0001", "via-router")) != LaneRouter || e.Cfg.LaneOf(priv) == LaneRouter {
		t.Fatal("LaneOf: via-router public → router, private never")
	}
	e.routerTick(context.Background(), rt.tasks)
	if f.chats.Load() != 1 || !strings.HasPrefix(f.prompts[0], "auto|") || !strings.Contains(f.prompts[0], "Say hello.") {
		t.Fatalf("chats=%d prompts=%q", f.chats.Load(), f.prompts)
	}
	outs, _ := filepath.Glob(filepath.Join(e.Cfg.Router.OutDir, "T-0001", "*.md"))
	if len(outs) != 1 {
		t.Fatalf("out files: %v", outs)
	}
	b, _ := os.ReadFile(outs[0])
	if !strings.Contains(string(b), "Hello from the router.") || !strings.Contains(string(b), "google/gemini-2.5-flash") {
		t.Fatalf("out: %s", b)
	}
	last := rt.sets[len(rt.sets)-1]
	if !strings.Contains(last, "status=todo") || !strings.Contains(last, "tags=autopilot,verify,via-router-done") {
		t.Fatalf("set: %v", rt.sets)
	}
	if len(rt.logs) != 1 || !strings.Contains(rt.logs[0], "via google/gemini-2.5-flash") {
		t.Fatalf("logs: %v", rt.logs)
	}
	// guards: hold file, meter status, hold and kill fractions
	for name, set := range map[string]func(){
		"stopped":  func() { _ = e.SetRouter(false) },
		"cooldown": func() { f.status = "cooldown" },
		"used":     func() { f.used = 0.95 },
		"maxdaily": func() { e.Cfg.Router.MaxDaily = 3 },
	} {
		_ = e.St.Remove("hold", "router/stopped")
		f.status, f.used, e.Cfg.Router.MaxDaily = "ok", 0, 0
		set()
		before := f.chats.Load()
		e.routerTick(context.Background(), rt.tasks)
		if f.chats.Load() != before {
			t.Errorf("%s: a run started", name)
		}
		if v, _ := e.RouterGuard(context.Background()); v != "hold" {
			t.Errorf("%s: guard %s", name, v)
		}
	}
	_ = e.St.Remove("hold", "router/stopped")
	f.status, f.used, e.Cfg.Router.MaxDaily = "ok", 0.99, 0
	e.routerTick(context.Background(), rt.tasks)
	if !e.St.Has("router/stopped") {
		t.Fatal("kill: the lane did not stop itself")
	}
	// the Claude budget hold does not stop the lane (it runs outside that budget)
	_ = e.St.Remove("router/stopped")
	_ = e.St.Touch("hold")
	f.used = 0
	if v, why := e.RouterGuard(context.Background()); v != "ok" {
		t.Fatalf("hold file gated the router lane: %s", why)
	}
	// a failed run leaves the lane at once (no retry loop every tick)
	f.fail = true
	if _, err := e.RouterRun(context.Background(), q("T-0004", "via-router")); err == nil {
		t.Fatal("want the HTTP 500")
	}
	last = rt.sets[len(rt.sets)-1]
	if !strings.HasPrefix(last, "T-0004 status=todo assignee= tags=autopilot,via-router-failed |") {
		t.Fatalf("failed set: %s", last)
	}
	if e.Cfg.Router.takes(Task{ID: "T-0004", Kind: "task", Status: "todo", Tags: []string{"autopilot", "via-router-failed"}}) {
		t.Fatal("a failed task is still on the lane")
	}
	if _, err := e.RouterRun(context.Background(), priv); err == nil {
		t.Fatal("private task sent to the router")
	}
}
