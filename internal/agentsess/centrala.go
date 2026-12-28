package agentsess

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/Szmelc-INC/Agentic/internal/centrala"
)

// foldCentrala turns the Claude sessions of centrala workspaces into one
// row per workspace (kind centrala, or autopilot for worker workspaces),
// resumed through centrala's own launch line (settings, name, system prompt,
// env) with `--resume` of its newest session. Workspaces never started get a
// row too (`--continue`).
func foldCentrala(o Options, ss []Session) []Session {
	root := centrala.Abs(o.CentralaDir)
	wss, err := root.List()
	if err != nil || len(wss) == 0 {
		return ss
	}
	cfg, _ := root.LoadConfig()
	wsDir := filepath.Clean(root.WSDir()) + string(filepath.Separator)
	newest := map[string]Session{} // ws path → its newest claude session
	out := ss[:0:0]
	for _, s := range ss {
		if s.Harness == Claude && strings.HasPrefix(filepath.Clean(s.Cwd)+string(filepath.Separator), wsDir) {
			ws := filepath.Join(root.WSDir(), strings.SplitN(strings.TrimPrefix(filepath.Clean(s.Cwd), wsDir), string(filepath.Separator), 2)[0])
			if n, ok := newest[ws]; !ok || s.Updated.After(n.Updated) {
				newest[ws] = s
			}
			continue
		}
		out = append(out, s)
	}
	for _, w := range wss {
		s := Session{Harness: Claude, Kind: KindCentrala, ID: w.Name, Cwd: w.Path, Status: w.Status, Path: w.Path, Title: missionTitle(w)}
		if isWorker(w) {
			s.Kind = KindAutopilot
		}
		l := centrala.Launch{WS: w, Continue: true}
		if n, ok := newest[filepath.Clean(w.Path)]; ok {
			s.Updated = n.Updated
			if n.Title != "" && (s.Title == "" || strings.HasPrefix(s.Title, "(given in chat)")) {
				s.Title = n.Title
			}
			l = centrala.Launch{WS: w, Extra: []string{"--resume", n.ID}}
		} else {
			s.Updated = modTime(filepath.Join(w.Path, "MISSION.md"))
		}
		if argv, err := root.Args(cfg, l); err == nil {
			s.Argv = argv
		} else {
			s.Argv = []string{"centrala", "resume", w.Name}
		}
		s.Env = launchEnv(root.Env(cfg, w))
		out = append(out, s)
	}
	return out
}

func isWorker(w centrala.Workspace) bool {
	return strings.Contains(w.Name, "-ap-t-") || strings.HasPrefix(strings.TrimSpace(w.Mission), "AUTOPILOT WORKER")
}

// missionTitle: the SZTAB task of a worker, else the mission's first line.
func missionTitle(w centrala.Workspace) string {
	m := strings.TrimSpace(w.Mission)
	if i := strings.Index(m, "SZTAB T-"); i >= 0 && isWorker(w) {
		return oneLine("worker "+strings.TrimRight(strings.Fields(m[i+6:])[0], ".:,"), 120)
	}
	if line, _, _ := strings.Cut(m, "\n"); strings.TrimSpace(line) != "" {
		return oneLine(line, 120)
	}
	return w.Slug()
}

// launchEnv keeps the variables centrala sets for a launch, whatever the
// caller's environment holds (a tmux window gets the server's, not ours).
func launchEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains([]string{"CENTRALA_WS", "CENTRALA_ROOT", "CLAUDE_CODE_SHELL"}, k) {
			out = append(out, kv)
		}
	}
	return out
}
