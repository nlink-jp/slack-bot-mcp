//go:build darwin || linux

package state

import (
	"errors"
	"os"
	"syscall"
)

// lock takes an exclusive lock on f without waiting. The lock goes with the
// process, so a watch that dies leaves none behind.
func lock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrLocked
	}
	return err
}
