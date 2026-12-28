package agentsess

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Open modes: where a resumed session runs. Auto = a new tmux window inside
// tmux, else a new terminal window. Here = in the caller's terminal.
const (
	ModeAuto     = "auto"
	ModeTmux     = "tmux"
	ModeTerminal = "terminal"
	ModeHere     = "here"
)

// EnvMode and EnvTerminal configure Open: the mode, and a terminal command
// template whose fields {cwd}, {title} and {argv} (the resume command, as
// separate words) are filled in, e.g. "kitty --directory {cwd} {argv}".
// Without a template $TERMINAL, then the first installed known terminal is used.
const (
	EnvMode     = "AGENTIC_SESSIONS_OPEN"
	EnvTerminal = "AGENTIC_TERMINAL"
)

// terminals: known emulators and how to start a command in a directory.
var terminals = []struct{ bin, tmpl string }{
	{"kitty", "kitty --directory {cwd} --title {title} {argv}"},
	{"foot", "foot -D {cwd} -T {title} {argv}"},
	{"alacritty", "alacritty --working-directory {cwd} -T {title} -e {argv}"},
	{"wezterm", "wezterm start --cwd {cwd} -- {argv}"},
	{"ghostty", "ghostty --working-directory={cwd} --title={title} -e {argv}"},
	{"konsole", "konsole --workdir {cwd} -e {argv}"},
	{"gnome-terminal", "gnome-terminal --working-directory={cwd} -- {argv}"},
	{"xterm", "xterm -T {title} -e {argv}"},
}

// Opener builds the command that resumes a session. Zero fields default to
// the process environment.
type Opener struct {
	Mode     string                            // "" = $AGENTIC_SESSIONS_OPEN, else auto
	Terminal string                            // template; "" = $AGENTIC_TERMINAL, $TERMINAL, detection
	Getenv   func(string) string               // default os.Getenv
	LookPath func(string) (string, error)      // default exec.LookPath
	Stat     func(string) (os.FileInfo, error) // default os.Stat
}

func (o Opener) defaults() Opener {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	if o.Stat == nil {
		o.Stat = os.Stat
	}
	if o.Mode == "" {
		o.Mode = o.Getenv(EnvMode)
	}
	if o.Mode == "" {
		o.Mode = ModeAuto
	}
	if o.Terminal == "" {
		o.Terminal = o.Getenv(EnvTerminal)
	}
	return o
}

// Resolve picks the effective mode (auto → tmux or terminal).
func (o Opener) Resolve() string {
	o = o.defaults()
	if o.Mode != ModeAuto {
		return o.Mode
	}
	if o.Getenv("TMUX") != "" {
		return ModeTmux
	}
	return ModeTerminal
}

// Command is the process that resumes s in the effective mode, and that mode.
// Here: run it attached to the terminal. Tmux/terminal: Start it detached
// (see Detach); it returns at once and the session lives in its own window.
func (o Opener) Command(s Session) (*exec.Cmd, string, error) {
	o = o.defaults()
	if len(s.Argv) == 0 {
		return nil, "", fmt.Errorf("%s: no resume command", s.Key())
	}
	bin := s.Argv[0]
	if bin == "sh" && len(s.Argv) > 3 {
		bin = s.Argv[3] // sh -c SCRIPT HARNESS ID: the harness is what may be missing
	}
	if _, err := o.LookPath(bin); err != nil {
		return nil, "", fmt.Errorf("%s is not installed (needed to resume %s)", bin, s.Key())
	}
	cwd := s.Cwd
	if fi, err := o.Stat(cwd); cwd == "" || err != nil || !fi.IsDir() {
		if s.Harness != Wrapi && s.Harness != Local {
			return nil, "", fmt.Errorf("%s: its directory %q is gone", s.Key(), cwd)
		}
		cwd = o.Getenv("HOME") // WrAPI keeps run state globally
	}
	title := s.Harness + ":" + short(s.ID)
	mode := o.Resolve()
	var argv []string
	switch mode {
	case ModeHere:
		argv = s.Argv
	case ModeTmux:
		argv = []string{"tmux", "new-window", "-c", cwd, "-n", title}
		for _, kv := range s.Env {
			argv = append(argv, "-e", kv)
		}
		argv = append(append(argv, "--"), s.Argv...)
	case ModeTerminal:
		tmpl, err := o.template()
		if err != nil {
			return nil, "", err
		}
		argv = expand(tmpl, cwd, title, s.Argv)
	default:
		return nil, "", fmt.Errorf("open mode %q: want auto, tmux, terminal or here", mode)
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Dir = cwd
	if len(s.Env) > 0 {
		c.Env = append(os.Environ(), s.Env...)
	}
	return c, mode, nil
}

// Detach starts c in its own session so it outlives the caller, without waiting.
func Detach(c *exec.Cmd) error {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	c.Stdin, c.Stdout, c.Stderr = nil, nil, nil
	if err := c.Start(); err != nil {
		return err
	}
	go func() { _ = c.Wait() }() // reap it (tmux new-window exits at once)
	return nil
}

func (o Opener) template() (string, error) {
	if strings.TrimSpace(o.Terminal) != "" {
		if !strings.Contains(o.Terminal, "{argv}") {
			return o.Terminal + " {argv}", nil
		}
		return o.Terminal, nil
	}
	if t := strings.TrimSpace(o.Getenv("TERMINAL")); t != "" {
		base := filepath.Base(strings.Fields(t)[0])
		for _, k := range terminals {
			if k.bin == base {
				return k.tmpl, nil
			}
		}
		return t + " -e {argv}", nil
	}
	for _, k := range terminals {
		if _, err := o.LookPath(k.bin); err == nil {
			return k.tmpl, nil
		}
	}
	return "", fmt.Errorf("no terminal found: set %s (e.g. \"kitty --directory {cwd} {argv}\") or run inside tmux", EnvTerminal)
}

func expand(tmpl, cwd, title string, cmd []string) []string {
	var out []string
	for _, f := range strings.Fields(tmpl) {
		if f == "{argv}" {
			out = append(out, cmd...)
			continue
		}
		out = append(out, strings.NewReplacer("{cwd}", cwd, "{title}", title).Replace(f))
	}
	return out
}

func short(id string) string {
	id = strings.TrimPrefix(id, "sess_")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
