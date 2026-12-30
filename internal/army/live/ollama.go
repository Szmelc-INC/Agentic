// Package live reads what this machine can use right now: the Ollama models on
// disk as workers the planner can size (Discover, Sync), and one document of
// every free resource with its capacity per day (Collect, Markdown).
package live

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

const (
	refTokens = 12100 // request size the speed estimate refers to
	maxWindow = 32768 // context assumed to fit next to the weights; models claim far more
	// Measured: a 27B Q4 model (16.5 GiB) needs 33 s for refTokens in and 1.1K out.
	secPerGiB  = 2.0
	minLatency = 3.0
)

// Model is one Ollama model on disk (/api/tags).
type Model struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Details struct {
		Context int `json:"context_length"`
	} `json:"details"`
	Capabilities []string `json:"capabilities"`
}

// Chat reports whether the model writes text. Servers too old to list
// capabilities get the benefit of the doubt.
func (m Model) Chat() bool {
	return len(m.Capabilities) == 0 || slices.Contains(m.Capabilities, "completion")
}

// Models lists the models on disk; nothing is loaded.
func Models(ctx context.Context, base string) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", req.URL, resp.StatusCode)
	}
	var out struct {
		Models []Model `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("%s: %w", req.URL, err)
	}
	return out.Models, nil
}

var slugRe = regexp.MustCompile(`[^a-z0-9._]+`)

func slug(tag string) string {
	return "ollama-" + strings.Trim(slugRe.ReplaceAllString(strings.ToLower(strings.TrimSuffix(tag, ":latest")), "-"), "-")
}

// Workers turns the chat models into workers. Speed is an estimate from the
// file size and quality is unknown, so they are "untested": the planner uses
// one only when it is named with --only.
func Workers(models []Model) roster.Roster {
	names := map[string]int{}
	for _, m := range models {
		names[slug(m.Name)]++
	}
	var r roster.Roster
	for _, m := range models {
		if !m.Chat() {
			continue
		}
		name := slug(m.Name)
		if names[name] > 1 { // two tags, one slug: the hash keeps names stable whatever the order
			h := fnv.New32a()
			h.Write([]byte(m.Name))
			name = fmt.Sprintf("%s-%08x", name, h.Sum32())
		}
		window := maxWindow
		if c := m.Details.Context; c > 0 {
			window = min(window, c)
		}
		gib := float64(m.Size) / (1 << 30)
		r.Workers = append(r.Workers, roster.Worker{
			Name: name, Title: "Ollama " + m.Name, Covers: []string{"ollama:" + m.Name},
			Kind: "local", Tier: "mass", Keys: []string{"-"}, Parallel: 1, Private: true, Cost: "free", Status: "untested",
			Buckets: []roster.Bucket{{Name: "gpu", Models: []string{m.Name}}},
			Window:  window, Output: min(4096, window/4),
			Latency: max(minLatency, float64(int(gib*secPerGiB*10))/10), RefTokens: refTokens,
			Use: "Found on disk, not benchmarked: name it with --only, bake off first.",
			Notes: fmt.Sprintf("- %.1f GiB on disk. Latency is a guess: %.0f s per GiB for %s tokens, cold load not included [C].\n"+
				"- Window capped at %s tokens; the model's own limit is %s [DOC].",
				gib, secPerGiB, roster.Short(refTokens), roster.Short(int64(window)), roster.Short(int64(m.Details.Context))),
		})
	}
	return r
}

// Sync writes the workers for models to the cache file read by roster.LoadWith.
func Sync(path string, models []Model) (roster.Roster, error) {
	r := Workers(models)
	if err := r.Validate(); err != nil {
		return r, err
	}
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return r, err
	}
	return r, writeFile(path, append(b, '\n'))
}

// writeFile replaces path atomically.
func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
