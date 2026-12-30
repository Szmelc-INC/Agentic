package live

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/army/config"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

// Capacity is what a resource gives per day, as text and (when known) numbers.
type Capacity struct {
	Requests *int64 `json:"requests,omitempty"`
	Tokens   *int64 `json:"tokens,omitempty"`
	Text     string `json:"text"`
	Src      string `json:"src"`
}

// Entry is one resource of the export.
type Entry struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Via      string   `json:"via"`
	Tier     string   `json:"tier,omitempty"`
	Status   string   `json:"status"`
	Health   string   `json:"health"`
	Capacity Capacity `json:"capacity_day"`
	Window   int      `json:"window,omitempty"`
	Latency  float64  `json:"latency_s,omitempty"`
	Quality  float64  `json:"quality,omitempty"`
	Cost     string   `json:"cost"`
	Private  bool     `json:"private"`
	Use      string   `json:"use"`
	Label    string   `json:"label,omitempty"`
	Keys     any      `json:"keys,omitempty"` // router: number of keys or "keyless", never key values
}

// Missing is a group of resources that lack a key or login.
type Missing struct {
	What  string   `json:"what"`
	Items []string `json:"items"`
	Note  string   `json:"note"`
}

// Doc is the whole export (roster.json).
type Doc struct {
	GeneratedAt   string            `json:"generated_at"`
	LocalGPUHours float64           `json:"local_gpu_hours"`
	SourceErrors  map[string]string `json:"source_errors"`
	Entries       []Entry           `json:"entries"`
	Gaps          []string          `json:"gaps"`
	Missing       []Missing         `json:"missing"`
	Untapped      []string          `json:"untapped_wrapi_drivers"`
	NeedsCard     []string          `json:"cloud_needs_card"`
	Legend        map[string]string `json:"src_legend"`
}

// Options steer Collect.
type Options struct {
	Roster     roster.Roster
	Models     []Model // Ollama models on disk
	ModelsErr  error
	LocalHours float64 // hours per day local models may use the GPU
	Now        time.Time
	Run        func(ctx context.Context, argv ...string) ([]byte, error) // nil = run the program
}

// OutDir is where the export goes: $ARMY_ROSTER_DIR or $XDG_DATA_HOME/wrapi-army.
func OutDir() string {
	if v := os.Getenv("ARMY_ROSTER_DIR"); v != "" {
		return v
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(config.Home(), ".local", "share")
	}
	return filepath.Join(data, "wrapi-army")
}

// LocalHours is the GPU time per day for local models: $ARMY_LOCAL_HOURS, else 12 (a guess).
func LocalHours() (float64, error) {
	v := os.Getenv("ARMY_LOCAL_HOURS")
	if v == "" {
		return 12, nil
	}
	h, err := strconv.ParseFloat(v, 64)
	if err != nil || !(h > 0 && h <= 24) {
		return 0, fmt.Errorf("ARMY_LOCAL_HOURS %q: want hours per day, 0-24", v)
	}
	return h, nil
}

func run(ctx context.Context, argv ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = 2 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			err = fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return out, nil
}

type (
	budget struct {
		Tier   string  `json:"tier"`
		Agents int     `json:"agents"`
		U5     float64 `json:"u5"`
		U7     float64 `json:"u7"`
		Hours7 float64 `json:"h_to_7d_reset"`
	}
	rank struct {
		Site      string   `json:"site"`
		Score     float64  `json:"score"`
		Success   float64  `json:"success"`
		Recent    int      `json:"recent"`
		Today     int      `json:"today"`
		Daily     int64    `json:"daily"`
		AvgMS     float64  `json:"avg_ms"`
		Good      []string `json:"good"`
		Cooldown  float64  `json:"cooldown_s"`
		Excluded  string   `json:"excluded"`
		LastError string   `json:"last_error"`
	}
	driver struct {
		ID    string `json:"id"`
		WrAPI struct {
			Excluded string `json:"excluded"`
			Label    string `json:"label"`
		} `json:"wrapi"`
	}
	calls struct {
		Requests int `json:"requests"`
		Errors   int `json:"errors"`
	}
	routerUsage struct {
		Providers []struct {
			Name   string `json:"name"`
			Keys   *int   `json:"keys"` // -1 = needs none
			Status string `json:"status"`
			Today  calls  `json:"today"`
			Day    calls  `json:"last_24h"`
		} `json:"providers"`
	}
	routerProvider struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	cloud struct {
		ID       string `json:"id"`
		Category string `json:"category"`
		Account  string `json:"account"`
		Status   string `json:"status"`
		Runs     string `json:"runs"`
		Limits   string `json:"limits"`
	}
)

// Collect asks every source (read-only, no provider probes) and merges the
// answers. A source that fails lands in SourceErrors; the rest still counts.
func Collect(ctx context.Context, o Options) Doc {
	if o.Run == nil {
		o.Run = run
	}
	d := Doc{GeneratedAt: o.Now.Format(time.RFC3339), LocalGPUHours: o.LocalHours, SourceErrors: map[string]string{},
		Entries: []Entry{}, Gaps: []string{}, Missing: []Missing{}, Untapped: []string{}, NeedsCard: []string{},
		Legend: map[string]string{"M": "measured", "429": "provider limit error", "DOC": "documented", "C": "computed",
			"G": "guessed", "?": "unknown"}}

	var (
		plan      *budget
		ranks     []rank
		drivers   []driver
		usage     routerUsage
		providers []routerProvider
		clouds    []cloud
		mu        sync.Mutex
		wg        sync.WaitGroup
	)
	get := func(name string, into any, argv ...string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := o.Run(ctx, argv...)
			if err == nil {
				err = json.Unmarshal(b, into)
			}
			if err != nil {
				mu.Lock()
				d.SourceErrors[name] = clip(err.Error(), 200)
				mu.Unlock()
			}
		}()
	}
	get("claude-budget", &plan, "claude-budget", "plan", "--json")
	get("wrapi-rank", &ranks, "wrapi", "drivers", "--rank", "--json")
	get("wrapi-drivers", &drivers, "wrapi", "drivers", "--json")
	get("router", &usage, "szmelc-router", "usage", "--json")
	get("router-providers", &providers, "szmelc-router", "providers", "list", "--json")
	get("cloud", &clouds, "wrapi", "cloud", "providers", "--all", "--json")
	wg.Wait()
	if o.ModelsErr != nil {
		d.SourceErrors["ollama"] = clip(o.ModelsErr.Error(), 200)
	}

	if plan != nil {
		days, left := max(plan.Hours7/24, 0.1), 1-plan.U7
		d.Entries = append(d.Entries, Entry{ID: "claude-pro", Kind: "subscription", Via: "claude-budget", Status: "ok",
			Health: fmt.Sprintf("u5 %.0f%%, u7 %.0f%%, tier %s, %d agents now", 100*plan.U5, 100*plan.U7, plan.Tier, plan.Agents),
			Capacity: Capacity{Src: "M (oauth)", Text: fmt.Sprintf("%.0f%% of 7d window/day (%.0f%% left, %.1f d to reset)",
				100*left/days, 100*left, days)},
			Cost: "subscription", Private: true,
			Use: "Design, decisions, review, important code. Everything else goes below."})
	}
	for _, w := range o.Roster.Workers {
		d.Entries = append(d.Entries, Entry{ID: w.Name, Kind: w.Kind, Via: "agentic army", Tier: w.Tier, Status: w.Status,
			Health: w.Until, Capacity: capacity(w, o.LocalHours), Window: w.Window, Latency: w.Latency, Quality: w.Quality,
			Cost: w.Cost, Private: w.Private, Use: w.Use})
	}
	d.wrapi(o.Roster, ranks, drivers)
	d.router(o.Roster, usage, providers)
	d.ollama(o)
	d.cloud(clouds)
	return d
}

// capacity is the daily room of a worker: its day and month limits over all keys.
func capacity(w roster.Worker, hours float64) Capacity {
	var req, tok float64
	var minute, srcs []string
	keys := float64(max(1, len(w.Keys)))
	for _, b := range w.Buckets {
		for _, l := range b.Limits {
			srcs = append(srcs, l.Src)
			v := float64(l.Value)
			switch l.Per {
			case "minute":
				minute = append(minute, fmt.Sprintf("≤%s %s/min", roster.Short(l.Value), l.Unit))
				continue
			case "month":
				v /= 30
			}
			if l.Unit == "tokens" {
				tok += v * keys
			} else {
				req += v * keys
			}
		}
	}
	c := Capacity{Requests: whole(req), Tokens: whole(tok)}
	var text []string
	if c.Requests != nil {
		text = append(text, roster.Short(*c.Requests)+" req/day")
	}
	if c.Tokens != nil {
		text = append(text, roster.Short(*c.Tokens)+" tok/day")
	}
	text = append(text, uniq(minute)...)
	switch {
	case len(text) > 0:
		c.Text, c.Src = strings.Join(text, ", "), strings.Join(uniq(srcs), "+")
		if keys > 1 {
			c.Src += fmt.Sprintf(", ×%.0f keys", keys)
		}
	case w.Kind == "local" && w.Latency > 0:
		n := 3600 / w.Latency * hours
		c = Capacity{Requests: whole(n), Tokens: whole(n * float64(w.RefTokens)), Src: "C+G",
			Text: fmt.Sprintf("~%s req/day of %s tok (%g GPU h)", roster.Short(int64(math.Round(n))), roster.Short(int64(w.RefTokens)), hours)}
	case w.LimitsUnknown:
		c.Text, c.Src = "cap unknown", "?"
	default:
		c.Text, c.Src = "no cap seen", "?"
	}
	return c
}

func (d *Doc) wrapi(r roster.Roster, ranks []rank, drivers []driver) {
	label, used := map[string]string{}, map[string]bool{}
	for _, v := range drivers {
		label[v.ID] = v.WrAPI.Label
	}
	for _, k := range ranks {
		used[k.Site] = k.Recent > 0 || k.Today > 0
		if !used[k.Site] && k.Excluded != "" {
			continue // never used and not in the pool: listed as untapped
		}
		ok := fmt.Sprintf("%g%% of %d", k.Success, k.Recent)
		score := "-"
		if k.Score != 0 {
			score = fmt.Sprintf("%g", k.Score)
		}
		e := Entry{ID: "wrapi:" + k.Site, Kind: "guest", Via: "wrapi", Status: "ok", Cost: "free", Label: label[k.Site],
			Health:   fmt.Sprintf("score %s, %s, today %d", score, ok, k.Today),
			Capacity: Capacity{Text: fmt.Sprintf("no cap seen (today %d)", k.Today), Src: "?"},
			Latency:  math.Round(k.AvgMS/100) / 10, Use: strings.Join(k.Good, ", ")}
		if strings.HasPrefix(k.Site, "ollama") {
			e.Kind, e.Private = "local", true
		}
		if k.Daily > 0 {
			e.Capacity = Capacity{Requests: &k.Daily, Text: fmt.Sprintf("%d req/day", k.Daily), Src: "M"}
		}
		if k.LastError != "" {
			e.Health += ", last error: " + clip(k.LastError, 60)
		}
		if k.Excluded != "" {
			e.Status = "excluded"
			e.Health += " (" + k.Excluded + ")"
		} else if k.Cooldown > 0 {
			e.Status = "cooldown"
		}
		d.Entries = append(d.Entries, e)

		_, known := r.Covering("wrapi:" + k.Site)
		switch {
		case k.Excluded == "" && !known:
			d.gap("WRAPI driver `%s` is in the pool (%s) but not in the army roster", k.Site, ok)
		case k.Excluded != "" && k.Recent >= 20 && k.Success >= 90:
			d.gap("WRAPI driver `%s` works (%s) but is excluded from the pool: %s", k.Site, ok, k.Excluded)
		case k.Excluded != "" && !known && k.Today >= 50:
			d.gap("WRAPI driver `%s` is busy (today %d, %s) but not an army worker", k.Site, k.Today, ok)
		}
	}
	for _, v := range drivers {
		if v.WrAPI.Excluded != "" && !used[v.ID] {
			d.Untapped = append(d.Untapped, v.ID)
		}
	}
	sort.Strings(d.Untapped)
}

func (d *Doc) router(r roster.Roster, u routerUsage, providers []routerProvider) {
	kinds := map[string]string{}
	for _, p := range providers {
		kinds[p.Name] = p.Kind
	}
	var outside, noKey []string
	for _, p := range u.Providers {
		kind, ok := kinds[p.Name]
		if !ok || p.Keys == nil {
			continue // an internal stub, not a provider
		}
		if *p.Keys == 0 {
			noKey = append(noKey, p.Name)
			continue
		}
		e := Entry{ID: "router:" + p.Name, Kind: "api", Via: "szmelc-router", Status: p.Status, Cost: "free", Keys: *p.Keys,
			Health:   fmt.Sprintf("%s, today %d req", kind, p.Today.Requests),
			Capacity: Capacity{Text: "see army row / provider tier", Src: "?"}}
		if kind == "local" {
			e.Kind, e.Private = "local", true
		}
		if *p.Keys < 0 {
			e.Keys, e.Capacity = "keyless", Capacity{Text: "best effort per IP", Src: "DOC"}
		}
		if p.Day.Errors > 0 {
			e.Health += fmt.Sprintf(", %d errors / %d requests in 24h", p.Day.Errors, p.Day.Requests)
		}
		if w, ok := r.Covering(e.ID); ok {
			e.Use = "army: " + w.Name + " (" + w.Status + ")"
		} else {
			outside = append(outside, p.Name)
		}
		d.Entries = append(d.Entries, e)
		if failing(p.Day) || failing(p.Today) {
			d.gap("router `%s`: all calls failing (24h %d errors / %d req, today %d/%d)", p.Name,
				p.Day.Errors, p.Day.Requests, p.Today.Errors, p.Today.Requests)
		}
	}
	if len(outside) > 0 {
		d.gap("router providers usable now but not army workers (army cannot size them): %s", ticks(outside))
	}
	if len(noKey) > 0 {
		d.Missing = append(d.Missing, Missing{"router API keys", noKey, "provider configured in szmelc-router but no key held"})
	}
}

func failing(c calls) bool { return c.Errors > 0 && c.Errors >= c.Requests }

func (d *Doc) ollama(o Options) {
	var loose []string
	for _, m := range o.Models {
		e := Entry{ID: "ollama:" + m.Name, Kind: "local", Via: "ollama", Status: "on disk", Cost: "free", Private: true,
			Health: fmt.Sprintf("%.1f GB", float64(m.Size)/1e9), Capacity: Capacity{Src: "G",
				Text: fmt.Sprintf("GPU-gated, one model at a time (≤%g h/day shared)", o.LocalHours)}}
		w, ok := o.Roster.Covering(e.ID)
		switch {
		case ok:
			e.Use = "army: " + w.Name + " (" + w.Status + ")"
		case !m.Chat():
			e.Use = "not a chat model: " + strings.Join(m.Capabilities, ", ")
		default:
			loose = append(loose, m.Name)
		}
		d.Entries = append(d.Entries, e)
	}
	if len(loose) > 0 {
		d.gap("ollama models on disk with no army worker: %s", ticks(loose))
	}
}

func (d *Doc) cloud(clouds []cloud) {
	for _, c := range clouds {
		if c.Account == "card" {
			d.NeedsCard = append(d.NeedsCard, c.ID)
		}
		if c.Status != "active" || (c.Account != "none" && c.Account != "account") {
			continue
		}
		e := Entry{ID: "cloud:" + c.ID, Kind: "cloud:" + c.Category, Via: "wrapi cloud", Status: "needs account",
			Health: c.Status, Capacity: Capacity{Text: c.Limits, Src: "DOC"}, Cost: "free", Use: c.Runs}
		if c.Account == "none" {
			e.Status = "no account needed"
		}
		d.Entries = append(d.Entries, e)
	}
}

func (d *Doc) gap(format string, a ...any) { d.Gaps = append(d.Gaps, fmt.Sprintf(format, a...)) }

// Write stores ROSTER.md and roster.json in dir, each replaced atomically.
func (d Doc) Write(dir string) error {
	b, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, "roster.json"), append(b, '\n')); err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, "ROSTER.md"), []byte(d.Markdown()))
}

// Markdown renders the export for reading.
func (d Doc) Markdown() string {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	var legend []string
	for _, k := range []string{"M", "429", "DOC", "C", "G", "?"} {
		legend = append(legend, k+" = "+d.Legend[k])
	}
	p("# ARMY roster: every free resource, capacity per day\n")
	p("Generated %s by `agentic army roster --export`; rerun to refresh. Jobs are sized by `agentic army plan`.\n", d.GeneratedAt)
	p("**Capacity per day.** API: requests/day × keys (+ tokens/day); month limits ÷ 30; per-minute caps shown as is. "+
		"Guest: measured daily cap, else `no cap seen` with today's count. Local: 3600 / latency × %g GPU hours, shared by "+
		"all local models (one at a time). Cloud: the provider's free tier as documented. Source tags: %s.\n",
		d.LocalGPUHours, strings.Join(legend, ", "))
	for _, g := range [][2]string{
		{"claude-budget", "Claude subscription"},
		{"agentic army", "Army workers (agentic army)"},
		{"wrapi", "WRAPI drivers (live pool)"},
		{"szmelc-router", "szmelc-router providers (key held or keyless)"},
		{"ollama", "Local models on disk (ollama)"},
		{"wrapi cloud", "Free cloud, compute and hosting (no card)"},
	} {
		var rows []Entry
		for _, e := range d.Entries {
			if e.Via == g[0] {
				rows = append(rows, e)
			}
		}
		if len(rows) == 0 {
			continue
		}
		p("## %s (%d)\n", g[1], len(rows))
		p("| id | kind | status | capacity/day | src | health | use |\n|---|---|---|---|---|---|---|")
		for _, e := range rows {
			id, kind, status := cell(e.ID), cell(e.Kind), cell(e.Status)
			if e.Private {
				id += " 🔒"
			}
			if e.Tier != "" {
				kind += " / " + e.Tier
			}
			if e.Cost != "free" && e.Cost != "subscription" {
				status += " **" + cell(e.Cost) + "**"
			}
			p("| %s | %s | %s | %s | %s | %s | %s |", id, kind, status, cell(e.Capacity.Text), cell(e.Capacity.Src),
				cell(e.Health), clip(cell(e.Use), 90))
		}
		p("")
	}
	p("## Gaps (army roster vs live sources)\n")
	for _, g := range d.Gaps {
		p("- %s", g)
	}
	if len(d.Gaps) == 0 {
		p("- none")
	}
	p("\n## Missing logins / keys\n")
	for _, m := range d.Missing {
		p("- %s (%s): %s", m.What, m.Note, strings.Join(m.Items, ", "))
	}
	if n := len(d.Untapped); n > 0 {
		p("- WRAPI drivers never used and not in the pool (%d): `wrapi drivers catalog --category account` says what each "+
			"needs. Full list in roster.json.", n)
	}
	if len(d.NeedsCard) > 0 {
		p("- Cloud offers that need a card (= money): %s", strings.Join(d.NeedsCard, ", "))
	}
	if len(d.SourceErrors) > 0 {
		p("\n## Source errors\n")
		var names []string
		for k := range d.SourceErrors {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			p("- %s: %s", k, cell(d.SourceErrors[k]))
		}
	}
	return b.String()
}

func cell(s string) string { return strings.NewReplacer("|", "/", "\r", "", "\n", " ").Replace(s) }

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func ticks(xs []string) string { return "`" + strings.Join(xs, "`, `") + "`" }

func uniq(xs []string) []string {
	xs = slices.Clone(xs)
	slices.Sort(xs)
	return slices.Compact(xs)
}

func whole(x float64) *int64 {
	n := int64(math.Round(x))
	if n == 0 {
		return nil
	}
	return &n
}
