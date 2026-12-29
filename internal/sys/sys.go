// Package sys holds the few operating system calls that differ between Unix
// and Windows, so the packages above it build for both.
package sys

import (
	"errors"
	"os"
	"syscall"
)

// Lock waits for an exclusive lock on f; closing f releases it.
func Lock(f *os.File) error {
	_, err := lock(f, true)
	return err
}

// TryLock is Lock without waiting; false without an error = held by someone else.
func TryLock(f *os.File) (bool, error) { return lock(f, false) }

// Refused reports whether err means that nothing listens on the address.
func Refused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, connRefused)
}
