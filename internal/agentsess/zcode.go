package agentsess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/sqliteq"
)

// listZcode: ~/.zcode/v2/sessions/<hash>/sess_*.json; only the leading
// "meta" object is decoded. Sessions of the zcode CLI are only in its database.
// `zcode --resume sess_…` in its workspace.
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
	seen := make(map[string]bool, len(out))
	for _, s := range out {
		seen[s.ID] = true
	}
	cli, err := listZcodeCLI(o)
	for _, s := range cli {
		if !seen[s.ID] {
			out = append(out, s)
		}
	}
	return out, err
}

// listZcodeCLI: the session table of ~/.zcode/cli/db/db.sqlite, without
// subagent children, side chats and deleted sessions. Optional: without the
// sqlite3 CLI it lists nothing.
func listZcodeCLI(o Options) ([]Session, error) {
	db := filepath.Join(o.ZcodeDir, "cli", "db", "db.sqlite")
	if _, err := os.Stat(db); err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := sqliteq.Rows[struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Dir     string `json:"directory"`
		Updated int64  `json:"time_updated"`
		Outcome string `json:"last_outcome"`
	}](ctx, db, `select id, substr(title,1,500) title, directory, time_updated, last_outcome from session
 where task_type='interactive' and time_deleted is null`)
	if errors.Is(err, exec.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("zcode %s: %w", db, err)
	}
	out := make([]Session, 0, len(rows))
	for _, r := range rows {
		out = append(out, Session{Harness: Zcode, ID: r.ID, Title: oneLine(r.Title, 120), Cwd: r.Dir, Status: r.Outcome, Path: db,
			Updated: time.UnixMilli(r.Updated), Argv: []string{"zcode", "--resume", r.ID}})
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
