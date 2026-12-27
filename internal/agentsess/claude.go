package agentsess

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	headBytes = 512 << 10 // how much of a transcript's head is read
	tailBytes = 64 << 10  // and of its tail (renames land there)
)

// listClaude: ~/.claude/projects/<slug>/<uuid>.jsonl (top level only; the
// subagents/ dirs are not resumable). `claude --resume ID` in the session cwd.
func listClaude(o Options) ([]Session, error) {
	files, err := filepath.Glob(filepath.Join(o.ClaudeDir, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, p := range files {
		fi, err := os.Stat(p)
		if err != nil || fi.Size() == 0 {
			continue
		}
		s := readClaude(p, fi.Size())
		s.Harness, s.Path, s.Updated = Claude, p, fi.ModTime()
		if s.ID == "" {
			s.ID = strings.TrimSuffix(filepath.Base(p), ".jsonl")
		}
		if s.Cwd == "" && s.Title == "" {
			continue // queue-only or empty stub
		}
		s.Argv = []string{"claude", "--resume", s.ID}
		out = append(out, s)
	}
	return out, nil
}

type claudeLine struct {
	Type        string `json:"type"`
	SessionID   string `json:"sessionId"`
	Cwd         string `json:"cwd"`
	CustomTitle string `json:"customTitle"`
	Summary     string `json:"summary"`
	IsMeta      bool   `json:"isMeta"`
	Message     struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func readClaude(p string, size int64) Session {
	var s Session
	f, err := os.Open(p)
	if err != nil {
		return s
	}
	defer f.Close()
	var custom, first string
	scan := func(r io.Reader, skipFirst bool) {
		br := bufio.NewReaderSize(r, 64<<10)
		for i := 0; ; i++ {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 && !(skipFirst && i == 0) {
				var l claudeLine
				if json.Unmarshal(bytes.TrimSpace(line), &l) == nil {
					if s.ID == "" && l.SessionID != "" {
						s.ID = l.SessionID
					}
					if s.Cwd == "" && l.Cwd != "" {
						s.Cwd = l.Cwd
					}
					if l.Type == "custom-title" && l.CustomTitle != "" {
						custom = l.CustomTitle
					}
					if first == "" && l.Type == "user" && !l.IsMeta && l.Message.Role == "user" {
						first = userText(l.Message.Content)
					}
				}
			}
			if err != nil {
				return
			}
		}
	}
	scan(io.LimitReader(f, headBytes), false)
	if size > headBytes {
		if _, err := f.Seek(max(headBytes, size-tailBytes), io.SeekStart); err == nil {
			scan(f, true) // the first line there is cut
		}
	}
	s.Title = oneLine(firstNonEmpty(custom, first), 120)
	return s
}

// userText is the first real text of a user message (not a command echo,
// a tool result or an injected reminder).
func userText(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return realText(str)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		for _, p := range parts {
			if p.Type == "text" {
				if t := realText(p.Text); t != "" {
					return t
				}
			}
		}
	}
	return ""
}

func realText(t string) string {
	t = strings.TrimSpace(t)
	if t == "" || strings.HasPrefix(t, "<") || strings.HasPrefix(t, "Caveat:") {
		return ""
	}
	return t
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
