package tools

import (
	"os"
	"strconv"
	"syscall"
)

// openNoFollow opens a file for reading, refusing a link as its last part.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// realPath asks the system where an open file is (/proc/self/fd), every
// link resolved: the checks made on the path are made again on the file
// canRealPath: realPath can answer here; when it does not, the file is
// refused.
const canRealPath = true

// actually opened.
func realPath(f *os.File) (string, bool) {
	p, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
	return p, err == nil && len(p) > 0 && p[0] == '/'
}
