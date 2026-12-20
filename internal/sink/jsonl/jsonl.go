// Package jsonl is the watch's JSON Lines form (design §6.2): one line a
// notice on standard output, delivered once written. It reads no input.
package jsonl

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
)

// Reasons.
const (
	ReasonSplit = "split_delivery"
	ReasonOld   = "older_than_7_days"
)

// Options are the sink's.
type Options struct {
	Out io.Writer
	Log func(string)
}

// Sink writes the lines.
type Sink struct {
	o      Options
	mu     sync.Mutex
	room   chan struct{}
	faults map[string]bool // source and reason of the faults on
}

// New returns a sink.
func New(o Options) *Sink {
	if o.Log == nil {
		o.Log = func(string) {}
	}
	room := make(chan struct{})
	close(room)
	return &Sink{o: o, room: room, faults: map[string]bool{}}
}

type line struct {
	Type        string  `json:"type"`
	Channel     string  `json:"channel,omitempty"`
	TS          string  `json:"ts,omitempty"`
	ThreadTS    string  `json:"thread_ts,omitempty"`
	ItemTS      string  `json:"item_ts,omitempty"`
	User        string  `json:"user,omitempty"`
	Text        *string `json:"text,omitempty"`
	Reaction    string  `json:"reaction,omitempty"`
	ActionToken string  `json:"action_token,omitempty"`
	DedupKey    string  `json:"dedup_key,omitempty"`
	OccurredAt  string  `json:"occurred_at,omitempty"`
	// gap
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// warning, warning_cleared, gap
	Reason         string `json:"reason,omitempty"`
	NumConnections int    `json:"num_connections,omitempty"`
	OwnConnections int    `json:"own_connections,omitempty"`
}

func when(ts string) string {
	if at, ok := events.TSTime(ts); ok {
		return at.Truncate(time.Second).Format(time.RFC3339)
	}
	return ""
}

// Line is a notice's line.
func Line(n events.Notice) ([]byte, error) {
	l := line{Type: string(n.Kind), Channel: n.Channel, User: n.User, DedupKey: n.Key()}
	switch n.Kind {
	case events.Reply, events.Mention, events.DM:
		text := n.Text
		l.TS, l.ThreadTS, l.Text, l.ActionToken, l.OccurredAt = n.TS, n.ThreadTS, &text, n.ActionToken, when(n.TS)
	case events.Reaction:
		l.ItemTS, l.Reaction, l.OccurredAt = n.ItemTS, n.Reaction, when(n.EventTS)
	default:
		return nil, fmt.Errorf("a notice of kind %q", n.Kind)
	}
	return json.Marshal(l)
}

func (s *Sink) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.o.Out.Write(append(b, '\n'))
	return err
}

// Offer writes a notice's line; once written it is delivered.
func (s *Sink) Offer(n events.Notice) error {
	b, err := Line(n)
	if err != nil {
		s.o.Log(fmt.Sprintf("jsonl: %v was dropped", err))
		return events.ErrDropped
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.o.Out.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("writing standard output: %w", err)
	}
	return nil
}

// Room is always open: nothing waits to be answered.
func (s *Sink) Room() <-chan struct{} { return s.room }

// Fault logs a fault when it begins and when it ends: the form has no
// health lines (design §6.2).
func (s *Sink) Fault(source, reason string, on bool) {
	key := source + "\x00" + reason
	s.mu.Lock()
	changed := s.faults[key] != on
	if on {
		s.faults[key] = true
	} else {
		delete(s.faults, key)
	}
	s.mu.Unlock()
	if !changed {
		return
	}
	if on {
		s.o.Log(fmt.Sprintf("%s: %s", source, reason))
	} else {
		s.o.Log(fmt.Sprintf("%s: %s is over", source, reason))
	}
}

// Split writes warning when a split is confirmed and warning_cleared when
// it clears (design §5.6).
func (s *Sink) Split(on bool, num, own int) {
	l := line{Type: "warning_cleared", Reason: ReasonSplit}
	if on {
		l = line{Type: "warning", Reason: ReasonSplit, NumConnections: num, OwnConnections: own}
	}
	if err := s.write(l); err != nil {
		s.o.Log(fmt.Sprintf("jsonl: %v", err))
	}
}

// Gap writes the range older than 7 days that was not read back.
func (s *Sink) Gap(from, to time.Time) {
	l := line{Type: "gap", From: from.UTC().Format(time.RFC3339), To: to.UTC().Format(time.RFC3339), Reason: ReasonOld}
	if err := s.write(l); err != nil {
		s.o.Log(fmt.Sprintf("jsonl: %v", err))
	}
}

// Run waits for ctx: the form reads no input, and the watched posts are the
// bot's own.
func (s *Sink) Run(ctx context.Context, _ func([]events.Post)) error {
	<-ctx.Done()
	return nil
}
