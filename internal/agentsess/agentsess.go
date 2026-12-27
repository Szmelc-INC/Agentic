// Package agentsess finds the sessions of every agent harness on this machine
// (Claude Code, Codex, Gemini CLI, zcode/GLM, WrAPI agent runs, the local
// lane, centrala workspaces and autopilot workers) and knows how to resume
// each one in its own harness. Discovery only reads bounded parts of files
// (heads, tails, small metadata) and never writes anything.
package agentsess

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Harness names (palette names where one exists: see tui/palette.go).
const (
	Claude = "claude"
	Codex  = "codex"
	Gemini = "gemini"
	Zcode  = "zcode"
	Wrapi  = "wrapi"
	Local  = "local" // WrAPI agent runs of the local lane (ollama)
)

// Kinds refine a harness: a Claude session run as a centrala workspace or an
// autopilot worker, a WrAPI run of the local lane.
const (
	KindCentrala  = "centrala"
	KindAutopilot = "autopilot"
	KindLane      = "lane"
)

// LiveWithin: a session written to this recently is probably still open.
const LiveWithin = 2 * time.Minute

// Session is one resumable conversation or run.
type Session struct {
	Harness string    `json:"harness"`
	Kind    string    `json:"kind,omitempty"`
	ID      string    `json:"id"`
	Title   string    `json:"title,omitempty"`
	Cwd     string    `json:"cwd,omitempty"`
	Updated time.Time `json:"updated"`
	Status  string    `json:"status,omitempty"` // harness-reported (running, done, active, …)
	Path    string    `json:"path,omitempty"`   // the file or dir the session was read from
	Argv    []string  `json:"argv"`             // resume command, run in Cwd
	Env     []string  `json:"env,omitempty"`    // extra K=V for Argv
}

// Key is unique across harnesses.
func (s Session) Key() string { return s.Harness + ":" + s.ID }

// Label is the harness plus kind ("claude/autopilot").
func (s Session) Label() string {
	if s.Kind == "" {
		return s.Harness
	}
	return s.Harness + "/" + s.Kind
}

// Running: a WrAPI run by its status; any other session when its file
// moved within LiveWithin (centrala's active/done says nothing about a
// process, zcode's status is the last task's).
func (s Session) Running(now time.Time) bool {
	if s.Harness == Wrapi || s.Harness == Local {
		return s.Status == "running" || s.Status == "starting"
	}
	return !s.Updated.IsZero() && now.Sub(s.Updated) < LiveWithin
}

// Match reports whether every word of q occurs in harness, kind, id, title,
// cwd or status (case-insensitive). An empty q matches everything.
func (s Session) Match(q string) bool {
	hay := strings.ToLower(strings.Join([]string{s.Harness, s.Kind, s.ID, s.Title, s.Cwd, s.Status}, " "))
	for _, w := range strings.Fields(strings.ToLower(q)) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// Options locate the harness data. Zero fields default from Home.
type Options struct {
	Home        string // default $HOME
	ClaudeDir   string // ~/.claude/projects (CLAUDE_CONFIG_DIR/projects when set)
	CodexDir    string // ~/.codex ($CODEX_HOME)
	GeminiDir   string // ~/.gemini
	ZcodeDir    string // ~/.zcode
	WrapiState  string // ~/.local/state/wrapi ($XDG_STATE_HOME/wrapi)
	LaneDir     string // ~/.local/share/agentic/local-lane ($XDG_DATA_HOME/agentic/local-lane)
	CentralaDir string // ~/.centrala ($CENTRALA_ROOT)
	Harnesses   []string
}

func (o Options) withDefaults() Options {
	if o.Home == "" {
		o.Home, _ = os.UserHomeDir()
	}
	env := func(k string) string {
		if o.Home != "" && o.Home != homeDir() {
			return "" // a fake home (tests) ignores the real environment
		}
		return os.Getenv(k)
	}
	def := func(p *string, envKey, sub string, rel ...string) {
		if *p != "" {
			return
		}
		if v := env(envKey); v != "" {
			*p = filepath.Join(v, sub)
			return
		}
		*p = filepath.Join(append([]string{o.Home}, rel...)...)
	}
	def(&o.ClaudeDir, "CLAUDE_CONFIG_DIR", "projects", ".claude", "projects")
	def(&o.CodexDir, "CODEX_HOME", "", ".codex")
	def(&o.GeminiDir, "", "", ".gemini")
	def(&o.ZcodeDir, "", "", ".zcode")
	def(&o.WrapiState, "XDG_STATE_HOME", "wrapi", ".local", "state", "wrapi")
	def(&o.LaneDir, "XDG_DATA_HOME", "agentic/local-lane", ".local", "share", "agentic", "local-lane")
	def(&o.CentralaDir, "CENTRALA_ROOT", "", ".centrala")
	return o
}

func homeDir() string { h, _ := os.UserHomeDir(); return h }

// source lists the sessions of one harness.
type source struct {
	name string
	list func(o Options) ([]Session, error)
}

var sources = []source{
	{Claude, listClaude},
	{Codex, listCodex},
	{Gemini, listGemini},
	{Zcode, listZcode},
	{Wrapi, listWrapi}, // also yields Local
}

// Names lists the harnesses Discover knows, in display order.
func Names() []string { return []string{Claude, Codex, Gemini, Zcode, Wrapi, Local} }

// Discover lists every session, newest first. A harness that is not
// installed contributes nothing; read errors are joined, never fatal.
func Discover(o Options) ([]Session, error) {
	o = o.withDefaults()
	want := map[string]bool{}
	for _, h := range o.Harnesses {
		want[strings.ToLower(h)] = true
	}
	var out []Session
	var errs []error
	for _, src := range sources {
		if len(want) > 0 && !want[src.name] && !(src.name == Wrapi && want[Local]) &&
			!(src.name == Claude && (want[KindCentrala] || want[KindAutopilot])) {
			continue
		}
		ss, err := src.list(o)
		if err != nil {
			errs = append(errs, err)
		}
		out = append(out, ss...)
	}
	out = foldCentrala(o, out)
	if len(want) > 0 {
		kept := out[:0]
		for _, s := range out {
			if want[s.Harness] || want[s.Kind] {
				kept = append(kept, s)
			}
		}
		out = kept
	}
	Sort(out)
	return out, errors.Join(errs...)
}

// Sort orders newest first, then by key.
func Sort(ss []Session) {
	sort.SliceStable(ss, func(i, j int) bool {
		if !ss[i].Updated.Equal(ss[j].Updated) {
			return ss[i].Updated.After(ss[j].Updated)
		}
		return ss[i].Key() < ss[j].Key()
	})
}

// Find returns the session whose key or id equals ref, else the only one
// whose id starts with ref.
func Find(ss []Session, ref string) (Session, error) {
	var hits []Session
	for _, s := range ss {
		if s.Key() == ref || s.ID == ref {
			return s, nil
		}
		if strings.HasPrefix(s.ID, ref) {
			hits = append(hits, s)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return Session{}, errors.New("no session " + ref)
	}
	return Session{}, errors.New("ambiguous session " + ref)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func modTime(p string) time.Time {
	if fi, err := os.Stat(p); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}
