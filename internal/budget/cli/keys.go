package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Szmelc-INC/Agentic/internal/budget/alert"
	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/source"
)

// keysSeen is what watchKeys already announced: every key name ever seen and
// the top-level keys that were non-null at the last announcement. Names only.
type keysSeen struct {
	Keys []string `json:"keys"`
	Set  []string `json:"set"`
}

// promoLike reports whether a key name reads like a promotion placeholder
// (promo_credits, omelette_promotional, amber_cistern_offer, ...).
func promoLike(k string) bool {
	for _, w := range []string{"promo", "offer", "bonus", "gift", "holiday"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

func readNames(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var v []string
	return v, json.Unmarshal(b, &v)
}

// watchKeys announces key names new to the usage-endpoint response and
// top-level keys that turned non-null since the last run (a placeholder such
// as promo_credits being filled may be a promo that scales both windows, which
// the measured ratio cannot see). The first run only seeds. It returns how
// many notifications failed (they retry next run).
func (e *env) watchKeys(dry bool) (int, error) {
	keysPath := config.OAuthKeysPath()
	keys, err := readNames(keysPath)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil // no live reading yet
	} else if err != nil {
		return 0, err
	}
	set, err := readNames(source.SetPath(keysPath))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	seenPath := config.OAuthKeysSeenPath()
	var seen keysSeen
	b, err := os.ReadFile(seenPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if dry {
			return 0, nil
		}
		return 0, saveSeen(seenPath, keysSeen{Keys: keys, Set: set})
	case err != nil:
		return 0, err
	case json.Unmarshal(b, &seen) != nil:
		return 0, fmt.Errorf("%s: bad JSON", seenPath)
	}
	var added, filled []string
	for _, k := range keys {
		if !slices.Contains(seen.Keys, k) {
			added = append(added, k)
		}
	}
	for _, k := range set {
		if !slices.Contains(seen.Set, k) {
			filled = append(filled, k)
		}
	}
	next := keysSeen{Keys: union(seen.Keys, keys), Set: set}
	if len(added) == 0 && len(filled) == 0 {
		if dry || slices.Equal(next.Set, seen.Set) && len(next.Keys) == len(seen.Keys) {
			return 0, nil
		}
		return 0, saveSeen(seenPath, next) // a key went back to null: re-arm it
	}
	a := keysAlert(added, filled)
	if dry {
		fmt.Printf("would send [%s] %s: %s\n", a.Severity, a.Title, a.Desc)
		return 0, nil
	}
	if err := notify(e.cfg, a); err != nil {
		fmt.Fprintf(os.Stderr, "notify %s failed: %v\n", a.ID, err)
		return 1, nil
	}
	fmt.Printf("sent [%s] %s\n", a.Severity, a.Title)
	return 0, saveSeen(seenPath, next)
}

// keysAlert names the keys only: values are never stored or sent.
func keysAlert(added, filled []string) alert.Alert {
	a := alert.Alert{ID: "oauth-keys", Severity: "ok", Title: "Claude usage endpoint changed"}
	var promo []string
	for _, k := range filled {
		if promoLike(k) {
			promo = append(promo, k)
		}
	}
	var desc []string
	if len(promo) > 0 {
		a.Severity, a.Title = "warn", "Claude usage endpoint: possible promo ("+strings.Join(promo, ", ")+" set)"
		desc = append(desc, "A promo that scales both windows is invisible to the measured ratio. "+
			"Check the usage page, then `claude-budget promo set --factor F --until DATE`.")
	}
	if len(added) > 0 {
		desc = append(desc, "New keys: "+strings.Join(added, ", "))
	}
	if len(filled) > 0 {
		desc = append(desc, "Now non-null: "+strings.Join(filled, ", "))
	}
	a.Desc = strings.Join(desc, "\n")
	return a
}

func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, k := range b {
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func saveSeen(path string, s keysSeen) error {
	if s.Keys == nil {
		s.Keys = []string{}
	}
	if s.Set == nil {
		s.Set = []string{}
	}
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
