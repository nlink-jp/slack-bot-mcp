package state

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// The delivery queue's bounds (design §4.7, §6.1).
const (
	QueueMaxItems = 10000
	QueueMaxBytes = 256 << 20
	// maxQueueLine bounds one line read back: a stimulus is at most about
	// 240 KiB (design §4.7).
	maxQueueLine = 1 << 20
)

// ErrQueueFull: the queue is at its bound; the caller must not acknowledge
// the event to Slack.
var ErrQueueFull = errors.New("the delivery queue is full")

// Queue is the los delivery queue: one stimulus line per entry, kept in
// queue.jsonl until los answers it.
type Queue struct {
	d        *Dir
	items    []QueueItem
	bytes    int64
	maxItems int
	maxBytes int64
}

// QueueItem is one queued stimulus.
type QueueItem struct {
	Seq  int64
	Line []byte // the whole line to send, without the newline
}

// OpenQueue reads queue.jsonl. A file that cannot be read is set aside.
func (d *Dir) OpenQueue(maxItems int, maxBytes int64) *Queue {
	q := &Queue{d: d, maxItems: maxItems, maxBytes: maxBytes}
	items, err := readQueue(filepath.Join(d.path, QueueFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		d.setAside(QueueFile, err)
	default:
		q.items = items
		for _, it := range items {
			q.bytes += int64(len(it.Line)) + 1
		}
	}
	return q
}

func readQueue(path string) ([]QueueItem, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var items []QueueItem
	var last int64
	for {
		line, err := readLine(r, maxQueueLine)
		if err == io.EOF && line == nil {
			return items, nil
		}
		if err != nil && err != io.EOF {
			return nil, err
		}
		var head struct {
			Seq *int64 `json:"seq"`
		}
		if json.Unmarshal(line, &head) != nil || head.Seq == nil || *head.Seq <= last {
			return nil, errors.New("a line without a rising seq")
		}
		last = *head.Seq
		items = append(items, QueueItem{Seq: last, Line: line})
		if err == io.EOF {
			return items, nil
		}
	}
}

// readLine reads one line without its newline, refusing one longer than max.
// At the end it returns io.EOF, with the last line if it had no newline.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > max+1 {
			return nil, fmt.Errorf("a line over %d bytes", max)
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == io.EOF:
			if len(line) == 0 {
				return nil, io.EOF
			}
			return line, io.EOF
		case err != nil:
			return nil, err
		}
		return bytes.TrimSuffix(line, []byte("\n")), nil
	}
}

// Len is the number of entries.
func (q *Queue) Len() int { return len(q.items) }

// LastSeq is the seq of the last entry, or 0.
func (q *Queue) LastSeq() int64 {
	if len(q.items) == 0 {
		return 0
	}
	return q.items[len(q.items)-1].Seq
}

// Fits reports whether an entry of n bytes may be added.
func (q *Queue) Fits(n int) bool {
	return len(q.items) < q.maxItems && q.bytes+int64(n)+1 <= q.maxBytes
}

// Append adds an entry and syncs it to disk before returning, so the event
// may then be acknowledged to Slack (architecture §5.2).
func (q *Queue) Append(it QueueItem) error {
	if !q.Fits(len(it.Line)) {
		return ErrQueueFull
	}
	if bytes.IndexByte(it.Line, '\n') >= 0 {
		return errors.New("a queue line holds a newline")
	}
	f, err := os.OpenFile(filepath.Join(q.d.path, QueueFile), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(append([]byte(nil), it.Line...), '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	q.items = append(q.items, it)
	q.bytes += int64(len(it.Line)) + 1
	return nil
}

// Front is the first entry.
func (q *Queue) Front() (QueueItem, bool) {
	if len(q.items) == 0 {
		return QueueItem{}, false
	}
	return q.items[0], true
}

// RemoveFront drops the first entry, once los has answered it.
func (q *Queue) RemoveFront() error {
	if len(q.items) == 0 {
		return nil
	}
	rest := q.items[1:]
	var b bytes.Buffer
	for _, it := range rest {
		b.Write(it.Line)
		b.WriteByte('\n')
	}
	if err := q.d.WriteBytes(QueueFile, b.Bytes()); err != nil {
		return err
	}
	q.bytes -= int64(len(q.items[0].Line)) + 1
	q.items = rest
	return nil
}
