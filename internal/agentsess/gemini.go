package agentsess

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const geminiWholeMax = 4 << 20 // a .json chat bigger than this is read for its id only

// listGemini: ~/.gemini/tmp/<project>/chats/session-*.json[l]; <project> is a
// name from projects.json or the sha256 of the project path, the path is in
// its .project_root when present. `gemini --resume UUID` in the project dir.
func listGemini(o Options) ([]Session, error) {
	files, _ := filepath.Glob(filepath.Join(o.GeminiDir, "tmp", "*", "chats", "session-*.json*"))
	if len(files) == 0 {
		return nil, nil
	}
	roots := geminiRoots(o.GeminiDir)
	var out []Session
	for _, p := range files {
		if !strings.HasSuffix(p, ".json") && !strings.HasSuffix(p, ".jsonl") {
			continue
		}
		s, ok := readGemini(p)
		if !ok {
			continue
		}
		proj := filepath.Base(filepath.Dir(filepath.Dir(p)))
		s.Cwd = roots[proj]
		s.Harness, s.Path, s.Updated = Gemini, p, modTime(p)
		s.Argv = []string{"gemini", "--resume", s.ID}
		out = append(out, s)
	}
	return out, nil
}

// geminiRoots maps a tmp/<project> dir name to the project path.
func geminiRoots(dir string) map[string]string {
	m := map[string]string{}
	var pj struct {
		Projects map[string]string `json:"projects"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, "projects.json")); err == nil && json.Unmarshal(b, &pj) == nil {
		for path, name := range pj.Projects {
			m[name] = path
			h := sha256.Sum256([]byte(path))
			m[hex.EncodeToString(h[:])] = path
		}
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "tmp"))
	for _, e := range ents {
		if b, err := os.ReadFile(filepath.Join(dir, "tmp", e.Name(), ".project_root")); err == nil {
			if r := strings.TrimSpace(string(b)); r != "" {
				m[e.Name()] = r
			}
		}
	}
	return m
}

type geminiMsg struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

type geminiChat struct {
	SessionID string      `json:"sessionId"`
	Messages  []geminiMsg `json:"messages"`
	Set       *struct {
		Messages []geminiMsg `json:"messages"`
	} `json:"$set"`
}

func readGemini(p string) (Session, bool) {
	var s Session
	f, err := os.Open(p)
	if err != nil {
		return s, false
	}
	defer f.Close()
	title := func(ms []geminiMsg) {
		for _, m := range ms {
			if s.Title == "" && m.Type == "user" {
				s.Title = oneLine(geminiText(m.Content), 120)
			}
		}
	}
	if strings.HasSuffix(p, ".jsonl") {
		br := bufio.NewReaderSize(io.LimitReader(f, headBytes), 64<<10)
		for s.Title == "" {
			line, err := br.ReadBytes('\n')
			var c geminiChat
			if len(line) > 0 && json.Unmarshal(bytes.TrimSpace(line), &c) == nil {
				if s.ID == "" {
					s.ID = c.SessionID
				}
				title(c.Messages)
				if c.Set != nil {
					title(c.Set.Messages)
				}
				var m geminiMsg
				if json.Unmarshal(bytes.TrimSpace(line), &m) == nil {
					title([]geminiMsg{m})
				}
			}
			if err != nil {
				break
			}
		}
		return s, s.ID != ""
	}
	fi, err := f.Stat()
	if err != nil {
		return s, false
	}
	if fi.Size() > geminiWholeMax {
		head := make([]byte, 4096)
		n, _ := io.ReadFull(f, head)
		s.ID = idFromHead(head[:n])
		return s, s.ID != ""
	}
	var c geminiChat
	if json.NewDecoder(f).Decode(&c) != nil {
		return s, false
	}
	s.ID = c.SessionID
	title(c.Messages)
	return s, s.ID != ""
}

// idFromHead pulls "sessionId":"…" out of a JSON prefix.
func idFromHead(b []byte) string {
	k := []byte(`"sessionId"`)
	i := bytes.Index(b, k)
	if i < 0 {
		return ""
	}
	rest := b[i+len(k):]
	q1 := bytes.IndexByte(rest, '"')
	if q1 < 0 {
		return ""
	}
	rest = rest[q1+1:]
	q2 := bytes.IndexByte(rest, '"')
	if q2 < 0 {
		return ""
	}
	return string(rest[:q2])
}

func geminiText(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return realText(str)
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		for _, p := range parts {
			if t := realText(p.Text); t != "" {
				return t
			}
		}
	}
	return ""
}
