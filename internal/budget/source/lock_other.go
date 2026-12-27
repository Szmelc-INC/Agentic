//go:build !unix || solaris || aix

package source

import "os"

// lockFile does nothing here: without flock(2) two simultaneous callers may
// send one request each, which only costs a little of the allowance.
func lockFile(*os.File) error { return nil }
