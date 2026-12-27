package source

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SetPath is the file next to keysFile listing the non-null top-level keys.
func SetPath(keysFile string) string {
	return strings.TrimSuffix(keysFile, ".json") + "-set.json"
}

// Record appends one usage-endpoint reading to samples (snapshot JSONL
// format, session "oauth") and keeps keysFile = the sorted key names of the
// response (values never stored) so new fields (promo, extra windows) show
// up. SetPath(keysFile) lists the top-level keys whose value is not null
// (names only: a placeholder such as promo_credits turning non-null may be a
// promo). Raw nullability is kept: a window without resets_at gets no reset.
// Errors are ignored by callers: recording must never break a reading.
func Record(body []byte, now time.Time, samples, keysFile string) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return err
	}
	if keysFile != "" {
		writeKeys(raw, keysFile)
	}
	if samples == "" {
		return nil
	}
	line := map[string]any{"ts": now.Unix(), "session": "oauth"}
	for name, pre := range map[string]string{"five_hour": "h5", "seven_day": "d7"} {
		var w usageWindow
		if json.Unmarshal(raw[name], &w) != nil {
			continue
		}
		u := w.UtilizationPrecise
		if u == nil {
			u = w.Utilization
		}
		if u == nil || w.ResetsAt == nil {
			continue
		}
		t, err := time.Parse(time.RFC3339, *w.ResetsAt)
		if err != nil {
			continue
		}
		line[pre], line[pre+"_reset"] = *u, t.Unix()
	}
	b, err := json.Marshal(line)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(samples), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(samples, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

func writeKeys(raw map[string]json.RawMessage, path string) {
	var keys, set []string
	for k, v := range raw {
		keys = append(keys, k)
		if !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			set = append(set, k)
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(v, &sub) == nil {
			for s := range sub {
				keys = append(keys, k+"."+s)
			}
		}
	}
	writeNames(keys, path)
	writeNames(set, SetPath(path))
}

// writeNames atomically stores a sorted name list, skipping unchanged files.
func writeNames(names []string, path string) {
	if names == nil {
		names = []string{}
	}
	sort.Strings(names)
	b, _ := json.MarshalIndent(names, "", " ")
	if old, err := os.ReadFile(path); err == nil && string(old) == string(b) {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	tmp := path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}
