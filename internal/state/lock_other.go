//go:build !(darwin || linux)

package state

import "os"

// lock is not supported here: a second watch on the same directory is not
// refused on this system.
func lock(*os.File) error { return nil }
