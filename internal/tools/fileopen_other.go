//go:build !darwin && !linux

package tools

import "os"

// openNoFollow opens a file for reading; this system has no O_NOFOLLOW, and
// the link check before opening stands alone.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }

// canRealPath: this system cannot say where an open file is.
const canRealPath = false

// realPath cannot ask this system where an open file is.
func realPath(*os.File) (string, bool) { return "", false }
