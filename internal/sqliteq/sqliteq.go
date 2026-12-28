// Package sqliteq queries a SQLite file read-only through the sqlite3 CLI, so
// the binaries need no SQLite driver. A missing CLI is exec.ErrNotFound.
package sqliteq

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Rows runs query on db and decodes the result rows into a slice of T (by
// column name, like JSON). The query is not escaped: pass constants only.
func Rows[T any](ctx context.Context, db, query string) ([]T, error) {
	cmd := exec.CommandContext(ctx, "sqlite3", "-init", os.DevNull, "-batch", "-readonly", "-json",
		"-cmd", ".timeout 2000", db, query)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("sqlite3: %w: %.200s", err, msg)
		}
		return nil, fmt.Errorf("sqlite3: %w", err)
	}
	if len(bytes.TrimSpace(out)) == 0 { // -json prints nothing for no rows
		return nil, nil
	}
	var rows []T
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("sqlite3 output: %w", err)
	}
	return rows, nil
}
