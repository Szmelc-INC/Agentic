package shadow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// binSec is the grain of the agent count: an agent is active in a bin when it
// got at least one answer from the model there.
const binSec = 300

// Track is one agent (one transcript) and the times of its answers in epoch
// seconds. Subagents have transcripts of their own.
type Track struct {
	Sub   bool // a subagent of another session
	Times []int64
}

// Tracks are all agents.
type Tracks []Track

// ReadTracks collects the answers since the given time from the Claude Code
// transcripts under root. It keeps times only, never content. Answers of other
// models (sessions routed to another provider) do not burn the allowance and
// are left out; an answer copied into a resumed session or a fork counts once.
func ReadTracks(root string, since time.Time) (Tracks, error) {
	var out Tracks
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			return nil // a session removed meanwhile
		}
		if d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if i, err := d.Info(); err != nil || i.ModTime().Before(since) {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		if t := answers(f, since.Unix(), seen); len(t) > 0 {
			out = append(out, Track{Sub: filepath.Base(filepath.Dir(path)) == "subagents", Times: t})
		}
		return nil
	})
	return out, err
}

func answers(r io.Reader, since int64, seen map[string]bool) []int64 {
	var out []int64
	own := map[string]bool{} // one answer spans several lines of its transcript
	br := bufio.NewReaderSize(r, 256*1024)
	for {
		line, err := br.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"assistant"`)) && bytes.Contains(line, []byte(`"usage"`)) {
			var m struct {
				Type      string    `json:"type"`
				Timestamp time.Time `json:"timestamp"`
				Message   struct {
					ID    string          `json:"id"`
					Model string          `json:"model"`
					Usage json.RawMessage `json:"usage"`
				} `json:"message"`
			}
			id := &m.Message.ID
			if json.Unmarshal(line, &m) == nil && m.Type == "assistant" && len(m.Message.Usage) > 0 &&
				strings.HasPrefix(m.Message.Model, "claude-") && m.Timestamp.Unix() >= since &&
				(*id == "" || own[*id] || !seen[*id]) {
				own[*id], seen[*id] = true, true
				out = append(out, m.Timestamp.Unix())
			}
		}
		if err != nil {
			return out
		}
	}
}

// AgentMinutes sums, over all agents, the length of the bins of (from, to] in
// which the agent was active. main leaves the subagents out.
func (t Tracks) AgentMinutes(from, to time.Time) (all, main float64) {
	a, b := from.Unix(), to.Unix()
	for _, k := range t {
		var sec int64
		bins := map[int64]bool{}
		for _, ts := range k.Times {
			if i := (ts - a - 1) / binSec; ts > a && ts <= b && !bins[i] {
				bins[i] = true
				sec += min(binSec, b-a-i*binSec)
			}
		}
		all += float64(sec) / 60
		if !k.Sub {
			main += float64(sec) / 60
		}
	}
	return all, main
}
