package tools

import (
	"os"
	"syscall"
	"unsafe"
)

// openNoFollow opens a file for reading, refusing a link as its last part.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// canRealPath: realPath can answer here; when it does not, the file is
// refused.
const canRealPath = true

// realPath asks the system where an open file is (fcntl F_GETPATH), every
// link resolved: the checks made on the path are made again on the file
// actually opened.
func realPath(f *os.File) (string, bool) {
	buf := make([]byte, 1024) // MAXPATHLEN, which F_GETPATH needs
	if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); e != 0 {
		return "", false
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i]), i > 0
		}
	}
	return "", false
}
