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
)

// TagRouterDone marks a task the router lane did (the daily review spot-checks these).
const TagRouterDone = "via-router-done"

// TagRouterFailed marks a task whose router run failed (it left the lane).
const TagRouterFailed = "via-router-failed"

// LaneRouter is the router lane (see LaneOf).
const LaneRouter = "router"

// Router is the router lane config ("router_lane").
type Router struct {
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
}

func (r Router) check() error {
	if !r.Enabled {
		return nil
	}
	if _, err := time.ParseDuration(r.Timeout); err != nil {
		return fmt.Errorf("autopilot config: router_lane timeout: %w", err)
	}
	switch {
	case r.URL == "" || r.Model == "" || r.Assignee == "" || len(r.Tags) == 0:
		return errors.New("autopilot config: router_lane url, model, tags and assignee must be set")
	case !filepath.IsAbs(r.OutDir):
		return errors.New("autopilot config: router_lane out_dir must be absolute")
	case !(0 < r.Hold && r.Hold <= r.Kill && r.Kill <= 1):
		return errors.New("autopilot config: router_lane must satisfy 0 < hold <= kill <= 1")
	case r.Max < 1:
		return errors.New("autopilot config: router_lane max must be >= 1")
	}
	return nil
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

func (e *Engine) routerOn() bool { return e.Cfg.Router.Enabled && e.Router != nil }

// RouterGuard is the meter verdict: "ok", "hold" (no new runs) or "kill"
// (the lane stops itself), with why.
func (e *Engine) RouterGuard(ctx context.Context) (string, string) {
	r := e.Cfg.Router
	if e.St.Has("router/stopped") { // the Claude budget hold does not apply: the lane is outside it
		return "hold", "router lane stopped"
	}
	u, err := e.Router.Usage(ctx)
	if err != nil {
		return "hold", "meter: " + err.Error()
	}
	row, ok := u.Row(r.Provider)
	if !ok {
		return "hold", "meter: no provider " + r.Provider
	}
	used := row.Used()
	switch {
	case used >= r.Kill:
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

// routerTick is the lane's part of a tick: up to max synchronous runs while the guard is ok.
func (e *Engine) routerTick(ctx context.Context, tasks []Task) {
	if !e.routerOn() {
		return
	}
	n := 0
	for _, it := range e.Cfg.RouterQueue(tasks, e.St.scores()) {
		if n >= e.Cfg.Router.Max {
			break
		}
		v, why := e.RouterGuard(ctx)
		if v == "kill" {
			_ = e.St.Touch("router/stopped")
			e.St.Log("router lane KILL: %s → stopped", why)
			e.notify(ctx, "fail", "router lane stopped: "+why, "start|"+e.Cfg.Self+" autopilot router start")
		}
		if v != "ok" {
			e.St.Log("router lane hold: %s", why)
			return
		}
		if _, err := e.RouterRun(ctx, it.Task); err != nil {
			e.St.Log("router run %s FAILED: %v", it.ID, err)
		}
		n++
	}
}

// RouterRun runs one task on the router now and books the result. It does
// not check the guard (the tick does; `autopilot router run` is manual).
func (e *Engine) RouterRun(ctx context.Context, t Task) (string, error) {
	r := e.Cfg.Router
	if private(t) {
		return "", fmt.Errorf("%s is private: never sent to a router provider", t.ID)
	}
	text, err := e.Tasks.Show(ctx, t.ID)
	if err != nil {
		return "", err
	}
	body, _ := taskBody(text)
	prompt := fmt.Sprintf("You are a worker for a task board. Do this task and answer with the deliverable only, "+
		"as plain Markdown text. You cannot run commands, read files or browse.\n\nTask %s: %s\n\n%s", t.ID, t.Title, body)
	_ = e.Tasks.Set(ctx, t.ID, []string{"status=doing", "assignee=" + r.Assignee}, "router lane: started on "+r.Model)
	d, _ := time.ParseDuration(r.Timeout)
	rctx, cancel := context.WithTimeout(ctx, cmp.Or(d, 5*time.Minute))
	defer cancel()
	out, err := e.routerDo(rctx, t, prompt)
	if err != nil { // out of the lane at once: no retry loop; Claude (or a human) takes it
		e.St.Log("router failed %s: %v", t.ID, err)
		_ = e.Tasks.Set(ctx, t.ID, []string{"status=todo", "assignee=", "tags=" + strings.Join(e.routerRetag(t.Tags, TagRouterFailed), ",")},
			"router lane failed: "+clip(err.Error(), 200)+" → off the lane")
		return "", err
	}
	return out, nil
}

// routerDo is one request and its out file.
func (e *Engine) routerDo(ctx context.Context, t Task, prompt string) (string, error) {
	r, start := e.Cfg.Router, e.St.Now()
	rep, err := e.Router.Chat(ctx, r.Model, prompt, r.MaxTokens)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(r.OutDir, t.ID)
	out := filepath.Join(dir, fmt.Sprintf("%d.md", start.Unix()))
	doc := fmt.Sprintf("# %s: %s\n\nrouter lane, model %s, via %s, %s, %.1fs\n\n## Answer\n\n%s\n\n## Prompt\n\n%s\n",
		t.ID, t.Title, r.Model, cmp.Or(rep.Via, "?"), start.Format(time.DateTime), e.St.Now().Sub(start).Seconds(), rep.Text, prompt)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(out, []byte(doc), 0o644); err != nil {
		return "", err
	}
	_ = e.St.Put("router/last", t.ID+" "+cmp.Or(rep.Via, "?")+" "+out)
	e.St.Log("router done %s via %s → %s", t.ID, rep.Via, out)
	_ = e.Tasks.Log(ctx, t.ID, fmt.Sprintf("router done via %s: %s — out: %s", cmp.Or(rep.Via, r.Model), clip(rep.Text, 300), out))
	_ = e.Tasks.Set(ctx, t.ID, []string{"status=todo", "assignee=", "tags=" + strings.Join(e.routerRetag(t.Tags, TagVerify, TagRouterDone), ",")},
		"router done → Claude verifies")
	return out, nil
}

// routerRetag drops the lane tags (the task leaves the lane) and adds add.
func (e *Engine) routerRetag(tags []string, add ...string) []string {
	var out []string
	for _, g := range append(slices.Clone(tags), add...) {
		if !slices.Contains(e.Cfg.Router.Tags, g) && !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

// SetRouter turns starting router runs on or off (router/stopped).
func (e *Engine) SetRouter(on bool) error {
	if on {
		return e.St.Remove("router/stopped")
	}
	return e.St.Touch("router/stopped")
}
