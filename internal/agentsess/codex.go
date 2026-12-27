package agentsess

import (
	"bufio"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// listCodex: ~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl; names from
// session_index.jsonl (the last line of an id wins). `codex resume ID` in cwd.
func listCodex(o Options) ([]Session, error) {
	root := filepath.Join(o.CodexDir, "sessions")
	if _, err := os.Stat(root); err != nil {
		return nil, nil
	}
	names := codexNames(filepath.Join(o.CodexDir, "session_index.jsonl"))
	var out []Session
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), "rollout-") || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		s, ok := readCodex(p)
		if !ok {
			return nil
		}
		if n := names[s.ID]; n != "" && n != "New voice chat" {
			s.Title = oneLine(n, 120)
		}
		s.Harness, s.Path, s.Updated = Codex, p, modTime(p)
		s.Argv = []string{"codex", "resume", s.ID}
		out = append(out, s)
		return nil
	})
	return out, err
}

func codexNames(p string) map[string]string {
	m := map[string]string{}
	f, err := os.Open(p)
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var l struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.ID != "" && l.Name != "" {
			m[l.ID] = l.Name
		}
	}
	return m
}

func readCodex(p string) (Session, bool) {
	var s Session
	f, err := os.Open(p)
	if err != nil {
		return s, false
	}
	defer f.Close()
	// The session_meta line carries the whole system prompt: no Scanner (64 KB cap).
	br := bufio.NewReaderSize(io.LimitReader(f, headBytes), 64<<10)
	var first, fallback string
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var l struct {
				Type    string `json:"type"`
				Payload struct {
					ID      string `json:"id"`
					Cwd     string `json:"cwd"`
					Type    string `json:"type"`
					Role    string `json:"role"`
					Message string `json:"message"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &l) == nil {
				pl := l.Payload
				switch {
				case l.Type == "session_meta":
					s.ID, s.Cwd = pl.ID, pl.Cwd
				case l.Type == "event_msg" && pl.Type == "user_message" && first == "":
					first = realText(pl.Message)
				case l.Type == "response_item" && pl.Role == "user" && fallback == "":
					for _, c := range pl.Content {
						if t := realText(c.Text); t != "" && !strings.HasPrefix(t, "# AGENTS.md") {
							fallback = t
							break
						}
					}
				}
			}
		}
		if err != nil || (s.ID != "" && first != "") {
			break
		}
	}
	s.Title = oneLine(firstNonEmpty(first, fallback), 120)
	return s, s.ID != ""
}
