//go:build !linux

package scan

import "errors"

func lowerPriority() string { return "normal priority" }

func usage(string) (files, bytes int64, err error) {
	return 0, 0, errors.New("no filesystem totals on this system")
}
