package agentsess

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// listZcode: ~/.zcode/v2/sessions/<hash>/sess_*.json; only the leading
// "meta" object is decoded. `zcode --resume sess_…` in its workspace.
func listZcode(o Options) ([]Session, error) {
	files, _ := filepath.Glob(filepath.Join(o.ZcodeDir, "v2", "sessions", "*", "sess_*.json"))
	var out []Session
	for _, p := range files {
		m, ok := readZcodeMeta(p)
		if !ok {
			continue
		}
		s := Session{Harness: Zcode, ID: m.TaskID, Title: oneLine(m.Title, 120), Cwd: m.WorkspacePath, Status: m.Status, Path: p}
		if s.ID == "" {
			s.ID = trimExt(filepath.Base(p))
		}
		if m.UpdatedAt > 0 {
			s.Updated = time.UnixMilli(m.UpdatedAt)
		} else {
			s.Updated = modTime(p)
		}
		s.Argv = []string{"zcode", "--resume", s.ID}
		out = append(out, s)
	}
	return out, nil
}

type zcodeMeta struct {
	TaskID        string `json:"taskId"`
	Title         string `json:"title"`
	WorkspacePath string `json:"workspacePath"`
	UpdatedAt     int64  `json:"updatedAt"`
	Status        string `json:"status"`
}

func readZcodeMeta(p string) (zcodeMeta, bool) {
	var m zcodeMeta
	f, err := os.Open(p)
	if err != nil {
		return m, false
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return m, false
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return m, false
		}
		if k == "meta" {
			return m, dec.Decode(&m) == nil
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return m, false
		}
	}
	return m, false
}

func trimExt(n string) string { return n[:len(n)-len(filepath.Ext(n))] }
