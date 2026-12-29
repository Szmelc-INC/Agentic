package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/gpugate"
	"github.com/Szmelc-INC/Agentic/internal/gpulease"
)

// run executes a command; a failure carries the last line of its stderr.
func run(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	return runIn(ctx, nil, env, name, args...)
}

// runIn is run with stdin.
func runIn(ctx context.Context, stdin io.Reader, env []string, name string, args ...string) ([]byte, error) {
	c := exec.Command(name, args...)
	if env != nil {
		c.Env = append(os.Environ(), env...)
	}
	return runCmd(ctx, stdin, c)
}

// runDir is runIn in directory dir.
func runDir(ctx context.Context, dir string, stdin io.Reader, name string, args ...string) ([]byte, error) {
	c := exec.Command(name, args...)
	c.Dir = dir
	return runCmd(ctx, stdin, c)
}

func runCmd(ctx context.Context, stdin io.Reader, cmd *exec.Cmd) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	name := cmd.Args[0]
	c := exec.CommandContext(ctx, name, cmd.Args[1:]...)
	c.Env, c.Dir, c.Stdin = cmd.Env, cmd.Dir, stdin
	var errb bytes.Buffer
	c.Stderr = &errb
	out, err := c.Output()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(errb.String()), "\n")
		return out, fmt.Errorf("%s: %w: %s", name, err, lines[len(lines)-1])
	}
	return out, nil
}

// SzTasks is the TaskSource over a `sz`-compatible CLI:
//
//	sz ls --all --json            → JSON array of Task
//	sz set ID key=value… -m MSG
//	sz show ID                    → text with "- YYYY-MM-DD HH:MM who: …" log lines
type SzTasks struct {
	Cmd string
	By  string // $SZ_BY, the author of every change
}

// List implements TaskSource.
func (t SzTasks) List(ctx context.Context) ([]Task, error) {
	b, err := run(ctx, nil, t.Cmd, "ls", "--all", "--json")
	if err != nil {
		return nil, err
	}
	var out []Task
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s ls --json: %w", t.Cmd, err)
	}
	return out, nil
}

// Set implements TaskSource.
func (t SzTasks) Set(ctx context.Context, id string, fields []string, msg string) error {
	_, err := run(ctx, []string{"SZ_BY=" + t.By}, t.Cmd, append(append([]string{"set", id}, fields...), "-m", msg)...)
	return err
}

// LastLog implements TaskSource.
func (t SzTasks) LastLog(ctx context.Context, id string) string {
	b, err := run(ctx, nil, t.Cmd, "show", id)
	if err != nil {
		return ""
	}
	last := ""
	for _, l := range strings.Split(string(b), "\n") {
		if len(l) > 19 && l[:2] == "- " && l[6] == '-' && l[9] == '-' {
			last = strings.TrimPrefix(l[19:], t.By+": ")
		}
	}
	return last
}

// Show implements TaskSource.
func (t SzTasks) Show(ctx context.Context, id string) (string, error) {
	b, err := run(ctx, nil, t.Cmd, "show", id)
	return string(b), err
}

// Log implements TaskSource.
func (t SzTasks) Log(ctx context.Context, id, msg string) error {
	_, err := run(ctx, []string{"SZ_BY=" + t.By}, t.Cmd, "log", id, msg)
	return err
}

// Add implements TaskSource: `sz add KIND TITLE -p PRIO -t TAGS -b BODY` prints the new id.
func (t SzTasks) Add(ctx context.Context, kind, title, prio string, tags []string, body string) (string, error) {
	b, err := run(ctx, []string{"SZ_BY=" + t.By}, t.Cmd, "add", kind, title, "-p", prio, "-t", strings.Join(tags, ","), "-b", body)
	return strings.TrimSpace(string(b)), err
}

// CLIBudget is the Budget over `claude-budget plan --json`.
type CLIBudget struct {
	Cmd string
	Env func() []string // BP_* constants
}

// Plan implements Budget.
func (b CLIBudget) Plan(ctx context.Context, fresh bool) (plan.Result, error) {
	args := []string{"plan", "--json", "--no-color"}
	if fresh {
		args = append(args, "--fresh")
	}
	var r plan.Result
	out, err := run(ctx, b.Env(), b.Cmd, args...)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return r, fmt.Errorf("%s plan --json: %w", b.Cmd, err)
	}
	if r.Tier == "" { // {} or an older format: 0% used would look like a free pass
		return r, fmt.Errorf("%s plan --json: no tier in the answer", b.Cmd)
	}
	return r, nil
}

// Systemd is the Units implementation over systemd --user transient services.
type Systemd struct {
	Cfg Config
	Now func() time.Time
}

func systemctl(ctx context.Context, args ...string) ([]byte, error) {
	return run(ctx, nil, "systemctl", append([]string{"--user"}, args...)...)
}

// Running implements Units.
func (s Systemd) Running(ctx context.Context) []string {
	b, _ := systemctl(ctx, "list-units", "--type=service", "--state=active", "--no-legend", "ap-*.service")
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			out = append(out, f[0])
		}
	}
	return out
}

// Active implements Units.
func (s Systemd) Active(ctx context.Context, unit string) bool {
	_, err := systemctl(ctx, "is-active", "--quiet", unit)
	return err == nil
}

// Stop implements Units.
func (s Systemd) Stop(ctx context.Context, units ...string) error {
	_, err := systemctl(ctx, append([]string{"stop", "--no-block"}, units...)...)
	return err
}

// Kick implements Units.
func (s Systemd) Kick(ctx context.Context) error {
	_, err := systemctl(ctx, "start", "--no-block", s.Cfg.Service)
	return err
}

// Detach implements Units.
func (s Systemd) Detach(ctx context.Context, unit string, args ...string) error {
	argv, err := s.detachArgs(unit, args...)
	if err != nil {
		return err
	}
	_, err = run(ctx, nil, argv[0], argv[1:]...)
	return err
}

func (s Systemd) detachArgs(unit string, args ...string) ([]string, error) {
	self := strings.Fields(s.Cfg.Self)
	if len(self) == 0 {
		return nil, fmt.Errorf("self command not set")
	}
	bin, err := exec.LookPath(self[0])
	if err != nil {
		return nil, fmt.Errorf("self command: %w", err)
	}
	h := home()
	a := []string{"systemd-run", "--user", "--quiet", "--collect", "--unit=" + unit,
		"-p", "RuntimeMaxSec=" + s.Cfg.Limits.RuntimeMax, "-p", "Nice=" + strconv.Itoa(s.Cfg.Limits.Nice),
		"-E", "PATH=" + s.Cfg.Path, "-E", "HOME=" + h, "--working-directory=" + h, bin}
	return append(append(a, self[1:]...), args...), nil
}

// Disable implements Units.
func (s Systemd) Disable(ctx context.Context) error {
	_, err := systemctl(ctx, "disable", "--now", s.Cfg.Timer)
	return err
}

// Spawn implements Units.
func (s Systemd) Spawn(ctx context.Context, j Job) error {
	argv, err := s.spawnArgs(j)
	if err != nil {
		return err
	}
	_, err = run(ctx, nil, argv[0], argv[1:]...)
	return err
}

func (s Systemd) spawnArgs(j Job) ([]string, error) {
	// systemd wants an absolute path in ExecStopPost.
	self, rest, _ := strings.Cut(s.Cfg.Self, " ")
	bin, err := exec.LookPath(self)
	if err != nil {
		return nil, fmt.Errorf("self command: %w", err)
	}
	ended := strings.Join(strings.Fields(bin+" "+rest+" ended "+j.ID), " ")
	a := []string{"systemd-run", "--user", "--quiet", "--collect", "--unit=" + j.Unit,
		"-p", "RuntimeMaxSec=" + s.Cfg.Limits.RuntimeMax, "-p", "Nice=" + strconv.Itoa(s.Cfg.Limits.Nice),
		"-p", "ExecStopPost=" + ended,
		"-E", "SZ_AUTOPILOT=" + j.ID, "-E", "SZ_BY=" + s.Cfg.Assignee}
	for _, kv := range s.Cfg.BudgetEnv(s.Now()) {
		a = append(a, "-E", kv)
	}
	h := home()
	a = append(a, "-E", "PATH="+s.Cfg.Path, "-E", "HOME="+h, "--working-directory="+h)
	// systemd expands $VAR in the command line; a task title must stay literal.
	prompt := strings.ReplaceAll(j.Prompt, "$", "$$")
	return append(a, s.Cfg.Commands.Launcher, "-s", j.Slug, "-m", j.Model, "-e", j.Effort, prompt,
		"--", "-p", "--output-format", "text"), nil
}

// CmdNotifier is the Notifier over a dc-notify-compatible command:
// CMD -s LEVEL -t TITLE -F "key|value"…
type CmdNotifier struct{ Cmd string }

// Notify implements Notifier.
func (n CmdNotifier) Notify(ctx context.Context, level, title string, fields ...string) error {
	if n.Cmd == "" {
		return nil
	}
	args := []string{"-s", level, "-t", title}
	for _, f := range fields {
		args = append(args, "-F", f)
	}
	_, err := run(ctx, nil, n.Cmd, args...)
	return err
}

// UsePath exports cfg.Path as $PATH of this process, so timer runs and shell
// runs find the same programs.
func (e *Engine) UsePath() {
	if e.Cfg.Path != "" {
		_ = os.Setenv("PATH", e.Cfg.Path)
	}
}

// CLIWrapi is WrapiAgents over the `wrapi` CLI:
//
//	wrapi agent start --json --steps N --timeout T --patience P --driver D -C DIR - <BRIEF → {"id": …}
//
// The brief goes on stdin: with a `--` in its argv `wrapi agent` runs in the
// foreground and takes the flags as task text.
//
//	wrapi agent resume --bg --timeout T --patience P --driver D RUN
//	wrapi agent ps --json · wrapi agent log RUN -n N · wrapi drivers --rank --json
//
// Never --net, --ro or --runner: the run stays in WrAPI's sandbox with only DIR writable.
type CLIWrapi struct{ Cmd string }

// Prepare implements WrapiAgents.
func (w CLIWrapi) Prepare(ctx context.Context, ws Workspace) error {
	if ws.Repo == "" {
		if err := os.MkdirAll(filepath.Dir(ws.Dir), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(ws.Dir, 0o755); err != nil { // fresh: never reuse a dir
			return err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(ws.Dir), 0o755); err != nil {
			return err
		}
		if _, err := run(ctx, nil, "git", "-C", ws.Repo, "fetch", "-q", "origin", "main"); err != nil {
			return err
		}
		if _, err := run(ctx, nil, "git", "-C", ws.Repo, "worktree", "add", "-q", ws.Dir, "-b", ws.Branch, "origin/main"); err != nil {
			return err
		}
	}
	for name, text := range ws.Files {
		if !filepath.IsLocal(name) { // never outside the run dir
			name = filepath.Base(name)
		}
		p := filepath.Join(ws.Dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Start implements WrapiAgents.
func (w CLIWrapi) Start(ctx context.Context, s WrapiStart) (string, error) {
	b, err := runIn(ctx, strings.NewReader(s.Brief), nil, w.Cmd, "agent", "start", "--json", "--no-color", "--steps", strconv.Itoa(s.Steps),
		"--timeout", s.Timeout, "--patience", s.Patience, "--driver", s.Driver, "-C", s.Dir, "-")
	if err != nil {
		return "", err
	}
	var r struct{ ID string }
	if err := json.Unmarshal(b, &r); err != nil || r.ID == "" {
		return "", fmt.Errorf("%s agent start --json: no run id in %q", w.Cmd, strings.TrimSpace(string(b)))
	}
	return r.ID, nil
}

// Runs implements WrapiAgents.
func (w CLIWrapi) Runs(ctx context.Context) ([]WrapiRun, error) {
	b, err := run(ctx, nil, w.Cmd, "agent", "ps", "--json", "--no-color")
	if err != nil {
		return nil, err
	}
	var out []WrapiRun
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s agent ps --json: %w", w.Cmd, err)
	}
	return out, nil
}

// Log implements WrapiAgents.
func (w CLIWrapi) Log(ctx context.Context, id string, n int) ([]string, error) {
	b, err := run(ctx, nil, w.Cmd, "agent", "log", "--no-color", "-n", strconv.Itoa(n), id)
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n"), nil
}

// Events implements WrapiAgents.
func (w CLIWrapi) Events(ctx context.Context, id string, n int) ([]WrapiEvent, error) {
	b, err := run(ctx, nil, w.Cmd, "agent", "log", "--json", "--no-color", "-n", strconv.Itoa(n), id)
	if err != nil {
		return nil, err
	}
	var out []WrapiEvent
	for dec := json.NewDecoder(bytes.NewReader(b)); ; {
		var x WrapiEvent
		if err := dec.Decode(&x); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("%s agent log --json: %w", w.Cmd, err)
		}
		out = append(out, x)
	}
}

// Drivers implements WrapiAgents.
func (w CLIWrapi) Drivers(ctx context.Context) ([]WrapiDriver, error) {
	b, err := run(ctx, nil, w.Cmd, "drivers", "--rank", "--json", "--no-color")
	if err != nil {
		return nil, err
	}
	var out []WrapiDriver
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s drivers --rank --json: %w", w.Cmd, err)
	}
	return out, nil
}

// Stop implements WrapiAgents.
func (w CLIWrapi) Stop(ctx context.Context, id string) error {
	_, err := run(ctx, nil, w.Cmd, "agent", "stop", "--no-color", id)
	return err
}

// Resume implements WrapiAgents (Dir, Brief and Steps are the run's own).
func (w CLIWrapi) Resume(ctx context.Context, id string, s WrapiStart) error {
	_, err := run(ctx, nil, w.Cmd, "agent", "resume", "--no-color", "--bg", "--timeout", s.Timeout, "--patience", s.Patience,
		"--driver", s.Driver, id)
	return err
}

// Remove implements WrapiAgents.
func (w CLIWrapi) Remove(ctx context.Context, ws Workspace) error {
	if ws.Repo != "" {
		_, err := run(ctx, nil, "git", "-C", ws.Repo, "worktree", "remove", "--force", ws.Dir)
		return err
	}
	return os.RemoveAll(ws.Dir)
}

// CLILocal is LocalAgents over `wrapi agent` with one local driver:
//
//	wrapi [--addr A] agent start --json --steps N --timeout T --patience P --driver D [--depth 0] -C DIR - <BRIEF
//	wrapi agent stop RUN · wrapi agent resume RUN --bg · wrapi agent ps --json
//
// One driver, never a list (a list fails over to web sites); a private task
// gets --depth 0 (no @delegate helpers); --ro only for the task's own `ro:`
// dirs (read-only, local model only). Never --net or --runner.
type CLILocal struct{ Cmd, Addr string }

func (l CLILocal) agent(verb string, args ...string) []string {
	a := []string{"agent", verb}
	if l.Addr != "" {
		a = append(a, "--addr", l.Addr)
	}
	return append(a, args...)
}

// StartArgs is the argv of one start (tests check it).
func (l CLILocal) StartArgs(s LocalStart) []string {
	a := []string{"--json", "--no-color", "--steps", strconv.Itoa(s.Steps), "--timeout", s.Timeout, "--patience", s.Patience,
		"--driver", s.Driver}
	if s.Private {
		a = append(a, "--depth", "0")
	}
	for _, d := range s.RO {
		a = append(a, "--ro", d)
	}
	return l.agent("start", append(a, "-C", s.Dir, "-")...)
}

// Prepare implements LocalAgents (the same fresh dir or worktree as the WrAPI lane).
func (l CLILocal) Prepare(ctx context.Context, ws Workspace) error {
	return CLIWrapi{}.Prepare(ctx, ws)
}

// Start implements LocalAgents.
func (l CLILocal) Start(ctx context.Context, s LocalStart) (string, error) {
	if s.Driver == "" || strings.ContainsAny(s.Driver, ", ") || s.Driver == "pool" || strings.HasPrefix(s.Driver, "auto") {
		return "", fmt.Errorf("local lane: driver %q: one local driver only", s.Driver)
	}
	b, err := runIn(ctx, strings.NewReader(s.Brief), nil, l.Cmd, l.StartArgs(s)...)
	if err != nil {
		return "", err
	}
	var r struct{ ID string }
	if err := json.Unmarshal(b, &r); err != nil || r.ID == "" {
		return "", fmt.Errorf("%s agent start --json: no run id in %q", l.Cmd, strings.TrimSpace(string(b)))
	}
	return r.ID, nil
}

// Runs implements LocalAgents.
func (l CLILocal) Runs(ctx context.Context) ([]WrapiRun, error) {
	return CLIWrapi{Cmd: l.Cmd}.Runs(ctx)
}

// Stop implements LocalAgents.
func (l CLILocal) Stop(ctx context.Context, id string) error {
	_, err := run(ctx, nil, l.Cmd, l.agent("stop", "--no-color", id)...)
	return err
}

// Resume implements LocalAgents.
func (l CLILocal) Resume(ctx context.Context, id string) error {
	_, err := run(ctx, nil, l.Cmd, l.agent("resume", "--no-color", "--bg", id)...)
	return err
}

// Remove implements LocalAgents.
func (l CLILocal) Remove(ctx context.Context, ws Workspace) error { return CLIWrapi{}.Remove(ctx, ws) }

// New builds the engine with the built-in contracts.
func New(cfg Config) *Engine {
	var w WrapiAgents
	if cfg.Wrapi.Enabled {
		w = CLIWrapi{Cmd: cfg.Wrapi.Cmd}
	}
	var l LocalAgents
	if cfg.Local.Enabled {
		l = CLILocal{Cmd: cfg.Local.Cmd, Addr: cfg.Local.Addr}
	}
	gate := cfg.Local.Gate
	if gate == "" {
		gate = gpugate.StatePath()
	}
	return &Engine{
		Wrapi: w,
		Local: l,
		// Always set (cheap): `autopilot router run` works with the lane off; ticks need router_lane.enabled.
		Router: HTTPRouter{URL: cfg.Router.URL, Client: &http.Client{}},
		Zcode:  CLIZcode{},
		Gate: func(ctx context.Context) gpugate.State {
			return gpugate.Current(ctx, gate, gpugate.StateDir(), gpugate.DefaultProbe(), time.Now())
		},
		Loaded: loadedModels,
		Leases: func() []gpulease.Entry { return gpulease.List(gpulease.Dir()) },
		Cfg:    cfg,
		St:     State{Dir: cfg.StateDir, Now: time.Now},
		Tasks:  SzTasks{Cmd: cfg.Commands.Tasks, By: cfg.Assignee},
		Budget: CLIBudget{Cmd: cfg.Commands.Budget, Env: func() []string { return cfg.BudgetEnv(time.Now()) }},
		Units:  Systemd{Cfg: cfg, Now: time.Now},
		Notify: CmdNotifier{Cmd: cfg.Commands.Notify},
		Env:    os.Getenv,
		Facts:  budgetFacts,
	}
}

// DryRun makes every effect of e a line on w; reads stay real.
func (e *Engine) DryRun(w io.Writer) {
	e.St.Dry = w
	e.Tasks = dryTasks{e.Tasks, w}
	e.Units = dryUnits{e.Units, w}
	if e.Wrapi != nil {
		e.Wrapi = dryWrapi{e.Wrapi, w}
	}
	if e.Local != nil {
		e.Local = dryLocal{e.Local, w}
	}
	e.Notify = dryNotify{w}
	e.Zcode = nil // the lanes hold: a dry run starts no agent
}

type dryTasks struct {
	TaskSource
	w io.Writer
}

func (d dryTasks) Set(_ context.Context, id string, fields []string, msg string) error {
	fmt.Fprintf(d.w, "task    %s %s (%s)\n", id, strings.Join(fields, " "), msg)
	return nil
}

func (d dryTasks) Log(_ context.Context, id, msg string) error {
	fmt.Fprintf(d.w, "log     %s %s\n", id, msg)
	return nil
}

func (d dryTasks) Add(_ context.Context, kind, title, prio string, tags []string, _ string) (string, error) {
	fmt.Fprintf(d.w, "add     %s %s %s [%s]\n", kind, prio, title, strings.Join(tags, ","))
	return "T-DRY", nil
}

type dryWrapi struct {
	WrapiAgents
	w io.Writer
}

func (d dryWrapi) Prepare(_ context.Context, ws Workspace) error {
	fmt.Fprintf(d.w, "prepare %s repo=%s branch=%s files=%d\n", ws.Dir, ws.Repo, ws.Branch, len(ws.Files))
	return nil
}

func (d dryWrapi) Start(_ context.Context, s WrapiStart) (string, error) {
	fmt.Fprintf(d.w, "wrapi   start driver=%s dir=%s brief=%d chars\n", s.Driver, s.Dir, len(s.Brief))
	return "dry-run", nil
}

func (d dryWrapi) Resume(_ context.Context, id string, s WrapiStart) error {
	fmt.Fprintf(d.w, "wrapi   resume %s driver=%s\n", id, s.Driver)
	return nil
}

func (d dryWrapi) Remove(_ context.Context, ws Workspace) error {
	fmt.Fprintf(d.w, "remove  %s\n", ws.Dir)
	return nil
}

type dryLocal struct {
	LocalAgents
	w io.Writer
}

func (d dryLocal) Prepare(_ context.Context, ws Workspace) error {
	fmt.Fprintf(d.w, "prepare %s repo=%s branch=%s files=%d\n", ws.Dir, ws.Repo, ws.Branch, len(ws.Files))
	return nil
}

func (d dryLocal) Start(_ context.Context, s LocalStart) (string, error) {
	fmt.Fprintf(d.w, "local   start driver=%s model=%s private=%v dir=%s brief=%d chars\n", s.Driver, s.Model, s.Private, s.Dir, len(s.Brief))
	return "dry-run", nil
}

func (d dryLocal) Stop(_ context.Context, run string) error {
	fmt.Fprintf(d.w, "local   stop %s\n", run)
	return nil
}

func (d dryLocal) Resume(_ context.Context, run string) error {
	fmt.Fprintf(d.w, "local   resume %s\n", run)
	return nil
}

func (d dryLocal) Remove(_ context.Context, ws Workspace) error {
	fmt.Fprintf(d.w, "remove  %s\n", ws.Dir)
	return nil
}

type dryUnits struct {
	Units
	w io.Writer
}

func (d dryUnits) Spawn(_ context.Context, j Job) error {
	fmt.Fprintf(d.w, "spawn   %s model=%s effort=%s prompt=%d chars\n", j.Unit, j.Model, j.Effort, len(j.Prompt))
	return nil
}
func (d dryUnits) Stop(_ context.Context, units ...string) error {
	fmt.Fprintf(d.w, "stop    %s\n", strings.Join(units, " "))
	return nil
}
func (d dryUnits) Kick(context.Context) error { fmt.Fprintln(d.w, "kick"); return nil }
func (d dryUnits) Detach(_ context.Context, unit string, args ...string) error {
	fmt.Fprintf(d.w, "detach  %s %s\n", unit, strings.Join(args, " "))
	return nil
}
func (d dryUnits) Disable(context.Context) error {
	fmt.Fprintln(d.w, "disable timer")
	return nil
}

type dryNotify struct{ w io.Writer }

func (d dryNotify) Notify(_ context.Context, level, title string, fields ...string) error {
	fmt.Fprintf(d.w, "notify  [%s] %s %s\n", level, title, strings.Join(fields, " "))
	return nil
}

// Answer runs `sz answer ID TEXT` (one answer per actor; again = update).
func (t SzTasks) Answer(ctx context.Context, id, text string) error {
	_, err := run(ctx, []string{"SZ_BY=" + t.By}, t.Cmd, "answer", id, text)
	return err
}
