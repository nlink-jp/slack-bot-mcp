// Package state keeps the watch's files in its state directory (design §4.7):
// each written whole through a temporary file, synced and renamed, mode 0600;
// a file that cannot be read is set aside and started again empty, since
// catchup makes up what it held.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The files (design §4.7).
const (
	LockFile      = "state.lock"
	AliveFile     = "alive.json"
	CoverageFile  = "coverage.json"
	WatchedFile   = "watched.json"
	QueueFile     = "queue.jsonl"
	ReactionsFile = "reactions.json"
	SeqFile       = "seq.json"
	OwnPostsFile  = "own_posts.json"
)

// keepBroken is how many set-aside copies of a file are kept.
const keepBroken = 3

// maxFile bounds a JSON state file read whole (the queue is read by line).
const maxFile = 64 << 20

// ErrLocked: another watch holds the directory.
var ErrLocked = errors.New("another watch is using this state directory")

// Dir is an open state directory.
type Dir struct {
	path string
	lock *os.File
	// Log reports what was set aside; the default writes nothing.
	Log func(string)
	// Now is the clock for the names of set-aside files.
	Now func() time.Time
}

// Open makes the directory (0700) if it is missing and takes its lock.
func Open(path string) (*Dir, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, fmt.Errorf("making the state directory: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(path, LockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the state lock: %w", err)
	}
	if err := lock(f); err != nil {
		f.Close()
		if errors.Is(err, ErrLocked) {
			return nil, fmt.Errorf("%w (%s)", ErrLocked, path)
		}
		return nil, fmt.Errorf("locking the state directory: %w", err)
	}
	return &Dir{path: path, lock: f, Log: func(string) {}, Now: time.Now}, nil
}

// Close releases the lock.
func (d *Dir) Close() error { return d.lock.Close() }

// Path is the directory.
func (d *Dir) Path() string { return d.path }

// Read reads name into v. It reports false when the file is missing, and also
// when it could not be read: such a file is set aside and logged.
func (d *Dir) Read(name string, v any) bool {
	p := filepath.Join(d.path, name)
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		d.setAside(name, err)
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err == nil && (!st.Mode().IsRegular() || st.Size() > maxFile) {
		err = fmt.Errorf("not a regular file of at most %d bytes", maxFile)
	}
	if err == nil {
		dec := json.NewDecoder(f)
		dec.DisallowUnknownFields()
		err = dec.Decode(v)
	}
	if err != nil {
		f.Close()
		d.setAside(name, err)
		return false
	}
	return true
}

// Write writes v as name.
func (d *Dir) Write(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return d.WriteBytes(name, append(b, '\n'))
}

// WriteBytes replaces name with b: a temporary file, mode 0600 set on it (a
// rename keeps the temporary file's mode), synced, then renamed.
func (d *Dir) WriteBytes(name string, b []byte) error {
	tmp, err := os.CreateTemp(d.path, "."+name+".*")
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(d.path, name)); err != nil {
		return err
	}
	ok = true
	return nil
}

// setAside renames a file that could not be read to name.broken-<time> and
// keeps the newest keepBroken of them.
func (d *Dir) setAside(name string, why error) {
	p := filepath.Join(d.path, name)
	aside := p + ".broken-" + d.Now().UTC().Format("20060102T150405.000000000Z")
	if err := os.Rename(p, aside); err != nil {
		d.Log(fmt.Sprintf("state: %s cannot be read (%v) or set aside (%v); starting it empty", name, why, err))
		return
	}
	d.Log(fmt.Sprintf("state: %s cannot be read (%v); set aside as %s and started empty", name, why, filepath.Base(aside)))
	old, _ := filepath.Glob(p + ".broken-*")
	sort.Strings(old)
	for len(old) > keepBroken {
		if strings.HasPrefix(filepath.Base(old[0]), name+".broken-") {
			os.Remove(old[0])
		}
		old = old[1:]
	}
}
