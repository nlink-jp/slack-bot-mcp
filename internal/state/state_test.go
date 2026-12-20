package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) *Dir {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestOpenLocksAndMakesTheDirectory(t *testing.T) {
	d := open(t)
	if m := mode(t, d.Path()); m != 0o700 {
		t.Errorf("directory mode %o", m)
	}
	if _, err := Open(d.Path()); !errors.Is(err, ErrLocked) {
		t.Fatalf("a second Open: %v", err)
	}
	d.Close()
	d2, err := Open(d.Path())
	if err != nil {
		t.Fatalf("after Close: %v", err)
	}
	d2.Close()
}

type rec struct {
	A string `json:"a"`
}

func TestWriteAndRead(t *testing.T) {
	d := open(t)
	var r rec
	if d.Read(AliveFile, &r) {
		t.Fatal("read a missing file")
	}
	if err := d.Write(AliveFile, rec{"x"}); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, filepath.Join(d.Path(), AliveFile)); m != 0o600 {
		t.Errorf("file mode %o", m)
	}
	if !d.Read(AliveFile, &r) || r.A != "x" {
		t.Errorf("read %+v", r)
	}
	entries, _ := os.ReadDir(d.Path())
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("a temporary file was left: %s", e.Name())
		}
	}
}

func TestBrokenFilesAreSetAside(t *testing.T) {
	d := open(t)
	var logs []string
	d.Log = func(s string) { logs = append(logs, s) }
	n := 0
	d.Now = func() time.Time { n++; return time.Date(2026, 12, 20, 0, 0, n, 0, time.UTC) }
	p := filepath.Join(d.Path(), CoverageFile)
	for i, body := range []string{"{not json", `{"a":"x","unknown":1}`, `[1]`, "{", "{"} {
		os.WriteFile(p, []byte(body), 0o600)
		var r rec
		if d.Read(CoverageFile, &r) {
			t.Errorf("%d: read %q", i, body)
		}
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%d: the broken file is still in place", i)
		}
	}
	aside, _ := filepath.Glob(p + ".broken-*")
	if len(aside) != keepBroken {
		t.Errorf("%d set-aside copies kept, want %d", len(aside), keepBroken)
	}
	if len(logs) != 5 {
		t.Errorf("logged %d times", len(logs))
	}
}

func line(seq int64, body string) QueueItem {
	return QueueItem{Seq: seq, Line: []byte(fmt.Sprintf(`{"type":"stimulus","seq":%d,"text":%q}`, seq, body))}
}

func TestQueue(t *testing.T) {
	d := open(t)
	q := d.OpenQueue(3, 1<<20)
	for i := int64(1); i <= 3; i++ {
		if err := q.Append(line(i, "x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Append(line(4, "x")); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("a fourth entry: %v", err)
	}
	if m := mode(t, filepath.Join(d.Path(), QueueFile)); m != 0o600 {
		t.Errorf("queue mode %o", m)
	}
	if err := q.RemoveFront(); err != nil {
		t.Fatal(err)
	}
	// Reopened, the queue holds what was left, with the same seq.
	q = d.OpenQueue(3, 1<<20)
	if f, ok := q.Front(); !ok || f.Seq != 2 || q.Len() != 2 || q.LastSeq() != 3 {
		t.Fatalf("reopened: front %+v len %d last %d", f, q.Len(), q.LastSeq())
	}
	// The byte bound.
	q = d.OpenQueue(100, 200)
	if q.Fits(200) || !q.Fits(10) {
		t.Errorf("Fits: %v %v (bytes held %d)", q.Fits(200), q.Fits(10), q.bytes)
	}
	if err := q.Append(QueueItem{Seq: 9, Line: []byte("a\nb")}); err == nil {
		t.Error("a line with a newline was queued")
	}
}

func TestBrokenQueueIsSetAside(t *testing.T) {
	d := open(t)
	var logs []string
	d.Log = func(s string) { logs = append(logs, s) }
	for name, body := range map[string]string{
		"not json":    "{\n",
		"no seq":      `{"type":"stimulus"}` + "\n",
		"falling seq": `{"seq":2}` + "\n" + `{"seq":1}` + "\n",
		"a huge line": `{"seq":1,"t":"` + strings.Repeat("x", maxQueueLine) + `"}` + "\n",
	} {
		os.WriteFile(filepath.Join(d.Path(), QueueFile), []byte(body), 0o600)
		if q := d.OpenQueue(10, 1<<30); q.Len() != 0 {
			t.Errorf("%s: %d entries", name, q.Len())
		}
	}
	if len(logs) != 4 {
		t.Errorf("logged %d times", len(logs))
	}
	// A last line without a newline is still read, and the file is
	// written again with it, so the next append starts a line of its own.
	path := filepath.Join(d.Path(), QueueFile)
	os.WriteFile(path, []byte(`{"seq":1}`+"\n"+`{"seq":2}`), 0o600)
	q := d.OpenQueue(10, 1<<30)
	if q.Len() != 2 {
		t.Errorf("no final newline: %d entries", q.Len())
	}
	q.Append(line(3, "x"))
	if q = d.OpenQueue(10, 1<<30); q.Len() != 3 {
		t.Errorf("appended after a line without its newline: %d entries", q.Len())
	}
	// A cut last line (the watch stopped while appending) is dropped; the
	// lines before it are kept, not set aside.
	logs = nil
	os.WriteFile(path, []byte(`{"seq":1}`+"\n"+`{"seq":2}`+"\n"+`{"seq":3,"te`), 0o600)
	if q := d.OpenQueue(10, 1<<30); q.Len() != 2 || q.LastSeq() != 2 {
		t.Errorf("a cut last line: %d entries, last %d", q.Len(), q.LastSeq())
	}
	if b, _ := os.ReadFile(path); string(b) != `{"seq":1}`+"\n"+`{"seq":2}`+"\n" {
		t.Errorf("rewritten as %q", b)
	}
	if len(logs) != 1 || strings.Contains(logs[0], "aside") {
		t.Errorf("logs %q", logs)
	}
	// The rewrite fails: the cut line stays on disk, and the next append
	// writes the file whole before adding to it.
	os.WriteFile(path, []byte(`{"seq":1}`+"\n"+`{"seq":2,"te`), 0o600)
	os.Chmod(d.Path(), 0o500)
	q = d.OpenQueue(10, 1<<30)
	os.Chmod(d.Path(), 0o700)
	if !q.dirty {
		t.Fatal("a failed rewrite was not remembered")
	}
	if err := q.Append(line(2, "x")); err != nil {
		t.Fatal(err)
	}
	if q = d.OpenQueue(10, 1<<30); q.Len() != 2 || q.LastSeq() != 2 {
		t.Errorf("after appending past a cut line: %d entries, last %d", q.Len(), q.LastSeq())
	}
}
