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

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
)

// fakeRouter serves the szmelc-router shapes seen live (2026-12-27).
type fakeRouter struct {
	status  string  // totals status
	used    float64 // fraction of rpd used
	fail    bool    // chat answers HTTP 500
	chats   atomic.Int32
	prompts []string
	pins    []string // X-Freellm-Fallback/-Forever of each chat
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
			f.pins = append(f.pins, r.Header.Get("X-Freellm-Fallback")+"/"+r.Header.Get("X-Freellm-Forever"))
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
		"stopped":  func() { _ = e.SetRouter(e.Cfg.Router, false) },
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
		if v, _ := e.RouterGuard(context.Background(), e.Cfg.Router); v != "hold" {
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
	if v, why := e.RouterGuard(context.Background(), e.Cfg.Router); v != "ok" {
		t.Fatalf("hold file gated the router lane: %s", why)
	}
	// a failed run leaves the lane at once (no retry loop every tick)
	f.fail = true
	if _, err := e.RouterRun(context.Background(), e.Cfg.Router, q("T-0004", "via-router")); err == nil {
		t.Fatal("want the HTTP 500")
	}
	last = rt.sets[len(rt.sets)-1]
	if !strings.HasPrefix(last, "T-0004 status=todo assignee= tags=autopilot,via-router-failed |") {
		t.Fatalf("failed set: %s", last)
	}
	if e.Cfg.Router.takes(Task{ID: "T-0004", Kind: "task", Status: "todo", Tags: []string{"autopilot", "via-router-failed"}}) {
		t.Fatal("a failed task is still on the lane")
	}
	if _, err := e.RouterRun(context.Background(), e.Cfg.Router, priv); err == nil {
		t.Fatal("private task sent to the router")
	}
}

func TestProviderLanes(t *testing.T) {
	f := filepath.Join(t.TempDir(), "autopilot.json")
	for bad, want := range map[string]string{
		`{"provider_lanes": [{"name": "GLM", "provider": "zai"}]}`:                                             "slug",
		`{"provider_lanes": [{"name": "glm"}]}`:                                                                "provider must be set",
		`{"provider_lanes": [{"name": "glm", "provider": "zai"}, {"name": "glm", "provider": "zai"}]}`:         "twice",
		`{"provider_lanes": [{"name": "glm", "provider": "zai", "tags": ["via-router"]}]}`:                     "already routes",
		`{"provider_lanes": [{"name": "glm", "provider": "zai", "enabled": true, "hold": 0.99, "kill": 0.5}]}`: "hold <= kill",
	} {
		_ = os.WriteFile(f, []byte(bad), 0o644)
		if _, err := LoadConfig(f); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	_ = os.WriteFile(f, []byte(`{"router_lane": {"url": "http://r/v1"}, "provider_lanes": [{"name": "glm", "provider": "zai", "enabled": true}]}`), 0o644)
	c, err := LoadConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	g := c.Providers[0]
	if g.URL != "http://r/v1" || g.Model != "zai" || g.Assignee != "router-glm" || !slices.Equal(g.Tags, []string{"autopilot-glm"}) ||
		g.Hold != 0.9 || g.Kill != 0.98 || g.Max != 1 || g.Timeout != "5m" || !filepath.IsAbs(g.OutDir) {
		t.Fatalf("inherit: %+v", g)
	}
	if r, err := c.RouterLane("glm"); err != nil || r.Name != "glm" {
		t.Fatalf("RouterLane glm: %v", err)
	}
	if r, err := c.RouterLane(""); err != nil || r.Name != "" {
		t.Fatalf("RouterLane default: %v", err)
	}
	if _, err := c.RouterLane("nope"); err == nil {
		t.Fatal("RouterLane nope")
	}

	// a tick: the glm lane takes autopilot-glm, meters the zai row, stops on its own key
	q := func(id string, tags ...string) Task {
		return Task{ID: id, Kind: "task", Status: "todo", Title: "say hello " + id, Tags: append([]string{"autopilot"}, tags...)}
	}
	e, rt, fr := routerEngine(t, q("T-0011", "autopilot-glm"), q("T-0012", "via-router"))
	e.Cfg.Router.Enabled = false
	glm := Router{Name: "glm", Provider: "google", Enabled: true}.inherit(e.Cfg.Router) // fake meter only has a google row
	e.Cfg.Providers = []Router{glm}
	if e.Cfg.LaneOf(q("T-0011", "autopilot-glm")) != "router:glm" || e.Cfg.LaneOf(q("T-0012", "via-router")) == "router:glm" {
		t.Fatal("LaneOf: autopilot-glm → router:glm")
	}
	if !e.routerOn() {
		t.Fatal("routerOn with only a provider lane")
	}
	e.routerTick(context.Background(), rt.tasks)
	if fr.chats.Load() != 1 || !strings.HasPrefix(fr.prompts[0], "google|") || !strings.Contains(fr.prompts[0], "T-0011") {
		t.Fatalf("chats=%d prompts=%q", fr.chats.Load(), fr.prompts)
	}
	last := rt.sets[len(rt.sets)-1]
	if !strings.HasPrefix(last, "T-0011 ") || !strings.Contains(last, "tags=autopilot,verify,via-router-done") {
		t.Fatalf("set: %v", rt.sets)
	}
	if !strings.Contains(rt.sets[0], "assignee=router-glm") {
		t.Fatalf("claim: %v", rt.sets)
	}
	if !e.St.Has("router/glm.last") {
		t.Fatal("no router-glm/last")
	}
	// pinned: a provider lane forbids fallback, router_lane does not
	if len(fr.pins) != 1 || fr.pins[0] != "off/on" {
		t.Fatalf("provider lane headers: %q", fr.pins)
	}
	if _, err := e.RouterRun(context.Background(), e.Cfg.Router, q("T-0012", "via-router")); err != nil || fr.pins[1] != "/" {
		t.Fatalf("router_lane must not be pinned: %v %q", err, fr.pins)
	}
	zai := glm
	zai.Provider = "zai"
	if _, err := e.RouterRun(context.Background(), zai, q("T-0013", "autopilot-glm")); err == nil || !strings.Contains(err.Error(), "not by provider zai") {
		t.Fatalf("answer from another provider accepted: %v", err)
	}
	_ = e.SetRouter(glm, false)
	if !e.St.Has("router/glm.stopped") || e.St.Has("router/stopped") {
		t.Fatal("stop must be per lane")
	}
	if v, _ := e.RouterGuard(context.Background(), glm); v != "hold" {
		t.Fatal("stopped glm lane not held")
	}
	if v, _ := e.RouterGuard(context.Background(), Router{Name: "x", Provider: "zai", Hold: 0.9, Kill: 0.98}); v != "hold" {
		t.Fatal("unknown meter row must hold")
	}
}

// The tick never runs a router request itself: it starts the router unit and
// goes on to the guard, so a slow lane cannot delay a hold or a kill.
func TestTickDetachesRouter(t *testing.T) {
	task := Task{ID: "T-0001", Kind: "task", Status: "todo", Title: "say hello", Tags: []string{"autopilot", "via-router"}}
	e, rt, f := routerEngine(t, task)
	u := e.Units.(*fakeUnits)
	u.running = []string{"ap-t-0009.service"}
	e.Budget = fakeBudget(plan.Result{U5: 0.99, U7: 0.5, Src: "live"})
	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.chats.Load() != 0 {
		t.Fatal("the tick ran a router request itself")
	}
	if len(u.detached) != 1 || !slices.Equal(u.detached[0], []string{RouterUnit, "router", "tick"}) {
		t.Fatalf("detached: %v", u.detached)
	}
	if !slices.Contains(u.stopped, "ap-t-0009.service") {
		t.Fatalf("kill did not stop the worker: %v", u.stopped)
	}
	u.running = append(u.running, RouterUnit+".service") // still busy → not started twice
	if err := e.Tick(context.Background()); err != nil || len(u.detached) != 1 {
		t.Fatalf("detached again: %v %v", u.detached, err)
	}
	// the unit's pass runs the lanes, the Claude hold does not stop them
	if err := e.RouterTick(context.Background()); err != nil || f.chats.Load() != 1 {
		t.Fatalf("router tick: chats=%d err=%v sets=%v", f.chats.Load(), err, rt.sets)
	}
	_ = e.SetRouter(e.Cfg.Router, false) // lanes off → no unit
	e.Cfg.Router.Enabled = false
	u.running = nil
	if err := e.Tick(context.Background()); err != nil || len(u.detached) != 1 {
		t.Fatalf("detached with the lanes off: %v %v", u.detached, err)
	}
}
