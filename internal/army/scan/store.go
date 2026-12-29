package scan

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/Szmelc-INC/Agentic/internal/army"
	"github.com/Szmelc-INC/Agentic/internal/sys"
)

// Cache holds the last complete result of every root.
type Cache struct {
	Version int                   `json:"version"`
	Roots   map[string]RootResult `json:"roots"`
}

// CachePath is <data>/scan.json ($XDG_DATA_HOME/agentic).
func CachePath() string { return filepath.Join(army.DataDir(), "scan.json") }

// Load reads the cache; a missing file is an empty cache.
func Load(path string) (Cache, error) {
	c := Cache{Version: 1, Roots: map[string]RootResult{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return Cache{Version: 1, Roots: map[string]RootResult{}}, err
	}
	if c.Roots == nil {
		c.Roots = map[string]RootResult{}
	}
	return c, nil
}

// Save replaces one root in the cache file: under a lock, atomically, mode
// 0600 (the paths of key files are nobody else's business). Cached paths
// below the root and on the same mount are covered by it and dropped; the
// walk never entered other mounts, so their results stay.
func Save(path string, r RootResult) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := sys.Lock(lock); err != nil {
		return err
	}
	c, _ := Load(path) // an unreadable cache is only a cache: start over
	for p, o := range c.Roots {
		if !o.Mount && o.On == r.On && under(p, r.Path) {
			delete(c.Roots, p)
		}
	}
	c.Roots[r.Path] = r
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".scan-*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// List returns the cached roots by path.
func (c Cache) List() []RootResult {
	out := make([]RootResult, 0, len(c.Roots))
	for _, r := range c.Roots {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Items merges the items of every root: by kind, models largest first, the
// rest by name and path.
func (c Cache) Items() map[string][]Item {
	out := map[string][]Item{}
	seen := map[[3]string]bool{}
	for _, r := range c.List() {
		for _, it := range r.Items {
			if k := [3]string{it.Kind, it.Name, it.Path}; !seen[k] {
				seen[k] = true
				out[it.Kind] = append(out[it.Kind], it)
			}
		}
	}
	for kind, l := range out {
		sort.SliceStable(l, func(i, j int) bool {
			a, b := l[i], l[j]
			switch {
			case kind == KindModel && a.Size != b.Size:
				return a.Size > b.Size
			case kind == KindSession && a.Count != b.Count:
				return a.Count > b.Count
			case a.Name != b.Name:
				return a.Name < b.Name
			}
			return a.Path < b.Path
		})
	}
	return out
}
