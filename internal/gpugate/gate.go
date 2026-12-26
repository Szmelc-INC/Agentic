package gpugate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// State is gpu-gate.json.
type State struct {
	Open     bool      `json:"open"`
	Reason   string    `json:"reason"`             // closed: game:<appid>, dnd, override; open: "" or override
	Since    time.Time `json:"since"`              // when Open last changed
	Updated  time.Time `json:"updated"`            // last write of the watcher
	Override string    `json:"override,omitempty"` // on, off; "" = auto
	Source   string    `json:"source,omitempty"`   // watcher, live (no fresh state file: detected now)
}

// Stale is how old a state file may be before readers detect the gate
// themselves: the watcher writes every ~2 s.
const Stale = 10 * time.Second

// StatePath is $XDG_RUNTIME_DIR/gpu-gate.json (/run/user/UID without it).
func StatePath() string {
	d := os.Getenv("XDG_RUNTIME_DIR")
	if d == "" {
		d = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	return filepath.Join(d, "gpu-gate.json")
}

// StateDir keeps what must survive a reboot: the override and the router
// marker. $XDG_STATE_HOME/agentic.
func StateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "agentic")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "state", "agentic")
}

// ReadState reads a state file.
func ReadState(path string) (State, error) {
	var s State
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}

// WriteState replaces path atomically (temp file in the same dir, rename).
func WriteState(path string, s State) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".gpu-gate-*")
	if err != nil {
		return err
	}
	if _, err = f.Write(append(b, '\n')); err == nil {
		err = f.Close()
	} else {
		_ = f.Close()
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// Override is the stored override: on, off or "" (auto).
func Override(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "gpu-gate.override"))
	switch v := strings.TrimSpace(string(b)); v {
	case "on", "off":
		return v
	}
	return ""
}

// SetOverride stores on, off, or auto (removes it).
func SetOverride(dir, v string) error {
	p := filepath.Join(dir, "gpu-gate.override")
	switch v {
	case "auto", "":
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	case "on", "off":
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, []byte(v+"\n"), 0o644)
	}
	return fmt.Errorf("override %q: want on, off or auto", v)
}

// Current is the gate now: the watcher's state file while it is fresh, else
// a detection made here (Source "live"), so a stopped watcher never opens
// the gate by itself.
func Current(ctx context.Context, path, dir string, p Probe, now time.Time) State {
	if s, err := ReadState(path); err == nil && now.Sub(s.Updated) < Stale && now.Sub(s.Updated) > -Stale {
		s.Source = "watcher"
		return s
	}
	ov := Override(dir)
	open, why := p.Raw(ctx, ov)
	return State{Open: open, Reason: why, Since: now, Updated: now, Override: ov, Source: "live"}
}

// Watcher turns detections into the gate: it closes at once and opens only
// after Reopen of steady open readings, so a game relaunch does not flap it.
type Watcher struct {
	Path, Dir string // StatePath, StateDir
	Probe     Probe
	Reopen    time.Duration // default 20 s
	Act       Actions
	Now       func() time.Time

	state    State
	started  bool
	openFrom time.Time // first open reading while closed
	wrapped  bool      // Probe.Dunst logs its errors
	dunstErr string    // last one logged
}

// Step is one pass: detect, apply the transition, enforce, write the file.
func (w *Watcher) Step(ctx context.Context) State {
	now := w.Now()
	if d := w.Probe.Dunst; d != nil && !w.wrapped {
		w.wrapped = true
		w.Probe.Dunst = func(ctx context.Context) (bool, error) {
			v, err := d(ctx)
			if msg := fmt.Sprint(err); err != nil && msg != w.dunstErr {
				w.Act.logf("gpu-gate: dunstctl is-paused: %v (do-not-disturb can't be seen: counts as off)", err)
				w.dunstErr = msg
			} else if err == nil {
				w.dunstErr = ""
			}
			return v, err
		}
	}
	ov := Override(w.Dir)
	open, why := w.Probe.Raw(ctx, ov)
	if !w.started {
		w.started = true
		w.state = State{Open: open, Reason: why, Since: now}
		if prev, err := ReadState(w.Path); err == nil && prev.Open == open {
			w.state.Since = prev.Since
		}
		w.write(now, ov) // before the hook: it reads this file, not one left by an earlier watcher
		w.Act.change(ctx, w.state, true)
	}
	s := w.state
	switch {
	case !open:
		w.openFrom = time.Time{}
		if s.Open {
			s = State{Open: false, Reason: why, Since: now}
			w.state = s
			w.write(now, ov)
			w.Act.change(ctx, s, false)
		}
		s.Reason = why
	case !s.Open:
		if w.openFrom.IsZero() {
			w.openFrom = now
		}
		if ov == "on" || now.Sub(w.openFrom) >= w.reopen() {
			s = State{Open: true, Reason: why, Since: now}
			w.state = s
			w.write(now, ov)
			w.Act.change(ctx, s, false)
		}
	default:
		s.Reason = why
	}
	w.state.Reason = s.Reason
	if !w.state.Open { // hard gate: a restarted router, a model loaded meanwhile
		w.Act.router(ctx, false)
		w.Act.stopModels(ctx)
	}
	return w.write(now, ov)
}

func (w *Watcher) reopen() time.Duration {
	if w.Reopen > 0 {
		return w.Reopen
	}
	return 20 * time.Second
}

func (w *Watcher) write(now time.Time, ov string) State {
	s := w.state
	s.Updated, s.Override, s.Source = now, ov, "watcher"
	if err := WriteState(w.Path, s); err != nil {
		w.Act.logf("gpu-gate: write %s: %v", w.Path, err)
	}
	return s
}

// Watch runs Step every interval until ctx ends.
func (w *Watcher) Watch(ctx context.Context, every time.Duration) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		w.Step(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Actions are the effects of the gate. Closing: the hook first (pause the
// local lane, so nothing re-requests a model), then the router, then every
// loaded ollama model. Opening: the router (only if the gate disabled it),
// then the hook.
type Actions struct {
	Run       func(ctx context.Context, name string, args ...string) ([]byte, error) // nil = exec
	Ollama    string                                                                 // "ollama"; "" = leave models alone
	Router    string                                                                 // "szmelc-router"; "" = leave the router alone
	RouterURL string                                                                 // its live server
	Provider  string                                                                 // router provider of the local models: "ollama"
	Alive     func(ctx context.Context, url string) (disabled []string, ok bool)     // nil = GET <url>/v1/control
	Hook      func(ctx context.Context, s State) error                               // lanes; nil = none
	Log       func(format string, a ...any)
	Dir       string  // the router marker lives here
	psErr     *string // last `ollama ps` error logged while it repeats (DefaultActions sets it)
}

// DefaultActions: ollama + szmelc-router at its default address.
func DefaultActions(dir string) Actions {
	ps := ""
	return Actions{Ollama: "ollama", Router: "szmelc-router", RouterURL: "http://127.0.0.1:8788", Provider: "ollama", Dir: dir, psErr: &ps}
}

func (a Actions) logf(f string, v ...any) {
	if a.Log != nil {
		a.Log(f, v...)
	}
}

func (a Actions) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if a.Run != nil {
		return a.Run(ctx, name, args...)
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, name, args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// change applies a transition; first is the watcher's start (no transition
// seen, but the effects of the current state must hold).
func (a Actions) change(ctx context.Context, s State, first bool) {
	what := "open"
	if !s.Open {
		what = "closed (" + s.Reason + ")"
	}
	if !first {
		a.logf("gpu-gate: %s", what)
	}
	if !s.Open {
		a.hook(ctx, s)
		a.router(ctx, false)
		a.stopModels(ctx)
		return
	}
	a.router(ctx, true)
	a.hook(ctx, s)
}

// HookWait bounds the lane hook: it may wait for a tick's lock, and the GPU
// must go quiet regardless (models are stopped on every closed step anyway).
var HookWait = 15 * time.Second

func (a Actions) hook(ctx context.Context, s State) {
	if a.Hook == nil {
		return
	}
	done := make(chan error, 1)
	go func() { done <- a.Hook(ctx, s) }()
	select {
	case err := <-done:
		if err != nil {
			a.logf("gpu-gate: lane hook: %v", err)
		}
	case <-time.After(HookWait):
		a.logf("gpu-gate: lane hook still running after %s, going on", HookWait)
	}
}

// Loaded are the models `ollama ps` lists.
func (a Actions) Loaded(ctx context.Context) ([]string, error) {
	if a.Ollama == "" {
		return nil, nil
	}
	out, err := a.run(ctx, a.Ollama, "ps")
	if err != nil {
		return nil, err
	}
	return parsePS(string(out)), nil
}

func parsePS(out string) []string {
	var names []string
	for i, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if i == 0 || len(f) == 0 || f[0] == "NAME" {
			continue
		}
		names = append(names, f[0])
	}
	return names
}

func (a Actions) stopModels(ctx context.Context) {
	names, err := a.Loaded(ctx)
	if err != nil {
		a.psOnce(err)
		return
	}
	if a.psErr != nil {
		*a.psErr = ""
	}
	for _, n := range names {
		if _, err := a.run(ctx, a.Ollama, "stop", n); err != nil {
			a.logf("gpu-gate: %v", err)
		} else {
			a.logf("gpu-gate: ollama stop %s", n)
		}
	}
}

// psOnce logs an `ollama ps` error once while the same error repeats: the
// watcher asks on every check while the gate is closed (every 2 s).
func (a Actions) psOnce(err error) {
	if a.psErr == nil {
		a.logf("gpu-gate: ollama ps: %v", err)
		return
	}
	if *a.psErr == err.Error() {
		return
	}
	*a.psErr = err.Error()
	a.logf("gpu-gate: ollama ps: %v", err)
}

// router takes the provider out of routing on close and puts it back on open,
// only on a live server (a dead one would make `ctl` edit the config) and
// only if the gate itself took it out (a manual disable stays).
func (a Actions) router(ctx context.Context, enable bool) {
	if a.Router == "" || a.Provider == "" {
		return
	}
	marker := filepath.Join(a.Dir, "gpu-gate.router")
	alive := a.Alive
	if alive == nil {
		alive = routerAlive
	}
	disabled, ok := alive(ctx, a.RouterURL)
	if !ok {
		return
	}
	_, mine := os.Stat(marker)
	switch {
	case enable && mine == nil:
		if _, err := a.run(ctx, a.Router, "ctl", "--url", a.RouterURL, "enable", a.Provider); err != nil {
			a.logf("gpu-gate: %v", err)
			return
		}
		_ = os.Remove(marker)
		a.logf("gpu-gate: router: %s enabled", a.Provider)
	case !enable && !slices.Contains(disabled, a.Provider):
		if _, err := a.run(ctx, a.Router, "ctl", "--url", a.RouterURL, "disable", a.Provider); err != nil {
			a.logf("gpu-gate: %v", err)
			return
		}
		_ = os.MkdirAll(a.Dir, 0o755)
		_ = os.WriteFile(marker, []byte(time.Now().Format(time.RFC3339)+"\n"), 0o644)
		a.logf("gpu-gate: router: %s disabled", a.Provider)
	}
}

// routerAlive asks the live router for its control view.
func routerAlive(ctx context.Context, url string) ([]string, bool) {
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, strings.TrimRight(url, "/")+"/v1/control", nil)
	if err != nil {
		return nil, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var v struct {
		Effective struct {
			Disabled []string `json:"disabled"`
		} `json:"effective"`
	}
	if json.NewDecoder(resp.Body).Decode(&v) != nil {
		return nil, false
	}
	return v.Effective.Disabled, true
}
