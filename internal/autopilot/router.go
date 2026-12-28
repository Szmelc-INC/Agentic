package autopilot

// The router lane: queue tasks tagged with one of router_lane.tags run as one
// chat completion on a non-Claude provider through szmelc-router (an
// OpenAI-compatible server that holds every key, rotates them and falls back
// across providers). This is the tracer bullet of the provider-lane
// contract: a lane = {enabled, url, model, max, tags} + a usage meter read
// from the provider (router `GET /v1/usage`) + the hold/kill guards.
//
// v1 is text only: the answer is written to <out_dir>/<ID>/<epoch>.md and
// logged on the task; nothing is pushed, merged or closed. A finished task
// goes back to the Claude lane tagged `verify` (like the local lane). Runs
// are synchronous inside the tick (one request each, under router_lane
// timeout), at most `max` per tick. Private tasks never go there: every
// router provider is an outside site.
//
// Guards, before each run (the Claude budget hold does not apply): router/stopped, and the
// meter: the metered provider (router_lane.provider, or the totals row for
// model `auto`, where the router picks) must be status ok, below
// router_lane.max_daily requests today (0 = no own cap), and below
// router_lane.hold of every limit the router knows (limits/remaining).
// At router_lane.kill the lane stops itself (router/stopped) and notifies.
//
// State, under <state_dir>/router/: stopped, last (the last run, one line).
//
// Provider lanes ("provider_lanes", T-0213): more lanes of the same kind,
// each pinned to one router provider (GLM = zai, Gemini = google, wrapi, …)
// with its own tags (default autopilot-<name>), meter row, guard, assignee
// (default router-<name>) and state files <state_dir>/router/<name>.{stopped,last}. Empty
// fields inherit router_lane's (url, timeout, out_dir, hold, kill, …), so a
// lane is usually {name, provider, enabled}. Kind "zcode" lanes: zcodelane.go. The router holds and rotates
// the keys (per 429); the lane never sees one.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/zcode"
)

// TagRouterDone marks a task the router lane did (the daily review spot-checks these).
const TagRouterDone = "via-router-done"

// TagRouterFailed marks a task whose router run failed (it left the lane).
const TagRouterFailed = "via-router-failed"

// LaneRouter is the router lane (see LaneOf).
const LaneRouter = "router"

// Router is the router lane config ("router_lane").
type Router struct {
	Name      string   `json:"name"` // provider lanes only ("" = router_lane)
	Enabled   bool     `json:"enabled"`
	URL       string   `json:"url"`        // OpenAI base URL of szmelc-router (…/v1)
	Model     string   `json:"model"`      // "auto" (router picks) or a model/alias it lists
	Provider  string   `json:"provider"`   // provider the meter watches ("" = the totals row)
	Max       int      `json:"max"`        // runs per tick (synchronous)
	Tags      []string `json:"tags"`       // exact tags that route a queue task to the lane
	Timeout   string   `json:"timeout"`    // one request
	MaxTokens int      `json:"max_tokens"` // answer cap (0 = provider default)
	MaxDaily  int      `json:"max_daily"`  // own cap on today's requests of the metered row (0 = none)
	Hold      float64  `json:"hold"`       // used fraction of a router limit: no new runs
	Kill      float64  `json:"kill"`       // used fraction: the lane stops itself
	Assignee  string   `json:"assignee"`
	OutDir    string   `json:"out_dir"` // <out_dir>/<ID>/<epoch>.md

	// kind "zcode" only (zcodelane.go)
	Kind    string   `json:"kind"`     // "" = one chat completion on the router; "zcode" = an agent run that ends in a draft PR
	Cmd     string   `json:"cmd"`      // the zcode wrapper
	AuthCmd []string `json:"auth_cmd"` // prints the model key; empty = no auth, the lane holds
}

// ID is the lane's name in messages and state: "router" or "router-<name>".
func (r Router) ID() string {
	if r.Name == "" {
		return "router"
	}
	return "router-" + r.Name
}

// lane is the lane's LaneOf value.
func (r Router) lane() string {
	if r.Name == "" {
		return LaneRouter
	}
	return LaneRouter + ":" + r.Name
}

// key is a state file of the lane, all under router/ ("router/stopped", "router/glm.stopped").
func (r Router) key(f string) string {
	if r.Name == "" {
		return "router/" + f
	}
	return "router/" + r.Name + "." + f
}

// defaultModels are providers whose bare name is no model of the router: it
// answers "wrapi" from another provider even with the fallback off (2026-12-28).
var defaultModels = map[string]string{"wrapi": "wrapi/pool"}

// inherit fills a provider lane's empty fields from router_lane (base).
func (r Router) inherit(base Router) Router {
	if r.Kind == KindZcode {
		r.Provider, r.Model = cmp.Or(r.Provider, "zai"), cmp.Or(r.Model, zcode.DefaultModel)
		r.Timeout, r.Cmd = cmp.Or(r.Timeout, "45m"), cmp.Or(r.Cmd, zcode.DefaultBin)
	}
	r.URL, r.Timeout, r.OutDir = cmp.Or(r.URL, base.URL), cmp.Or(r.Timeout, base.Timeout), cmp.Or(r.OutDir, base.OutDir)
	r.Assignee = cmp.Or(r.Assignee, "router-"+r.Name)
	r.Model = cmp.Or(r.Model, defaultModels[r.Provider], r.Provider)
	r.Max, r.MaxTokens = cmp.Or(r.Max, base.Max), cmp.Or(r.MaxTokens, base.MaxTokens)
	r.Hold, r.Kill = cmp.Or(r.Hold, base.Hold), cmp.Or(r.Kill, base.Kill)
	if len(r.Tags) == 0 && r.Name != "" {
		r.Tags = []string{"autopilot-" + r.Name}
	}
	return r
}

func (r Router) check() error {
	if !r.Enabled {
		return nil
	}
	where := "router_lane"
	if r.Name != "" {
		where = "provider_lanes " + r.Name
	}
	if _, err := time.ParseDuration(r.Timeout); err != nil {
		return fmt.Errorf("autopilot config: %s timeout: %w", where, err)
	}
	switch {
	case r.URL == "" || r.Model == "" || r.Assignee == "" || len(r.Tags) == 0:
		return fmt.Errorf("autopilot config: %s url, model, tags and assignee must be set", where)
	case !filepath.IsAbs(r.OutDir):
		return fmt.Errorf("autopilot config: %s out_dir must be absolute", where)
	case !(0 < r.Hold && r.Hold <= r.Kill && r.Kill <= 1):
		return fmt.Errorf("autopilot config: %s must satisfy 0 < hold <= kill <= 1", where)
	case r.Max < 1:
		return fmt.Errorf("autopilot config: %s max must be >= 1", where)
	}
	return nil
}

// checkProviders validates provider_lanes: a unique slug name each, a provider, no tag shared with another lane.
func (c Config) checkProviders() error {
	seen, tags := map[string]bool{}, map[string]string{}
	for _, g := range c.Router.Tags {
		tags[g] = "router_lane"
	}
	for _, r := range c.Providers {
		ok := r.Name != "" && strings.Trim(r.Name, "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
		switch {
		case !ok:
			return fmt.Errorf("autopilot config: provider_lanes name %q must be a lowercase slug", r.Name)
		case seen[r.Name]:
			return fmt.Errorf("autopilot config: provider_lanes name %q twice", r.Name)
		case r.Provider == "":
			return fmt.Errorf("autopilot config: provider_lanes %s: provider must be set (the meter row)", r.Name)
		}
		if err := r.checkKind(); err != nil {
			return err
		}
		seen[r.Name] = true
		for _, g := range r.Tags {
			if o, dup := tags[g]; dup {
				return fmt.Errorf("autopilot config: provider_lanes %s: tag %s already routes to %s", r.Name, g, o)
			}
			tags[g] = r.Name
		}
		if err := r.check(); err != nil {
			return err
		}
	}
	return nil
}

// Routers is every router-kind lane: router_lane first, then provider_lanes.
func (c Config) Routers() []Router { return append([]Router{c.Router}, c.Providers...) }

// RouterLane is the router-kind lane named name ("" or "router" = router_lane).
func (c Config) RouterLane(name string) (Router, error) {
	for _, r := range c.Routers() {
		if r.Name == strings.TrimPrefix(name, "router-") || (name == "router" && r.Name == "") {
			return r, nil
		}
	}
	return Router{}, fmt.Errorf("no router lane %q (provider_lanes: %s)", name, strings.Join(c.providerNames(), ", "))
}

func (c Config) providerNames() []string {
	var out []string
	for _, r := range c.Providers {
		out = append(out, r.Name)
	}
	return out
}

// takes reports whether a queue task belongs to the router lane: an exact
// lane tag, never private, not claimed by someone else, not mid-run.
func (r Router) takes(t Task) bool {
	if !r.Enabled || t.Status == "doing" || private(t) || !hasAny(t.Tags, r.Tags) {
		return false
	}
	return t.Assignee == "" || t.Assignee == r.Assignee
}

// Counts is one window of the router's usage ledger.
type Counts struct {
	Requests int `json:"requests"`
	Tokens   int `json:"tokens"`
	Errors   int `json:"errors"`
}

// ProviderUsage is one row of `GET /v1/usage` (a provider, or the totals).
// Limits/Remaining are keyed by window (rpm, rpd, tpm, …) and only present
// when declared in the router config or reported by the provider.
type ProviderUsage struct {
	Name      string             `json:"name"`
	Status    string             `json:"status"` // ok | cooldown | limit | disabled | unavailable | no key
	Keys      int                `json:"keys"`
	Limits    map[string]float64 `json:"limits"`
	Remaining map[string]float64 `json:"remaining"`
	Today     Counts             `json:"today"`
	Hour      Counts             `json:"last_1h"`
}

// RouterUsage is the meter: the totals row and every provider.
type RouterUsage struct {
	Live      bool            `json:"live"`
	Totals    ProviderUsage   `json:"totals"`
	Providers []ProviderUsage `json:"providers"`
}

// Row is the metered row: the named provider, or the totals for "".
func (u RouterUsage) Row(provider string) (ProviderUsage, bool) {
	if provider == "" {
		return u.Totals, true
	}
	i := slices.IndexFunc(u.Providers, func(p ProviderUsage) bool { return p.Name == provider })
	if i < 0 {
		return ProviderUsage{}, false
	}
	return u.Providers[i], true
}

// Used is the largest used fraction over the limits the router knows (0 = none known).
func (p ProviderUsage) Used() float64 {
	var f float64
	for k, lim := range p.Limits {
		if rem, ok := p.Remaining[k]; ok && lim > 0 {
			f = max(f, 1-rem/lim)
		}
	}
	return f
}

// RouterReply is one answer.
type RouterReply struct {
	Text string
	Via  string // provider/model the router used
}

// RouterAPI is the provider-lane contract: one completion and the usage meter.
type RouterAPI interface {
	Chat(ctx context.Context, model, prompt string, maxTokens int) (RouterReply, error)
	Usage(ctx context.Context) (RouterUsage, error)
}

// HTTPRouter speaks to szmelc-router's OpenAI API. It sends no key: the router holds them.
type HTTPRouter struct {
	URL    string
	Client *http.Client
	Pin    bool // only the asked model: wait out its cooldowns (until ctx ends), never fall back to another provider
}

func (h HTTPRouter) do(req *http.Request, out any) (http.Header, error) {
	c := cmp.Or(h.Client, http.DefaultClient)
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("router %s: HTTP %d: %s", req.URL.Path, resp.StatusCode, clip(string(body), 200))
	}
	return resp.Header, json.Unmarshal(body, out)
}

// Chat posts one user message to /chat/completions.
func (h HTTPRouter) Chat(ctx context.Context, model, prompt string, maxTokens int) (RouterReply, error) {
	in := map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": prompt}}}
	if maxTokens > 0 {
		in["max_tokens"] = maxTokens
	}
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(h.URL, "/")+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return RouterReply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.Pin {
		req.Header.Set("X-Freellm-Fallback", "off")
		req.Header.Set("X-Freellm-Forever", "on")
	}
	var out struct {
		Via     string `json:"freellm_via"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	hdr, err := h.do(req, &out)
	if err != nil {
		return RouterReply{}, err
	}
	if len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return RouterReply{}, errors.New("router: empty answer")
	}
	return RouterReply{Text: out.Choices[0].Message.Content, Via: cmp.Or(out.Via, hdr.Get("X-Freellm-Routed-Via"))}, nil
}

// Usage reads GET /usage.
func (h HTTPRouter) Usage(ctx context.Context) (RouterUsage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(h.URL, "/")+"/usage", nil)
	if err != nil {
		return RouterUsage{}, err
	}
	var u RouterUsage
	_, err = h.do(req, &u)
	return u, err
}

func (e *Engine) routerOn() bool {
	return e.Router != nil && slices.ContainsFunc(e.Cfg.Routers(), func(r Router) bool { return r.Enabled })
}

// api is the lane's router client: e.Router for router_lane's URL, else a new client for the lane's own.
// Provider lanes are pinned: a fallback would spend another provider's quota.
func (e *Engine) api(r Router) RouterAPI {
	api := e.Router
	if r.URL != "" && r.URL != e.Cfg.Router.URL {
		api = HTTPRouter{URL: r.URL, Client: &http.Client{}}
	}
	if h, ok := api.(HTTPRouter); ok && r.Name != "" {
		h.Pin = true
		return h
	}
	return api
}

// RouterGuard is the meter verdict of lane r: "ok", "hold" (no new runs) or
// "kill" (the lane stops itself), with why.
func (e *Engine) RouterGuard(ctx context.Context, r Router) (string, string) {
	if e.St.Has(r.key("stopped")) { // the Claude budget hold does not apply: the lane is outside it
		return "hold", r.ID() + " lane stopped"
	}
	u, err := e.RouterMeter(ctx, r)
	return e.routerVerdict(r, u, err)
}

// RouterMeter is one usage reading for lane r.
func (e *Engine) RouterMeter(ctx context.Context, r Router) (RouterUsage, error) {
	if r.Kind == KindZcode {
		return e.zcodeUsage(ctx, r)
	}
	return e.api(r).Usage(ctx)
}

// routerVerdict judges one meter reading of lane r.
func (e *Engine) routerVerdict(r Router, u RouterUsage, err error) (string, string) {
	if err != nil {
		return "hold", "meter: " + err.Error()
	}
	if r.Provider == "wrapi" && slices.ContainsFunc(e.laneRuns(), func(l laneRun) bool { return l.Status == "active" }) {
		return "hold", "the wrapi lane runs (never two runs on one driver)"
	}
	row, ok := u.Row(r.Provider)
	if !ok {
		return "hold", "meter: no provider " + r.Provider
	}
	used := row.Used()
	switch {
	case used >= r.Kill && r.Kind != KindZcode: // a plan window resets by itself: hold, no human needed
		return "kill", fmt.Sprintf("%s used %.0f%% >= kill %.0f%%", cmp.Or(row.Name, "total"), used*100, r.Kill*100)
	case row.Status != "" && row.Status != "ok":
		return "hold", fmt.Sprintf("%s status %s", cmp.Or(row.Name, "total"), row.Status)
	case r.MaxDaily > 0 && row.Today.Requests >= r.MaxDaily:
		return "hold", fmt.Sprintf("%s today %d >= max_daily %d", cmp.Or(row.Name, "total"), row.Today.Requests, r.MaxDaily)
	case used >= r.Hold:
		return "hold", fmt.Sprintf("%s used %.0f%% >= hold %.0f%%", cmp.Or(row.Name, "total"), used*100, r.Hold*100)
	}
	return "ok", ""
}

// RouterUnit is the transient unit the router lanes run in. It is not an ap-*
// worker unit: the Claude kill never stops it and it takes no worker slot.
const RouterUnit = "szmelc-autopilot-router"

// routerKick starts RouterTick in its own unit unless it is still running. A
// router run is one synchronous request of up to its lane timeout (minutes):
// inside the oneshot tick it would hold the tick, so the hold/kill guard of
// the Claude workers would wait for it (the timer does not start a tick while
// the last one is still active).
// An agent lane (kind zcode) runs for up to an hour: it gets a unit of its own.
func (e *Engine) routerKick(ctx context.Context) {
	if e.Router == nil {
		return
	}
	kick := func(unit string, args ...string) {
		if e.Units.Active(ctx, unit+".service") {
			return
		}
		if err := e.Units.Detach(ctx, unit, args...); err != nil {
			e.St.Log("router lanes: start %s FAILED: %v", unit, err)
		}
	}
	chat := false
	for _, r := range e.Cfg.Routers() {
		switch {
		case !r.Enabled:
		case r.Kind == KindZcode:
			kick(RouterUnit+"-"+r.Name, "router", "tick", "--lane", r.Name)
		default:
			chat = true
		}
	}
	if chat {
		kick(RouterUnit, "router", "tick")
	}
}

// RouterTick is one pass of the router-kind lanes (`autopilot router tick`, in
// RouterUnit). A pass that finds another one running is a no-op.
func (e *Engine) RouterTick(ctx context.Context) error {
	if err := e.St.Init(); err != nil {
		return err
	}
	if !e.routerOn() || e.St.Has("stopped") {
		return nil
	}
	release, ok, err := e.St.lock("router/lock", false)
	if err != nil || !ok {
		return err
	}
	defer release()
	tasks, err := e.Tasks.List(ctx)
	if err != nil {
		return err
	}
	e.routerTick(ctx, tasks)
	return nil
}

// routerTick is the router-kind lanes' part of a tick: per enabled lane, up
// to max synchronous runs while its guard is ok. Each lane sees the task
// list as it was at the start of the tick; a task belongs to one lane only.
func (e *Engine) routerTick(ctx context.Context, tasks []Task) {
	if !e.routerOn() {
		return
	}
	scores := e.St.scores()
	for _, r := range e.Cfg.Routers() {
		if r.Enabled && r.Kind == "" {
			e.laneRouterTick(ctx, r, e.Cfg.rank(tasks, scores, false, r.lane()))
		}
	}
}

func (e *Engine) laneRouterTick(ctx context.Context, r Router, queue []Item) {
	n := 0
	for _, it := range queue {
		if n >= r.Max {
			break
		}
		v, why := e.RouterGuard(ctx, r)
		if v == "kill" {
			_ = e.St.Touch(r.key("stopped"))
			e.St.Log("%s lane KILL: %s → stopped", r.ID(), why)
			start := e.Cfg.Self + " autopilot router start"
			if r.Name != "" {
				start += " --lane " + r.Name
			}
			e.notify(ctx, "fail", r.ID()+" lane stopped: "+why, "start|"+start)
		}
		if v != "ok" {
			e.St.Log("%s lane hold: %s", r.ID(), why)
			return
		}
		if _, err := e.RouterRun(ctx, r, it.Task); err != nil {
			e.St.Log("%s run %s FAILED: %v", r.ID(), it.ID, err)
		}
		n++
	}
}

// RouterRun runs one task on lane r now and books the result. It does not
// check the guard (the tick does; `autopilot router run` is manual).
func (e *Engine) RouterRun(ctx context.Context, r Router, t Task) (string, error) {
	if private(t) {
		return "", fmt.Errorf("%s is private: never sent to a router provider", t.ID)
	}
	text, err := e.Tasks.Show(ctx, t.ID)
	if err != nil {
		return "", err
	}
	if r.Kind == KindZcode {
		return e.zcodeRun(ctx, r, t, text)
	}
	body, _ := taskBody(text)
	prompt := fmt.Sprintf("You are a worker for a task board. Do this task and answer with the deliverable only, "+
		"as plain Markdown text. You cannot run commands, read files or browse.\n\nTask %s: %s\n\n%s", t.ID, t.Title, body)
	_ = e.Tasks.Set(ctx, t.ID, []string{"status=doing", "assignee=" + r.Assignee}, r.ID()+" lane: started on "+r.Model)
	d, _ := time.ParseDuration(r.Timeout)
	rctx, cancel := context.WithTimeout(ctx, cmp.Or(d, 5*time.Minute))
	defer cancel()
	out, err := e.routerDo(rctx, r, t, prompt)
	if err != nil {
		e.routerFail(ctx, r, t, err)
		return "", err
	}
	return out, nil
}

// routerFail takes t off lane r at once: no retry loop; Claude (or a human) takes it.
func (e *Engine) routerFail(ctx context.Context, r Router, t Task, err error) {
	e.St.Log("%s failed %s: %s", r.ID(), t.ID, clip(err.Error(), 300))
	_ = e.Tasks.Set(ctx, t.ID, []string{"status=todo", "assignee=", "tags=" + strings.Join(routerRetag(r, t.Tags, TagRouterFailed), ",")},
		r.ID()+" lane failed: "+clip(err.Error(), 200)+" → off the lane")
}

// routerDo is one request and its out file.
func (e *Engine) routerDo(ctx context.Context, r Router, t Task, prompt string) (string, error) {
	start := e.St.Now()
	rep, err := e.api(r).Chat(ctx, r.Model, prompt, r.MaxTokens)
	if err != nil {
		return "", err
	}
	if r.Name != "" && rep.Via != "" && !strings.HasPrefix(rep.Via, r.Provider+"/") {
		return "", fmt.Errorf("answered by %s, not by provider %s", rep.Via, r.Provider)
	}
	dir := filepath.Join(r.OutDir, t.ID)
	out := filepath.Join(dir, fmt.Sprintf("%d.md", start.Unix()))
	doc := fmt.Sprintf("# %s: %s\n\n%s lane, model %s, via %s, %s, %.1fs\n\n## Answer\n\n%s\n\n## Prompt\n\n%s\n",
		t.ID, t.Title, r.ID(), r.Model, cmp.Or(rep.Via, "?"), start.Format(time.DateTime), e.St.Now().Sub(start).Seconds(), rep.Text, prompt)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(out, []byte(doc), 0o644); err != nil {
		return "", err
	}
	_ = e.St.Put(r.key("last"), t.ID+" "+cmp.Or(rep.Via, "?")+" "+out)
	e.St.Log("%s done %s via %s → %s", r.ID(), t.ID, rep.Via, out)
	_ = e.Tasks.Log(ctx, t.ID, fmt.Sprintf("%s done via %s: %s — out: %s", r.ID(), cmp.Or(rep.Via, r.Model), clip(rep.Text, 300), out))
	_ = e.Tasks.Set(ctx, t.ID, []string{"status=todo", "assignee=", "tags=" + strings.Join(routerRetag(r, t.Tags, TagVerify, TagRouterDone), ",")},
		r.ID()+" done → Claude verifies")
	return out, nil
}

// routerRetag drops lane r's tags (the task leaves the lane) and adds add.
func routerRetag(r Router, tags []string, add ...string) []string {
	var out []string
	for _, g := range append(slices.Clone(tags), add...) {
		if !slices.Contains(r.Tags, g) && !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

// SetRouter turns starting runs of lane r on or off (<lane>/stopped).
func (e *Engine) SetRouter(r Router, on bool) error {
	if on {
		return e.St.Remove(r.key("stopped"))
	}
	return e.St.Touch(r.key("stopped"))
}
