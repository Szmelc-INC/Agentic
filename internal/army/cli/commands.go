package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Szmelc-INC/Agentic/internal/army/config"
	"github.com/Szmelc-INC/Agentic/internal/army/live"
	"github.com/Szmelc-INC/Agentic/internal/army/plan"
	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
	"github.com/Szmelc-INC/Agentic/internal/army/tui"
	"github.com/Szmelc-INC/Agentic/internal/army/ui"
)

func isTTY() bool { return term.IsTerminal(int(os.Stdout.Fd())) }

func workerArgs(e *env) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		if e.r.Workers == nil {
			_ = e.load()
		}
		var out []string
		for _, w := range e.r.Workers {
			out = append(out, w.Name+"\t"+w.Use)
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

// bucketArgs completes "WORKER[/KEY] BUCKET".
func bucketArgs(e *env) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if e.r.Workers == nil {
			_ = e.load()
		}
		var out []string
		switch len(args) {
		case 0:
			for _, w := range e.r.Workers {
				if len(w.Buckets) == 0 {
					continue
				}
				out = append(out, w.Name+"\t"+w.Use)
				if len(w.Keys) > 1 {
					for _, k := range w.Keys {
						out = append(out, w.Name+"/"+k)
					}
				}
			}
		case 1:
			name, _, _ := strings.Cut(args[0], "/")
			if w, ok := e.r.Find(name); ok {
				for _, b := range w.Buckets {
					out = append(out, b.Name)
					out = append(out, b.Models...)
				}
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

// ---------------------------------------------------------------- roster / show

func rosterCmd(e *env) *cobra.Command {
	var asJSON, all, builtin, sync, export bool
	var kind, tier, ollama, out string
	c := &cobra.Command{
		Use:     "roster",
		Aliases: []string{"ls", "workers"},
		Short:   "List the workers: kind, tier, scarce unit, window, speed, quality",
		Long: "List the workers. --sync looks up the Ollama models on disk and caches them as workers, so that\n" +
			"`army plan --only NAME` can size them (speed is estimated from the file size). --export does the\n" +
			"same and writes ROSTER.md and roster.json: every free resource with its capacity per day, from\n" +
			"claude-budget, this roster, wrapi, szmelc-router and Ollama. Neither calls a model.",
		Example: "  army roster\n  army roster --kind guest --all\n  army roster --sync\n  army roster --export --out ~/army\n  army roster --builtin > ~/.config/army/roster.toml   # start an overlay",
		Args:    cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if builtin {
				fmt.Print(roster.DefaultTOML())
				return nil
			}
			if export {
				return e.export(c.Context(), ollama, out, asJSON)
			}
			if sync {
				if _, err := e.sync(c.Context(), ollama); err != nil {
					return err
				}
			}
			now := e.now()
			var ws []roster.Worker
			for _, w := range e.r.Workers {
				if (kind != "" && w.Kind != kind) || (tier != "" && w.Tier != tier) {
					continue
				}
				if ok, _ := w.Usable(now, e.loc); !ok && !all {
					continue
				}
				if w.Tier == "skip" && !all && tier == "" {
					continue
				}
				ws = append(ws, w)
			}
			if asJSON {
				return printJSON(ws)
			}
			var rows [][]string
			for _, w := range ws {
				q := "?"
				if w.Quality > 0 {
					q = fmt.Sprintf("%.0f%%", 100*w.Quality)
				}
				win := "-"
				if w.Window > 0 {
					win = roster.Short(int64(w.Window))
				}
				lat := "-"
				if w.Latency > 0 {
					lat = fmt.Sprintf("%.1fs", w.Latency)
				}
				priv := ""
				if w.Private {
					priv = e.st.Accent.Render("local")
				}
				rows = append(rows, []string{e.st.Bold.Render(w.Name), w.Kind, tierCell(e.st, w.Tier), statusCell(e.st, w, now, e.loc),
					limitsCell(w), win, lat, q, priv, e.st.Dim.Render(trim(w.Use, 60))})
			}
			fmt.Print(e.st.Table([]string{"worker", "kind", "tier", "status", "limits", "window", "latency", "quality", "data", "use"},
				rows, map[int]bool{5: true, 6: true, 7: true}))
			if !all {
				fmt.Println(e.st.Dim.Render("skip-tier and unusable workers hidden: --all shows them"))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	c.Flags().BoolVarP(&all, "all", "a", false, "include skip-tier, broken, locked and signed-out workers")
	c.Flags().BoolVar(&builtin, "builtin", false, "print the built-in roster TOML (a start for your overlay)")
	c.Flags().BoolVar(&sync, "sync", false, "first refresh the workers made from the Ollama models on disk")
	c.Flags().BoolVar(&export, "export", false, "refresh, then write ROSTER.md and roster.json (with --json also print it)")
	c.Flags().StringVar(&out, "out", live.OutDir(), "directory for --export (env ARMY_ROSTER_DIR)")
	c.Flags().StringVar(&ollama, "ollama", "http://127.0.0.1:11434", "Ollama base URL")
	_ = c.MarkFlagDirname("out")
	c.MarkFlagsMutuallyExclusive("builtin", "sync", "export")
	c.Flags().StringVar(&kind, "kind", "", "only this kind: local|api|guest|cli")
	c.Flags().StringVar(&tier, "tier", "", "only this tier: strong|mass|short|skip")
	_ = c.RegisterFlagCompletionFunc("kind", fixed("local", "api", "guest", "cli"))
	_ = c.RegisterFlagCompletionFunc("tier", fixed("strong", "mass", "short", "skip"))
	return c
}

// sync refreshes the discovered workers and reloads the roster with them.
func (e *env) sync(ctx context.Context, ollama string) ([]live.Model, error) {
	models, err := live.Models(ctx, ollama)
	if err != nil {
		return nil, fmt.Errorf("ollama: %w", err)
	}
	if _, err := live.Sync(config.DiscoveredPath(), models); err != nil {
		return models, err
	}
	e.r, err = roster.LoadWith(e.cfg.Roster, config.DiscoveredPath())
	return models, err
}

func (e *env) export(ctx context.Context, ollama, dir string, asJSON bool) error {
	hours, err := live.LocalHours()
	if err != nil {
		return err
	}
	models, merr := e.sync(ctx, ollama) // Ollama down: the last known workers stay, the export names the error
	d := live.Collect(ctx, live.Options{Roster: e.r, Models: models, ModelsErr: merr, LocalHours: hours, Now: e.now()})
	dir = config.Expand(dir)
	if err := d.Write(dir); err != nil {
		return err
	}
	if asJSON {
		return printJSON(d)
	}
	fmt.Printf("%d entries, %d gaps, %d source errors → %s\n", len(d.Entries), len(d.Gaps), len(d.SourceErrors), filepath.Join(dir, "ROSTER.md"))
	return nil
}

func fixed(v ...string) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return v, cobra.ShellCompDirectiveNoFileComp
	}
}

func tierCell(s ui.Styles, t string) string {
	switch t {
	case "strong":
		return s.Accent.Bold(true).Render(t)
	case "skip":
		return s.Dim.Render(t)
	}
	return s.Silver.Render(t)
}

func statusCell(s ui.Styles, w roster.Worker, now time.Time, loc *time.Location) string {
	if ok, why := w.Usable(now, loc); !ok {
		return s.Danger.Render(trim(why, 24))
	}
	if w.Status == "flaky" || w.Status == "untested" {
		return s.Silver.Render(w.Status)
	}
	if w.Cost == "paid" {
		return s.Danger.Render("paid")
	}
	return s.Accent.Render("ok")
}

func limitsCell(w roster.Worker) string {
	if w.LimitsUnknown {
		return "cap unknown"
	}
	if w.Unlimited() {
		return "none found"
	}
	seen := map[string]int{}
	var order []string
	for _, b := range w.Buckets {
		for _, l := range b.Limits {
			lab := l.Label()
			if seen[lab] == 0 {
				order = append(order, lab)
			}
			seen[lab]++
		}
	}
	var parts []string
	for _, lab := range order {
		if n := seen[lab]; n > 1 {
			parts = append(parts, fmt.Sprintf("%d×%s", n, lab))
		} else {
			parts = append(parts, lab)
		}
	}
	keys := ""
	if len(w.Keys) > 1 {
		keys = fmt.Sprintf(" ×%d keys", len(w.Keys))
	}
	return strings.Join(parts, ", ") + keys
}

func trim(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func showCmd(e *env) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:               "show WORKER",
		Short:             "Everything about one worker: buckets, limits, keys, notes",
		Example:           "  army show gemini\n  army show mercury --json",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: workerArgs(e),
		RunE: func(_ *cobra.Command, args []string) error {
			w, ok := e.r.Find(args[0])
			if !ok {
				return &exitError{ExitUsage, fmt.Sprintf("no worker %q (army roster --all)", args[0])}
			}
			if asJSON {
				return printJSON(w)
			}
			md := tui.WorkerMarkdown(w)
			if isTTY() && !e.noColor && ui.ColorWanted() {
				wd := 100
				if cols, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
					wd = min(110, cols-2)
				}
				if out, err := tui.RenderMarkdown(md, e.cfg.Colors, wd); err == nil {
					fmt.Print(out)
					return nil
				}
			}
			fmt.Print(md)
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return c
}

// ---------------------------------------------------------------- status

func quotaCmd(e *env) *cobra.Command {
	var asJSON, all bool
	c := &cobra.Command{
		Use:               "quota [WORKER]",
		Aliases:           []string{"st", "ledger"},
		Short:             "The shared ledger: used / limit per key and bucket, resets, refusals",
		Example:           "  army quota\n  army quota gemini --all\n  army quota --json | jq '.[] | select(.state != \"room\")'",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: workerArgs(e),
		RunE: func(_ *cobra.Command, args []string) error {
			only := ""
			if len(args) == 1 {
				only = args[0]
				if _, ok := e.r.Find(only); !ok {
					return &exitError{ExitUsage, fmt.Sprintf("no worker %q", only)}
				}
			}
			st, err := e.view()
			if err != nil {
				return err
			}
			now := e.now()
			rows := st.Rows(e.r, only, now, e.loc)
			if asJSON {
				return printJSON(rows)
			}
			fmt.Print(StatusTable(e.st, rows, now, all || only != ""))
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	c.Flags().BoolVarP(&all, "all", "a", false, "also show untouched limits")
	return c
}

// StatusTable renders ledger rows; untouched rows are folded unless all.
func StatusTable(s ui.Styles, rows []quota.Row, now time.Time, all bool) string {
	var out [][]string
	hidden := 0
	for _, r := range rows {
		if !all && r.Used == 0 && r.State == "room" {
			hidden++
			continue
		}
		used := fmt.Sprintf("%d/%d", r.Used, r.Max)
		gauge := s.Gauge(r.Pct, -1, 12)
		left := strconv.FormatInt(r.Remaining, 10)
		if r.Max == 0 {
			used, gauge, left = strconv.FormatInt(r.Used, 10), s.Dim.Render("no cap known"), "?"
		}
		when := "in " + plan.Dur(r.Resets.Sub(now))
		if r.State == "exhausted" {
			when = "closed " + plan.Dur(r.Closed.Sub(now))
		}
		out = append(out, []string{s.Bold.Render(r.Worker), r.Key, r.Bucket, r.Limit, used, gauge, left, when, s.State(r.State)})
	}
	var b strings.Builder
	if len(out) == 0 {
		b.WriteString(s.Dim.Render("nothing spent in the current windows") + "\n")
	} else {
		b.WriteString(s.Table([]string{"worker", "key", "bucket", "limit", "used", "", "left", "resets", "state"}, out, map[int]bool{4: true, 6: true}))
	}
	if hidden > 0 {
		b.WriteString(s.Dim.Render(fmt.Sprintf("%d untouched limit(s) with full room hidden: --all", hidden)) + "\n")
	}
	return b.String()
}

// ---------------------------------------------------------------- take / free / mark / reset

// target resolves "WORKER[/KEY]" and "BUCKET|MODEL".
func (e *env) target(spec, bucket string) (roster.Worker, string, roster.Bucket, error) {
	name, key, _ := strings.Cut(spec, "/")
	w, ok := e.r.Find(name)
	if !ok {
		return w, "", roster.Bucket{}, &exitError{ExitUsage, fmt.Sprintf("no worker %q (army roster --all)", name)}
	}
	if key != "" && !w.HasKey(key) {
		return w, "", roster.Bucket{}, &exitError{ExitUsage, fmt.Sprintf("%s has no key %q (keys: %s)", name, key, strings.Join(w.Keys, ","))}
	}
	if bucket == "" {
		if len(w.Buckets) == 1 {
			return w, key, w.Buckets[0], nil
		}
		var names []string
		for _, b := range w.Buckets {
			names = append(names, b.Name)
		}
		if len(names) == 0 {
			return w, key, roster.Bucket{}, &exitError{ExitUsage, name + " has no quota buckets: nothing to take"}
		}
		return w, key, roster.Bucket{}, &exitError{ExitUsage, fmt.Sprintf("%s: which bucket? %s", name, strings.Join(names, ", "))}
	}
	b, ok := w.Bucket(bucket)
	if !ok {
		return w, key, b, &exitError{ExitUsage, fmt.Sprintf("%s has no bucket or model %q", name, bucket)}
	}
	return w, key, b, nil
}

func bucketArg(args []string) string {
	if len(args) > 1 {
		return args[1]
	}
	return ""
}

func takeCmd(e *env) *cobra.Command {
	var reqs, toks int64
	var asJSON, wait bool
	var maxWait time.Duration
	c := &cobra.Command{
		Use:   "take WORKER[/KEY] [BUCKET|MODEL]",
		Short: "Ask the ledger for room and spend it; prints the key to use",
		Long: "take checks every limit of the bucket (requests/day, tokens/minute, …) and spends the\n" +
			"request only if all of them have room. Without /KEY it picks the key with the most room\n" +
			"and prints it on stdout, so scripts rotate keys for free.\n\n" +
			"Exit codes: 0 granted · 3 no room now (stderr: until when) · 4 the request can never pass.",
		Example: "  key=$(army take gemini gemini-3.8-flash) || exit\n" +
			"  army take gemma31-api gemma-4-31b-it --tokens 12000 --wait --max-wait 5m\n" +
			"  army take chatgpt --json",
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: bucketArgs(e),
		RunE: func(_ *cobra.Command, args []string) error {
			w, key, b, err := e.target(args[0], bucketArg(args))
			if err != nil {
				return err
			}
			if wait && maxWait == 0 {
				maxWait = 24 * time.Hour
			}
			deadline := e.now().Add(maxWait)
			for {
				var d quota.Decision
				var chosen string
				err := quota.Update(e.cfg.Ledger, func(st *quota.State) ([]quota.Event, error) {
					if _, err := st.AtomicImport(e.cfg.AtomicLedger, e.r, e.now(), e.loc); err != nil {
						fmt.Fprintln(os.Stderr, "army: warning:", err)
					}
					now := e.now()
					chosen = key
					if chosen == "" {
						chosen = pickKey(st, w, b, reqs, toks, now, e.loc)
					}
					var ev quota.Event
					d, ev = st.Take(w, chosen, b, reqs, toks, now, e.loc)
					return []quota.Event{ev}, nil
				})
				if err != nil {
					return err
				}
				if d.OK || d.Never || !wait || !d.Until.Before(deadline) {
					return takeResult(e, d, w, chosen, b, asJSON)
				}
				sleep := time.Until(d.Until) + 500*time.Millisecond
				fmt.Fprintf(os.Stderr, "army: %s: waiting %s (%s)\n", w.Name, plan.Dur(sleep), d.Reason)
				time.Sleep(sleep)
			}
		},
	}
	c.Flags().Int64VarP(&reqs, "requests", "n", 1, "requests this call spends")
	c.Flags().Int64VarP(&toks, "tokens", "t", 0, "input tokens this call carries (for tokens/minute and tokens/day limits)")
	c.Flags().BoolVarP(&wait, "wait", "w", false, "sleep until there is room (up to --max-wait, default 24h)")
	c.Flags().DurationVar(&maxWait, "max-wait", 0, "longest wait with --wait")
	c.Flags().BoolVar(&asJSON, "json", false, "print the decision as JSON")
	return c
}

// pickKey returns the key with room and the most of it (first key if none has room).
func pickKey(st *quota.State, w roster.Worker, b roster.Bucket, reqs, toks int64, now time.Time, loc *time.Location) string {
	best, bestScore := w.Keys[0], -1.0
	soonest, soonestKey := time.Time{}, w.Keys[0]
	for _, k := range w.Keys {
		d := st.Check(w, k, b, reqs, toks, now, loc)
		if !d.OK {
			if !d.Never && (soonest.IsZero() || d.Until.Before(soonest)) {
				soonest, soonestKey = d.Until, k
			}
			continue
		}
		score := 1.0
		for _, l := range b.Limits {
			if l.Per == "minute" {
				continue
			}
			e := st.Peek(w, k, b.Name, l, now, loc)
			score = min(score, float64(e.Limit-e.Used)/float64(e.Limit))
		}
		if score > bestScore {
			best, bestScore = k, score
		}
	}
	if bestScore < 0 {
		return soonestKey
	}
	return best
}

func takeResult(e *env, d quota.Decision, w roster.Worker, key string, b roster.Bucket, asJSON bool) error {
	if asJSON {
		out := struct {
			quota.Decision
			Worker string `json:"worker"`
			Key    string `json:"key"`
			Bucket string `json:"bucket"`
		}{d, w.Name, key, b.Name}
		if err := printJSON(out); err != nil {
			return err
		}
	} else if d.OK {
		fmt.Println(key)
	}
	switch {
	case d.OK:
		return nil
	case d.Never:
		return &exitError{ExitTooBig, d.Reason}
	}
	who := w.Name
	if len(w.Keys) > 1 {
		who += "/" + key
	}
	return &exitError{ExitNoRoom, fmt.Sprintf("%s %s: no room until %s (%s)", who, b.Name, d.Until.In(e.loc).Format("2006-01-02 15:04:05"), d.Reason)}
}

func freeCmd(e *env) *cobra.Command {
	var reqs, toks int64
	c := &cobra.Command{
		Use:               "free WORKER/KEY [BUCKET|MODEL]",
		Short:             "Give back a take whose call failed without being counted",
		Example:           "  army free openrouter-free free      # failed :free calls did not count",
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: bucketArgs(e),
		RunE: func(_ *cobra.Command, args []string) error {
			w, key, b, err := e.target(args[0], bucketArg(args))
			if err != nil {
				return err
			}
			if key == "" {
				if len(w.Keys) > 1 {
					return &exitError{ExitUsage, "free needs WORKER/KEY: which key was it?"}
				}
				key = w.Keys[0]
			}
			return quota.Update(e.cfg.Ledger, func(st *quota.State) ([]quota.Event, error) {
				return []quota.Event{st.Free(w, key, b, reqs, toks, e.now(), e.loc)}, nil
			})
		},
	}
	c.Flags().Int64VarP(&reqs, "requests", "n", 1, "requests to give back")
	c.Flags().Int64VarP(&toks, "tokens", "t", 0, "tokens to give back")
	return c
}

func markCmd(e *env) *cobra.Command {
	var retry time.Duration
	var until, reason string
	var daily bool
	c := &cobra.Command{
		Use:   "mark WORKER/KEY [BUCKET|MODEL]",
		Short: "Record a provider refusal (429): close the bucket until it resets",
		Long: "Read the 429, never guess: pass retryDelay as --retry-after, or --daily for a per-day\n" +
			"refusal (closes the bucket to the end of its day window and marks the day used up).",
		Example: "  army mark gemini/3 gemini-3.8-flash --daily --reason 'quotaValue 20'\n" +
			"  army mark gemma31-api/5 gemma-4-31b-it --retry-after 41s\n" +
			"  army mark chatgpt --until '2026-12-26 09:00' --reason 'prompt was not submitted x2'",
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: bucketArgs(e),
		RunE: func(_ *cobra.Command, args []string) error {
			w, key, b, err := e.target(args[0], bucketArg(args))
			if err != nil {
				return err
			}
			if key == "" {
				if len(w.Keys) > 1 {
					return &exitError{ExitUsage, "mark needs WORKER/KEY: which key was refused?"}
				}
				key = w.Keys[0]
			}
			now := e.now()
			var u time.Time
			switch {
			case retry > 0:
				u = now.Add(retry)
			case until != "":
				if u, err = roster.ParseUntil(until, e.loc); err != nil {
					return &exitError{ExitUsage, fmt.Sprintf("--until %q: want \"2006-01-02 15:04\"", until)}
				}
			case !daily:
				return &exitError{ExitUsage, "give --retry-after, --until or --daily"}
			}
			return quota.Update(e.cfg.Ledger, func(st *quota.State) ([]quota.Event, error) {
				return []quota.Event{st.Mark(w, key, b, u, daily, reason, now, e.loc)}, nil
			})
		},
	}
	c.Flags().DurationVar(&retry, "retry-after", 0, "close for this long (the 429's retryDelay)")
	c.Flags().StringVar(&until, "until", "", "close until this time (\"2006-01-02 15:04\")")
	c.Flags().BoolVar(&daily, "daily", false, "a per-day refusal: closed until the day window ends")
	c.Flags().StringVar(&reason, "reason", "", "what the provider said")
	return c
}

func resetCmd(e *env) *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:               "reset WORKER[/KEY] [BUCKET]",
		Short:             "Forget the ledger entries of a worker (or one key / bucket)",
		Example:           "  army reset chatgpt --yes",
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: bucketArgs(e),
		RunE: func(_ *cobra.Command, args []string) error {
			name, key, _ := strings.Cut(args[0], "/")
			if _, ok := e.r.Find(name); !ok {
				return &exitError{ExitUsage, fmt.Sprintf("no worker %q", name)}
			}
			if !yes {
				return &exitError{ExitUsage, "this forgets what was spent: add --yes"}
			}
			var n int
			err := quota.Update(e.cfg.Ledger, func(st *quota.State) ([]quota.Event, error) {
				var ev quota.Event
				n, ev = st.Reset(name, key, bucketArg(args), e.now())
				return []quota.Event{ev}, nil
			})
			if err == nil {
				fmt.Printf("%d entr%s forgotten\n", n, map[bool]string{true: "y", false: "ies"}[n == 1])
			}
			return err
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "really forget")
	return c
}

// ---------------------------------------------------------------- plan

func planCmd(e *env) *cobra.Command {
	var mo plan.MeasureOpts
	var o plan.Opts
	var promptFile, exts, only string
	var asJSON, all bool
	c := &cobra.Command{
		Use:   "plan PATH...",
		Short: "Size a bulk job: workers, pack size, requests, days and ETA",
		Long: "plan measures the input (items, p50/p90/max, tokens), then for every worker finds the\n" +
			"scarce unit, the pack size, the number of requests and how long the job takes with what\n" +
			"the ledger says is left. It recommends strong workers for the top items and the fastest\n" +
			"good worker for the mass (compute/ARMY.md §6).",
		Example: "  army plan ~/data/chunks --ext md --lang pl\n" +
			"  army plan items.jsonl --lines --levels 3 --deadline 12h\n" +
			"  army plan notes/ --private            # nothing may leave the machine\n" +
			"  army plan chats/ --prompt prompt.md --answer-tokens 600 --json",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if exts != "" {
				mo.Exts = strings.Split(exts, ",")
			}
			if only != "" {
				o.Only = strings.Split(only, ",")
				for _, n := range o.Only {
					if _, ok := e.r.Find(n); !ok {
						return &exitError{ExitUsage, fmt.Sprintf("--only: no worker %q", n)}
					}
				}
			}
			if promptFile != "" {
				b, err := os.ReadFile(promptFile)
				if err != nil {
					return err
				}
				o.PromptChars = len([]rune(string(b)))
			} else if !cmd.Flags().Changed("prompt-chars") {
				o.PromptChars = e.cfg.PromptChars
			}
			if !cmd.Flags().Changed("answer-tokens") {
				o.AnswerTokens = e.cfg.AnswerTokens
			}
			if !cmd.Flags().Changed("max-pack") {
				o.MaxPack = e.cfg.MaxPack
			}
			if !cmd.Flags().Changed("top-share") {
				o.TopShare = e.cfg.TopShare
			}
			o.Retry, o.MinQuality = e.cfg.RetryFactor, e.cfg.MinQuality
			cpt, ok := e.cfg.CharsPerToken[o.Lang]
			if !ok {
				return &exitError{ExitUsage, fmt.Sprintf("--lang %q: known: %s", o.Lang, strings.Join(langs(e.cfg), ", "))}
			}
			o.CPT = cpt
			in, err := plan.Measure(args, mo)
			if err != nil {
				return err
			}
			st, err := e.view()
			if err != nil {
				return err
			}
			p := plan.Make(in, o, e.r, st, e.now(), e.loc)
			if asJSON {
				return printJSON(p)
			}
			fmt.Print(PlanText(e.st, p, all))
			return nil
		},
	}
	f := c.Flags()
	f.BoolVar(&mo.Lines, "lines", false, "every non-empty line is one item (JSONL)")
	f.StringVar(&exts, "ext", "", "only files with these extensions (comma list)")
	f.BoolVar(&mo.Hidden, "hidden", false, "also read hidden files and directories")
	f.StringVar(&o.Lang, "lang", "code", "chars-per-token ratio: code|pl|en (config: chars_per_token)")
	f.IntVar(&o.PromptChars, "prompt-chars", 0, "prompt template size in characters (default from config)")
	f.StringVar(&promptFile, "prompt", "", "prompt template file (its size replaces --prompt-chars)")
	f.IntVar(&o.AnswerTokens, "answer-tokens", 0, "answer tokens per item (default from config)")
	f.IntVar(&o.Levels, "levels", 1, "passes over the items (L1, L2, …)")
	f.IntVar(&o.MaxPack, "max-pack", 0, "largest pack (default from config: 8 until proven)")
	f.Float64Var(&o.TopShare, "top-share", 0, "share of items for strong workers (default from config)")
	f.DurationVar(&o.Deadline, "deadline", 0, "the job must finish within this (e.g. 12h)")
	f.BoolVar(&o.Private, "private", false, "only workers where nothing leaves the machine")
	f.BoolVar(&o.AllowPaid, "paid", false, "also paid workers (ask the owner first)")
	f.BoolVar(&o.AllowUnknown, "allow-unknown", false, "plan on workers with unknown caps or quality")
	f.StringVar(&only, "only", "", "consider only these workers (comma list; includes untested ones)")
	f.BoolVarP(&all, "all", "a", false, "also list skipped workers and why")
	f.BoolVar(&asJSON, "json", false, "print JSON")
	_ = c.RegisterFlagCompletionFunc("lang", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return langs(e.cfg), cobra.ShellCompDirectiveNoFileComp
	})
	_ = c.RegisterFlagCompletionFunc("only", workerArgs(e))
	return c
}

func langs(c config.Config) []string {
	var out []string
	for k := range c.CharsPerToken {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// PlanText renders a plan for the terminal (shared with the TUI).
func PlanText(s ui.Styles, p plan.Plan, all bool) string {
	var b strings.Builder
	in := p.Input
	b.WriteString(s.Header.Render("input") + "  " + fmt.Sprintf("%s items · p50 %s · p90 %s · max %s chars · %s chars ≈ %s tokens (%s, %.1f chars/token)",
		num(int64(in.Items)), roster.Short(int64(in.P50)), roster.Short(int64(in.P90)), roster.Short(int64(in.Max)),
		roster.Short(in.Total), roster.Short(in.Tokens), in.Lang, in.CPT) + "\n")
	b.WriteString(s.Dim.Render(fmt.Sprintf("prompt %d chars · %d answer tokens/item · %d level(s) · retries ×%.2f · pack ≤ %d",
		p.Opts.PromptChars, p.Opts.AnswerTokens, p.Opts.Levels, p.Opts.Retry, p.Opts.MaxPack)) + "\n\n")

	var rows [][]string
	var skipped []string
	for _, o := range p.Options {
		if o.Skip != "" {
			skipped = append(skipped, fmt.Sprintf("%s: %s", o.Worker, o.Skip))
			continue
		}
		q := "?"
		if o.Quality > 0 {
			q = fmt.Sprintf("%.0f%%", 100*o.Quality)
		}
		quota := "∞"
		if o.Limited {
			quota = fmt.Sprintf("%s now, %s/day", num(o.Today), num(o.PerDay))
		}
		eta := plan.Dur(o.ETA)
		if !o.Feasible {
			eta = s.Danger.Render(eta)
		} else {
			eta = s.Accent.Render(eta)
		}
		warn := ""
		if len(o.Warnings) > 0 {
			warn = s.Silver.Render(fmt.Sprintf("⚠ %d", len(o.Warnings)))
		}
		rows = append(rows, []string{s.Bold.Render(o.Worker), o.Unit, strconv.Itoa(o.Pack), num(o.Requests), quota, plan.Dur(o.Wall), eta, q, warn})
	}
	if len(rows) > 0 {
		b.WriteString(s.Table([]string{"worker", "scarce unit", "pack", "requests", "quota", "work", "eta", "quality", ""}, rows,
			map[int]bool{2: true, 3: true, 5: true, 6: true, 7: true}))
	} else {
		b.WriteString(s.Danger.Render("no worker can take this job") + "\n")
	}

	b.WriteString("\n" + s.Header.Render("recommended") + "\n")
	if len(p.Recommend) == 0 {
		b.WriteString("  " + s.Danger.Render("nothing fits the rules") + "\n")
	}
	for _, a := range p.Recommend {
		b.WriteString(fmt.Sprintf("  %s %s items → %s, pack %d, %s requests, done in ~%s\n",
			s.Highlight.Render(a.Role), num(int64(a.Items)), s.Bold.Render(a.Worker), a.Pack, num(a.Requests), plan.Dur(a.ETA)))
	}
	for _, n := range p.Notes {
		b.WriteString("  " + s.Dim.Render("· "+n) + "\n")
	}

	rec := map[string]bool{}
	for _, a := range p.Recommend {
		rec[a.Worker] = true
	}
	var warns []string
	more := 0
	for _, o := range p.Options {
		if o.Skip != "" || len(o.Warnings) == 0 {
			continue
		}
		if !rec[o.Worker] && !all && len(p.Recommend) > 0 {
			more += len(o.Warnings)
			continue
		}
		warns = append(warns, s.Bold.Render(o.Worker)+": "+strings.Join(o.Warnings, s.Dim.Render(" · ")))
	}
	if len(warns) > 0 || more > 0 {
		b.WriteString("\n" + s.Header.Render("warnings") + "\n")
		for _, w := range warns {
			b.WriteString("  " + s.Silver.Render("⚠ ") + w + "\n")
		}
		if more > 0 {
			b.WriteString("  " + s.Dim.Render(fmt.Sprintf("%d more on workers not recommended: --all", more)) + "\n")
		}
	}

	b.WriteString("\n" + s.Header.Render("preflight") + "\n")
	for _, c := range p.Preflight {
		mark := s.Dim.Render("[ ]")
		if c.OK != nil {
			if *c.OK {
				mark = s.Accent.Render("[✓]")
			} else {
				mark = s.Danger.Render("[✗]")
			}
		}
		line := "  " + mark + " " + c.Text
		if c.Detail != "" {
			line += s.Dim.Render("  " + c.Detail)
		}
		b.WriteString(line + "\n")
	}
	if all && len(skipped) > 0 {
		b.WriteString("\n" + s.Header.Render("skipped") + "\n")
		for _, x := range skipped {
			b.WriteString("  " + s.Dim.Render(x) + "\n")
		}
	} else if len(skipped) > 0 {
		b.WriteString("\n" + s.Dim.Render(fmt.Sprintf("%d worker(s) skipped: --all says why", len(skipped))) + "\n")
	}
	return b.String()
}

func num(v int64) string {
	s := strconv.FormatInt(v, 10)
	if len(s) <= 3 {
		return s
	}
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}

// ---------------------------------------------------------------- preflight / events / config / tui

type check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

func preflightCmd(e *env) *cobra.Command {
	var asJSON bool
	var ollama string
	c := &cobra.Command{
		Use:     "preflight",
		Aliases: []string{"doctor"},
		Short:   "Free checks before a job: ledger, roster, ATOMIC import, Ollama, WRAPI",
		Long:    "preflight never spends a request: it reads files and asks Ollama which models are loaded.",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			var cs []check
			add := func(name string, ok bool, detail, fix string) { cs = append(cs, check{name, ok, detail, fix}) }

			add("roster", true, fmt.Sprintf("%d workers (overlay: %s)", len(e.r.Workers), existsWord(e.cfg.Roster)), "")
			if err := quota.Update(e.cfg.Ledger, func(*quota.State) ([]quota.Event, error) { return nil, nil }); err != nil {
				add("ledger", false, err.Error(), "check the path in `army config show`")
			} else {
				add("ledger", true, e.cfg.Ledger+" (locked and rewritten fine)", "")
			}
			if e.cfg.AtomicLedger == "" {
				add("atomic import", true, "off", "")
			} else if st, err := quota.Read(e.cfg.Ledger); err == nil {
				n, err := st.AtomicImport(e.cfg.AtomicLedger, e.r, e.now(), e.loc)
				if err != nil {
					add("atomic import", false, err.Error(), "fix or set atomic_ledger = \"\"")
				} else {
					add("atomic import", true, fmt.Sprintf("%s: %d bucket(s) closed now", existsWord(e.cfg.AtomicLedger), n), "")
				}
			}
			cl := http.Client{Timeout: 2 * time.Second}
			if resp, err := cl.Get(strings.TrimRight(ollama, "/") + "/api/ps"); err != nil {
				add("ollama", false, "not answering at "+ollama, "systemctl --user start ollama  (or: ollama serve)")
			} else {
				var ps struct {
					Models []struct {
						Name     string `json:"name"`
						SizeVRAM int64  `json:"size_vram"`
					} `json:"models"`
				}
				_ = json.NewDecoder(resp.Body).Decode(&ps)
				resp.Body.Close()
				var names []string
				for _, m := range ps.Models {
					names = append(names, fmt.Sprintf("%s (%.1f GB VRAM)", m.Name, float64(m.SizeVRAM)/1e9))
				}
				d := "answers; no model loaded (first call pays the cold load, ~95 s from HDD)"
				if len(names) > 0 {
					d = "loaded: " + strings.Join(names, ", ")
				}
				add("ollama", true, d, "")
			}
			if p, err := exec.LookPath("wrapi"); err != nil {
				add("wrapi", false, "not on PATH", "install WRAPI for guest drivers")
			} else {
				add("wrapi", true, p+" (driver status `ok` only means \"not cooling\")", "")
			}
			if asJSON {
				return printJSON(cs)
			}
			bad := 0
			for _, c := range cs {
				mark := e.st.Accent.Render("✓")
				if !c.OK {
					mark, bad = e.st.Danger.Render("✗"), bad+1
				}
				fmt.Printf(" %s %-14s %s\n", mark, c.Name, e.st.Dim.Render(c.Detail))
				if !c.OK && c.Fix != "" {
					fmt.Printf("   %s %s\n", e.st.Silver.Render("fix:"), c.Fix)
				}
			}
			if bad > 0 {
				return &exitError{ExitErr, ""}
			}
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	c.Flags().StringVar(&ollama, "ollama", "http://127.0.0.1:11434", "Ollama base URL")
	return c
}

func existsWord(p string) string {
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return p + " (none)"
}

func eventsCmd(e *env) *cobra.Command {
	var n int
	var asJSON bool
	var op string
	c := &cobra.Command{
		Use:     "events [WORKER]",
		Aliases: []string{"log"},
		Short:   "The last ledger events: take, deny, free, mark, reset",
		Example: "  army events -n 50\n  army events gemini --op deny",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			evs, err := quota.ReadEvents(quota.EventsPath(e.cfg.Ledger))
			if err != nil {
				return err
			}
			var sel []quota.Event
			for _, ev := range evs {
				if (len(args) == 1 && ev.Worker != args[0]) || (op != "" && ev.Op != op) {
					continue
				}
				sel = append(sel, ev)
			}
			if len(sel) > n {
				sel = sel[len(sel)-n:]
			}
			if asJSON {
				return printJSON(sel)
			}
			var rows [][]string
			for _, ev := range sel {
				what := ""
				if ev.Requests > 0 {
					what = fmt.Sprintf("%d req", ev.Requests)
				}
				if ev.Tokens > 0 {
					what += fmt.Sprintf(" %s tok", roster.Short(ev.Tokens))
				}
				rows = append(rows, []string{ev.Time.In(e.loc).Format("01-02 15:04:05"), opCell(e.st, ev.Op), ev.Worker, ev.Key, ev.Bucket,
					strings.TrimSpace(what), e.st.Dim.Render(trim(ev.Reason, 70))})
			}
			if len(rows) == 0 {
				fmt.Println(e.st.Dim.Render("no events yet"))
				return nil
			}
			fmt.Print(e.st.Table([]string{"time", "op", "worker", "key", "bucket", "spent", "reason"}, rows, nil))
			return nil
		},
	}
	c.Flags().IntVarP(&n, "lines", "n", 20, "how many events")
	c.Flags().StringVar(&op, "op", "", "only this op: take|deny|free|mark|reset")
	c.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	_ = c.RegisterFlagCompletionFunc("op", fixed("take", "deny", "free", "mark", "reset"))
	return c
}

func opCell(s ui.Styles, op string) string {
	switch op {
	case "take":
		return s.Accent.Render(op)
	case "deny", "mark":
		return s.Danger.Render(op)
	}
	return s.Silver.Render(op)
}

func configCmd(e *env) *cobra.Command {
	c := &cobra.Command{
		Use:   "config",
		Short: "Show the effective config, its path, or write a commented starter file",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return printJSON(e.cfg)
		},
	}
	c.AddCommand(&cobra.Command{
		Use:   "path",
		Short: "Print the config file path",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { fmt.Println(config.Path()); return nil },
	}, &cobra.Command{
		Use:   "show",
		Short: "Print the effective config as JSON",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return printJSON(e.cfg) },
	}, &cobra.Command{
		Use:   "init",
		Short: "Write a commented config with every default (never overwrites)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			p := config.Path()
			if _, err := os.Stat(p); err == nil {
				return &exitError{ExitErr, p + " exists: not overwriting"}
			}
			if err := os.MkdirAll(config.Dir(), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(config.Sample()), 0o644); err != nil {
				return err
			}
			fmt.Println("wrote", p)
			return nil
		},
	})
	return c
}

func tuiCmd(e *env) *cobra.Command {
	var render bool
	var size, keys string
	c := &cobra.Command{
		Use:   "tui",
		Short: "Live view: roster, ledger, plans (F1 help, : commands)",
		Example: "  army tui\n" +
			"  army tui --render --size 120x40 --keys tab,tab   # one plain frame, for tests",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			m := tui.New(e.deps())
			if render {
				var w, h int
				if n, err := fmt.Sscanf(size, "%dx%d", &w, &h); n != 2 || err != nil || w < 40 || h < 10 {
					return &exitError{ExitUsage, fmt.Sprintf("bad --size %q (want WxH, at least 40x10)", size)}
				}
				fmt.Print(tui.Render(m, w, h, splitKeys(keys)))
				return nil
			}
			if !isTTY() {
				return &exitError{ExitUsage, "stdout is not a terminal (use --render for one frame)"}
			}
			return tui.Run(m)
		},
	}
	c.Flags().BoolVar(&render, "render", false, "print one plain frame and exit (no terminal needed)")
	c.Flags().StringVar(&size, "size", "120x36", "frame size for --render")
	c.Flags().StringVar(&keys, "keys", "", "keys pressed before the frame (comma list: tab,down,enter,f1,:plan x,…)")
	return c
}

func (e *env) deps() tui.Deps {
	return tui.Deps{
		Cfg: e.cfg, Styles: e.st, Roster: e.r, Loc: e.loc, Now: e.now,
		View:     e.quietView,
		Status:   StatusTable,
		PlanText: PlanText,
	}
}

// TUIDeps loads the config and roster (default files and env) for a TUI that
// shows the army views inside its own frame.
func TUIDeps() (tui.Deps, error) {
	e := &env{now: time.Now}
	if err := e.load(); err != nil {
		return tui.Deps{}, err
	}
	return e.deps(), nil
}

func splitKeys(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}
