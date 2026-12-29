package autopilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Limits are fractions (0..1) of the 5h and 7d windows.
type Limits struct {
	Spawn5         float64 `json:"spawn5"`           // no new regular workers; trickle phase starts
	Eco5           float64 `json:"eco5"`             // trickle phase drops to ECO
	Hold5          float64 `json:"hold5"`            // workers may only checkpoint and exit
	Kill5          float64 `json:"kill5"`            // stop every worker
	Hold7          float64 `json:"hold7"`            // same, 7d window
	Kill7          float64 `json:"kill7"`            //
	TrickleHold5   float64 `json:"trickle_hold5"`    // hold5 while only the trickle worker runs
	TrickleKill5   float64 `json:"trickle_kill5"`    // kill5 while only the trickle worker runs
	ResumeBelow5   float64 `json:"resume_below5"`    // u5 under this = the 5h window was reset
	Pause5         float64 `json:"pause5"`           // passed to the budget as BP_PAUSE5
	B5             float64 `json:"b5"`               // passed to the budget as BP_B5
	Ratio          float64 `json:"ratio"`            // passed as BP_RATIO; 0 = the budget's own default
	RatioUntil     string  `json:"ratio_until"`      // YYYY-MM-DD: ratio applies before this day ("" = always)
	RankWaitMin    int     `json:"rank_wait_min"`    // workers wait at most this long for the ranker
	CuratorEveryS  int     `json:"curator_every_s"`  // min seconds between curator runs
	RegulateEveryS int     `json:"regulate_every_s"` // pace regulator cadence (0 = off), see regulate.go
	Land5          float64 `json:"land5"`            // regulator: u5 to land on at the 5h reset
	Band5          float64 `json:"band5"`            // regulator: dead band around the landing target
	RegMaxWorkers  int     `json:"reg_max_workers"`  // regulator: highest ladder level has at most this many workers (0 = whole ladder)
	AutoPace       bool    `json:"auto_pace"`        // regulator: measured ratio + speedrun before allowance expires, see pace.go
	ReviewEveryS   int     `json:"review_every_s"`   // min seconds between daily review runs (0 = off)
	MaxAttempts    int     `json:"max_attempts"`     // runs without finishing before a task is blocked
	RuntimeMax     string  `json:"runtime_max"`      // systemd RuntimeMaxSec of a worker
	Nice           int     `json:"nice"`
	RunCost5       RunCost `json:"run_cost5"` // 5h share one worker run is expected to use, see engine.fit
}

// RunCost is the expected 5h share of one worker run by effort. Rough, meant
// to be tuned: the runs of 2026-12-26 used 0.01-0.25.
type RunCost struct {
	Low    float64 `json:"low"`
	Medium float64 `json:"medium"`
	High   float64 `json:"high"`
	Xhigh  float64 `json:"xhigh"`
}

func (r RunCost) of(effort string) float64 {
	switch effort {
	case "low":
		return r.Low
	case "high":
		return r.High
	case "xhigh", "max":
		return r.Xhigh
	}
	return r.Medium
}

// Models per mode (aliases the launcher understands).
type Models struct {
	High   string `json:"high"`
	Normal string `json:"normal"`
	Eco    string `json:"eco"`
}

// Commands are the external programs behind the built-in contracts.
type Commands struct {
	Tasks    string `json:"tasks"`    // sz-compatible task CLI
	Budget   string `json:"budget"`   // claude-budget
	Launcher string `json:"launcher"` // centrala
	Notify   string `json:"notify"`   // dc-notify-compatible; "" = silent
}

// Config is autopilot.json. Every field has a default; nothing personal is
// built in: wording for one owner belongs in PromptDir, tags in TopTags.
type Config struct {
	StateDir   string   `json:"state_dir"`
	PromptDir  string   `json:"prompt_dir"` // worker.md, trickle.md, curator.md, ranker.md override the built-ins
	Self       string   `json:"self"`       // how prompts, hooks and units call this tool
	Service    string   `json:"service"`    // systemd unit running `tick`
	Timer      string   `json:"timer"`
	Path       string   `json:"path"` // PATH of the tick and its workers
	Tag        string   `json:"tag"`  // tasks with this tag form the queue
	TopTags    []string `json:"top_tags"`
	Assignee   string   `json:"assignee"`    // name used to claim tasks
	MaxWorkers int      `json:"max_workers"` // `autopilot max N` overrides
	Mode       string   `json:"mode"`        // `autopilot mode X` overrides
	Worktrees  string   `json:"worktrees"`   // glob of a worker's git worktrees, {ID} = task id (what the worker prompt asks for)
	HoldAllow  []string `json:"hold_allow"`  // commands a worker may still run during a hold
	Models     Models   `json:"models"`
	Limits     Limits   `json:"limits"`
	Commands   Commands `json:"commands"`
	Wrapi      Wrapi    `json:"wrapi_lane"`
	Local      Local    `json:"local_lane"`
	Router     Router   `json:"router_lane"`
	Providers  []Router `json:"provider_lanes"` // router-kind lanes pinned to one provider (router.go)

	speedrun float64 // hours until the 7d allowance expires while a speedrun is on (0 = off), set by pace
}

// Local is the local lane: queue tasks with one of Tags run on a local model
// (one ollama tag on the GPU) while the GPU quiet gate is open; see local.go.
// Its cap is its own (one GPU = one run); the Claude budget does not limit it.
type Local struct {
	Enabled  bool     `json:"enabled"`
	Tags     []string `json:"tags"`     // exact tags that route a queue task to the lane; they beat the WrAPI lane's
	Private  bool     `json:"private"`  // may take private tasks (nothing leaves the machine: no helpers, no web)
	Harness  string   `json:"harness"`  // "wrapi" (built in: wrapi agent + a local api driver)
	Cmd      string   `json:"cmd"`      // the harness CLI
	Addr     string   `json:"addr"`     // wrapi server address ("" = its default)
	Driver   string   `json:"driver"`   // ONE local driver id serving Model; never a list, pool or auto
	Model    string   `json:"model"`    // the ollama tag
	Gate     string   `json:"gate"`     // gpu-gate state file ("" = $XDG_RUNTIME_DIR/gpu-gate.json)
	Steps    int      `json:"steps"`    // --steps (0 = no limit)
	Timeout  string   `json:"timeout"`  // --timeout of one run (paused time counts again on resume)
	Patience string   `json:"patience"` // --patience: how long a run waits for the model server
	Max      int      `json:"max"`      // concurrent runs, at most 1 (one driver, one GPU); `autopilot local max N` overrides
	Attempts int      `json:"attempts"` // runs before a task is handed to the Claude lane
	Assignee string   `json:"assignee"`
	OutDir   string   `json:"out_dir"`      // fresh run dirs: <out_dir>/<ID>/<attempt>-<epoch>/
	Worktree string   `json:"worktree_dir"` // repo tasks: <worktree_dir>/<ID>-<attempt>
	Onboard  string   `json:"onboard"`      // owner's onboarding brief put on top of every run's brief ("" or missing file = none)
	// Self-heal (the gate flaps: DND, games, overrides). Stall: open-gate time
	// without new agent lines in progress.md before a run is stopped and failed
	// ("0" = off). ResumeAfter: how long the gate must stay open before paused
	// runs resume or new ones start. ResumeTries: resumes in a row that never
	// get the run running again before it counts as failed.
	Stall       string `json:"stall"`
	ResumeAfter string `json:"resume_after"`
	ResumeTries int    `json:"resume_tries"`
	// Yield: ollama holds one model at a time, so while another program's model
	// (any but Model) is on the GPU the lane acts as if the gate were closed,
	// until that model was not used for this long or is gone ("0" = off).
	Yield string `json:"yield"`
}

// Wrapi is the WrAPI lane: queue tasks with one of Tags (and the roles in
// Roles) run as sandboxed `wrapi agent` runs instead of Claude workers. Its
// cap is its own; the Claude budget does not limit it. See wrapi.go.
type Wrapi struct {
	Enabled  bool     `json:"enabled"`
	Tags     []string `json:"tags"`     // exact tags that route a queue task to the lane (never "wrapi": WrAPI dev work)
	Roles    []string `json:"roles"`    // roles that run on the lane (only "review")
	Cmd      string   `json:"cmd"`      // wrapi CLI
	Driver   string   `json:"driver"`   // preferred driver when concrete (pool/auto: pick from the ranking); one run per driver
	Steps    int      `json:"steps"`    // --steps (0 = no limit)
	Timeout  string   `json:"timeout"`  // --timeout of one run
	Patience string   `json:"patience"` // --patience: wait for sites that refuse or are down
	Max      int      `json:"max"`      // concurrent lane runs; `autopilot wrapi max N` overrides
	Attempts int      `json:"attempts"` // runs before a task is handed to the Claude lane
	MinScore float64  `json:"min_score"`
	Assignee string   `json:"assignee"`
	OutDir   string   `json:"out_dir"`      // fresh run dirs: <out_dir>/<ID>/<attempt>-<epoch>/
	Worktree string   `json:"worktree_dir"` // repo tasks: <worktree_dir>/<ID>-<attempt>
}

func home() string { h, _ := os.UserHomeDir(); return h }

func xdg(env string, fallback ...string) string {
	if d := os.Getenv(env); d != "" {
		return d
	}
	return filepath.Join(append([]string{home()}, fallback...)...)
}

// ConfigPath is $AGENTIC_AUTOPILOT_CONFIG, else <config>/agentic/autopilot.json.
func ConfigPath() string {
	if p := os.Getenv("AGENTIC_AUTOPILOT_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "agentic", "autopilot.json")
}

// DefaultConfig is the built-in configuration.
func DefaultConfig() Config {
	return Config{
		StateDir:   filepath.Join(xdg("XDG_STATE_HOME", ".local", "state"), "agentic", "autopilot"),
		PromptDir:  filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "agentic", "autopilot", "prompts"),
		Self:       "agentic autopilot",
		Service:    "agentic-autopilot.service",
		Timer:      "agentic-autopilot.timer",
		Path:       filepath.Join(home(), ".local/bin") + ":/usr/local/bin:/usr/bin:/bin",
		Tag:        "autopilot",
		TopTags:    []string{"top"},
		Assignee:   "autopilot",
		MaxWorkers: 2,
		Mode:       "AUTO",
		Worktrees:  "/tmp/ap/{ID}-*",
		HoldAllow:  []string{"git", "sz", "centrala", "dc-notify"},
		Models:     Models{High: "opus", Normal: "sonnet", Eco: "haiku"},
		Limits: Limits{Spawn5: 0.88, Eco5: 0.95, Hold5: 0.97, Kill5: 0.99, Hold7: 0.985, Kill7: 0.993,
			TrickleHold5: 0.995, TrickleKill5: 0.999, ResumeBelow5: 0.5, Pause5: 0.97, B5: 0.0054,
			RankWaitMin: 30, CuratorEveryS: 600, RegulateEveryS: 1800, Land5: 0.95, Band5: 0.05, AutoPace: true, ReviewEveryS: 86400, MaxAttempts: 4, RuntimeMax: "4h", Nice: 5,
			RunCost5: RunCost{Low: 0.02, Medium: 0.07, High: 0.10, Xhigh: 0.15}},
		Commands: Commands{Tasks: "sz", Budget: "claude-budget", Launcher: "centrala", Notify: "dc-notify"},
		// The WrAPI lane is opt-in: "wrapi_lane": {"enabled": true}.
		Wrapi: Wrapi{Enabled: false, Tags: []string{"research", "chore", "chores", "via-wrapi"}, Roles: []string{RoleReview},
			Cmd: "wrapi", Driver: "pool", Steps: 0, Timeout: "1h", Patience: "10m", Max: 4, Attempts: 3, MinScore: 60,
			Assignee: "wrapi",
			OutDir:   filepath.Join(xdg("XDG_DATA_HOME", ".local", "share"), "agentic", "wrapi-lane", "out"),
			Worktree: filepath.Join(xdg("XDG_DATA_HOME", ".local", "share"), "agentic", "wrapi-lane", "wt")},
		// The local lane is opt-in too: "local_lane": {"enabled": true}.
		Local: Local{Enabled: false, Tags: []string{"via-local", "local"}, Private: true, Harness: "wrapi", Cmd: "wrapi",
			Driver: "ollama-uncensored", Model: "srchmnmichael/Qwen3.8-Uncensored:q4_K_M", Steps: 0, Timeout: "4h", Patience: "10m",
			Max: 1, Attempts: 2, Assignee: "local",
			Stall: "45m", ResumeAfter: "60s", ResumeTries: 3, Yield: "10m",
			Onboard:  filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "agentic", "local", "ONBOARD.md"),
			OutDir:   filepath.Join(xdg("XDG_DATA_HOME", ".local", "share"), "agentic", "local-lane", "out"),
			Worktree: filepath.Join(xdg("XDG_DATA_HOME", ".local", "share"), "agentic", "local-lane", "wt")},
		// The router lane is opt-in too: "router_lane": {"enabled": true}.
		Router: Router{Enabled: false, URL: "http://127.0.0.1:8788/v1", Model: "auto", Max: 1, Tags: []string{"via-router"},
			Timeout: "5m", MaxTokens: 2000, Hold: 0.9, Kill: 0.98, Assignee: "router",
			OutDir: filepath.Join(xdg("XDG_DATA_HOME", ".local", "share"), "agentic", "router-lane", "out")},
	}
}

// LoadConfig reads path over the defaults (a missing file is fine), then the
// AP_* / BP_* environment.
func LoadConfig(path string) (Config, error) {
	c := DefaultConfig()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	if err == nil {
		if err := json.Unmarshal(b, &c); err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	c.StateDir, c.PromptDir, c.Worktrees = expand(c.StateDir), expand(c.PromptDir), expand(c.Worktrees)
	c.Wrapi.OutDir, c.Wrapi.Worktree = expand(c.Wrapi.OutDir), expand(c.Wrapi.Worktree)
	c.Local.OutDir, c.Local.Worktree, c.Local.Gate = expand(c.Local.OutDir), expand(c.Local.Worktree), expand(c.Local.Gate)
	c.Local.Onboard = expand(c.Local.Onboard)
	c.Router.OutDir = expand(c.Router.OutDir)
	for i, r := range c.Providers {
		c.Providers[i] = r.inherit(c.Router)
		c.Providers[i].OutDir = expand(c.Providers[i].OutDir)
	}
	if err := c.env(os.Getenv); err != nil {
		return c, err
	}
	return c, c.check()
}

func expand(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		return home() + p[1:]
	}
	return p
}

func (c *Config) env(get func(string) string) error {
	for k, p := range map[string]*float64{
		"AP_ECO5": &c.Limits.Eco5, "AP_HOLD5": &c.Limits.Hold5, "AP_KILL5": &c.Limits.Kill5,
		"AP_HOLD7": &c.Limits.Hold7, "AP_KILL7": &c.Limits.Kill7,
		"AP_THOLD5": &c.Limits.TrickleHold5, "AP_TKILL5": &c.Limits.TrickleKill5,
		"BP_SPAWN5": &c.Limits.Spawn5, "BP_PAUSE5": &c.Limits.Pause5, "BP_B5": &c.Limits.B5,
	} {
		if v := get(k); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return fmt.Errorf("%s=%q: not a number", k, v)
			}
			*p = f
		}
	}
	if v := get("BP_RATIO"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("BP_RATIO=%q: not a number", v)
		}
		c.Limits.Ratio, c.Limits.RatioUntil = f, ""
	}
	for k, p := range map[string]*string{"AP_MODEL": &c.Models.High, "AP_MODEL_NORMAL": &c.Models.Normal, "AP_MODEL_ECO": &c.Models.Eco} {
		if v := get(k); v != "" {
			*p = v
		}
	}
	return nil
}

func (c Config) check() error {
	l := c.Limits
	switch {
	case c.StateDir == "" || c.Self == "" || c.Service == "" || c.Tag == "" || c.Assignee == "":
		return errors.New("autopilot config: state_dir, self, service, tag and assignee must be set")
	case !ValidMode(c.Mode):
		return fmt.Errorf("autopilot config: mode %q: want one of %s", c.Mode, strings.Join(Modes, " "))
	case !(l.Spawn5 > 0 && l.Hold5 > 0 && l.Hold5 <= l.Kill5 && l.Kill5 <= 1 && l.Hold7 > 0 && l.Hold7 <= l.Kill7 && l.Kill7 <= 1 &&
		l.TrickleHold5 > 0 && l.TrickleHold5 <= l.TrickleKill5 && l.TrickleKill5 <= 1):
		return errors.New("autopilot config: limits must satisfy 0 < hold <= kill <= 1 (5h, 7d, trickle)")
	case min(l.RunCost5.Low, l.RunCost5.Medium, l.RunCost5.High, l.RunCost5.Xhigh) < 0:
		return errors.New("autopilot config: run_cost5 must be >= 0")
	case l.MaxAttempts < 1:
		return errors.New("autopilot config: max_attempts must be >= 1")
	}
	if err := c.Wrapi.check(); err != nil {
		return err
	}
	if err := c.Local.check(); err != nil {
		return err
	}
	if err := c.Router.check(); err != nil {
		return err
	}
	if err := c.checkProviders(); err != nil {
		return err
	}
	if l.RatioUntil != "" {
		if _, err := time.ParseInLocation(time.DateOnly, l.RatioUntil, time.Local); err != nil {
			return fmt.Errorf("autopilot config: ratio_until: %w", err)
		}
	}
	return nil
}

// manualRatio reports whether limits.ratio is in force at now.
func (c Config) manualRatio(now time.Time) bool {
	l := c.Limits
	end, err := time.ParseInLocation(time.DateOnly, l.RatioUntil, time.Local)
	return l.Ratio > 0 && (l.RatioUntil == "" || (err == nil && now.Before(end)))
}

// BudgetEnv is the BP_* environment for the budget command and the workers.
// BP_RATIO is present only while Ratio applies.
func (c Config) BudgetEnv(now time.Time) []string {
	var out []string
	l := c.Limits
	if c.manualRatio(now) {
		out = append(out, "BP_RATIO="+num(l.Ratio))
	}
	return append(out, "BP_PAUSE5="+num(l.Pause5), "BP_SPAWN5="+num(l.Spawn5), "BP_B5="+num(l.B5))
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func (w Wrapi) check() error {
	if !w.Enabled {
		return nil
	}
	for _, d := range []string{w.Timeout, w.Patience} {
		if _, err := time.ParseDuration(d); err != nil {
			return fmt.Errorf("autopilot config: wrapi_lane timeout/patience: %w", err)
		}
	}
	switch {
	case w.Cmd == "" || w.Driver == "" || w.Assignee == "":
		return errors.New("autopilot config: wrapi_lane cmd, driver and assignee must be set")
	case !filepath.IsAbs(w.OutDir) || !filepath.IsAbs(w.Worktree):
		return errors.New("autopilot config: wrapi_lane out_dir and worktree_dir must be absolute")
	case slices.Contains(w.Tags, "wrapi"):
		return errors.New(`autopilot config: wrapi_lane tags: "wrapi" marks WrAPI development work, which stays with Claude`)
	case w.Max < 0 || w.Attempts < 1 || w.Steps < 0:
		return errors.New("autopilot config: wrapi_lane max >= 0, attempts >= 1, steps >= 0")
	}
	for _, r := range w.Roles {
		if r != RoleReview {
			return fmt.Errorf("autopilot config: wrapi_lane roles: %q can't run on the lane (only %q)", r, RoleReview)
		}
	}
	return nil
}

// stallS is Stall in seconds (0 = no stall watchdog).
func (l Local) stallS() int64 { d, _ := time.ParseDuration(l.Stall); return int64(d / time.Second) }

// yieldAfter is Yield (bad or empty = 0: never yield).
func (l Local) yieldAfter() time.Duration { d, _ := time.ParseDuration(l.Yield); return d }

// resumeAfter is ResumeAfter (bad or empty = 0: no debounce).
func (l Local) resumeAfter() time.Duration { d, _ := time.ParseDuration(l.ResumeAfter); return d }

func (l Local) check() error {
	if !l.Enabled {
		return nil
	}
	for _, d := range []string{l.Timeout, l.Patience, l.Stall, l.ResumeAfter, l.Yield} {
		if _, err := time.ParseDuration(d); err != nil {
			return fmt.Errorf("autopilot config: local_lane timeout/patience/stall/resume_after: %w", err)
		}
	}
	switch {
	case l.Harness != "wrapi":
		return fmt.Errorf("autopilot config: local_lane harness %q: want wrapi", l.Harness)
	case l.Cmd == "" || l.Driver == "" || l.Assignee == "" || l.Model == "":
		return errors.New("autopilot config: local_lane cmd, driver, model and assignee must be set")
	case l.Driver == "pool" || l.Driver == "auto" || strings.HasPrefix(l.Driver, "auto:") || strings.Contains(l.Driver, ","):
		return errors.New("autopilot config: local_lane driver must be one local driver, never a list, pool or auto (they fail over to web sites)")
	case !filepath.IsAbs(l.OutDir) || !filepath.IsAbs(l.Worktree) || (l.Gate != "" && !filepath.IsAbs(l.Gate)):
		return errors.New("autopilot config: local_lane out_dir, worktree_dir and gate must be absolute")
	case len(l.Tags) == 0 || slices.Contains(l.Tags, "wrapi"):
		return errors.New(`autopilot config: local_lane tags: at least one, never "wrapi"`)
	case l.Max < 0 || l.Attempts < 1 || l.Steps < 0 || l.ResumeTries < 1:
		return errors.New("autopilot config: local_lane max >= 0, attempts >= 1, steps >= 0, resume_tries >= 1")
	}
	return nil
}
