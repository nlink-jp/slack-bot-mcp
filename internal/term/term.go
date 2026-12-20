// Package term reads a line from the terminal without showing it, for the
// tokens profile add asks for (design §1.4).
package term

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

// maxLine bounds what is read for one answer; a token is at most 512 bytes.
const maxLine = 4096

// ErrTooLong means a line was longer than this package reads.
var ErrTooLong = errors.New("the line is longer than 4096 bytes")

// IsTerminal reports whether f is a terminal.
func IsTerminal(f *os.File) bool {
	_, err := getState(int(f.Fd()))
	return err == nil
}

// ReadSecret reads one line from in. When in is a terminal, its echo is off
// while the line is typed, and is put back even on Ctrl-C.
func ReadSecret(in *os.File, r *bufio.Reader) (string, error) {
	fd := int(in.Fd())
	old, err := getState(fd)
	if err != nil {
		return ReadLine(r)
	}
	if err := setEcho(fd, old, false); err != nil {
		return "", err
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-stop:
			restore(fd, old)
			os.Exit(130)
		case <-done:
		}
	}()
	line, err := ReadLine(r)
	close(done)
	signal.Stop(stop)
	restore(fd, old)
	return line, err
}

// ReadLine reads one line, without its line ending.
func ReadLine(r *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		c, err := r.ReadByte()
		if err == io.EOF && b.Len() > 0 {
			break
		}
		if err != nil {
			return "", err
		}
		if c == '\n' {
			break
		}
		if b.Len() >= maxLine {
			return "", ErrTooLong
		}
		b.WriteByte(c)
	}
	return strings.TrimSuffix(b.String(), "\r"), nil
}
