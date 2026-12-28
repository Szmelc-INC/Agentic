package agentsess

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var taskLine = regexp.MustCompile(`(?m)^\s*Task (T-\d+:.*)$`)

// listWrapi: WrAPI agent runs, ~/.local/state/wrapi/agents/<id>/{run,status}.json
// (not the chat history: chats are not resumable). Runs working under the
// local lane's dir are harness Local. A running run opens its log
// (`wrapi agent log ID -f`, read-only), any other is resumed
// (`wrapi agent resume ID`).
func listWrapi(o Options) ([]Session, error) {
	files, _ := filepath.Glob(filepath.Join(o.WrapiState, "agents", "*", "run.json"))
	lane := filepath.Clean(o.LaneDir) + string(filepath.Separator)
	var out []Session
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var r struct {
			ID      string    `json:"id"`
			Task    string    `json:"task"`
			Dir     string    `json:"dir"`
			Driver  string    `json:"driver"`
			Created time.Time `json:"created"`
		}
		if json.Unmarshal(b, &r) != nil || r.ID == "" {
			continue
		}
		var st struct {
			Status  string    `json:"status"`
			Updated time.Time `json:"updated"`
		}
		if b, err := os.ReadFile(filepath.Join(filepath.Dir(p), "status.json")); err == nil {
			_ = json.Unmarshal(b, &st)
		}
		s := Session{Harness: Wrapi, ID: r.ID, Cwd: r.Dir, Status: st.Status, Path: filepath.Dir(p)}
		if strings.HasPrefix(filepath.Clean(r.Dir)+string(filepath.Separator), lane) {
			s.Harness, s.Kind = Local, KindLane
		}
		title := r.Task
		if m := taskLine.FindStringSubmatch(r.Task); m != nil {
			title = m[1]
		}
		s.Title = oneLine(title, 120)
		if r.Driver != "" {
			s.Title = oneLine("["+r.Driver+"] "+s.Title, 120)
		}
		s.Updated = st.Updated
		if lt := modTime(filepath.Join(filepath.Dir(p), "log.jsonl")); lt.After(s.Updated) {
			s.Updated = lt
		}
		if s.Updated.IsZero() {
			s.Updated = r.Created
		}
		if s.Status == "running" || s.Status == "starting" {
			s.Argv = []string{"wrapi", "agent", "log", s.ID, "-f"}
		} else {
			s.Argv = []string{"wrapi", "agent", "resume", s.ID}
		}
		out = append(out, s)
	}
	return out, nil
}
