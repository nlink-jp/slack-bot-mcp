// Package los speaks the connector side of the los contract (los design
// §11.1; this design §6.1): stimulus and health lines on stdout, ack, reject
// and watch lines on stdin, and a delivery queue on disk that holds each
// stimulus until los answers it.
package los

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/state"
)

// The bounds (design §6.1).
const (
	MaxText      = 16 << 10
	MaxName      = 128
	MaxInputLine = 8 << 20
)

// DefaultMeans is the kinds' prefix when --means is not given.
const DefaultMeans = "slack"

// meansShape is los's rule for a means name (design §1.1).
var meansShape = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidMeans checks --means.
func ValidMeans(s string) bool { return meansShape.MatchString(s) }

// The health reasons (los design §11.1).
const (
	ReasonAuth          = "auth"
	ReasonUnreachable   = "unreachable"
	ReasonRateLimited   = "rate_limited"
	ReasonBadResponse   = "bad_response"
	ReasonSplitDelivery = "split_delivery"
)

// ErrSkipped: the notice cannot be sent (a reaction name too long); it is
// logged and counts as handled.
var ErrSkipped = events.ErrDropped

// Options are the sink's.
type Options struct {
	Means string
	Out   io.Writer
	In    io.Reader
	Dir   *state.Dir
	Log   func(string)
	// Queue bounds; zero means the design's.
	MaxItems int
	MaxBytes int64
	// MaxLine bounds a stdin line; zero means 8 MiB.
	MaxLine int
}

// Sink is the los form.
type Sink struct {
	o Options

	mu       sync.Mutex
	queue    *state.Queue
	seq      int64
	inflight int64 // the seq sent and not yet answered; 0 when none
	wake     chan struct{}
	space    chan struct{} // closed when an entry leaves the queue
	faults   map[string]string
	outMu    sync.Mutex
	outErr   error
}

// New opens the sink's queue and seq from the state directory.
func New(o Options) *Sink {
	if o.Means == "" {
		o.Means = DefaultMeans
	}
	if o.MaxItems <= 0 {
		o.MaxItems = state.QueueMaxItems
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = state.QueueMaxBytes
	}
	if o.MaxLine <= 0 {
		o.MaxLine = MaxInputLine
	}
	if o.Log == nil {
		o.Log = func(string) {}
	}
	s := &Sink{o: o, wake: make(chan struct{}, 1), space: make(chan struct{}), faults: map[string]string{}}
	s.queue = o.Dir.OpenQueue(o.MaxItems, o.MaxBytes)
	var saved struct {
		Seq int64 `json:"seq"`
	}
	_, statErr := os.Stat(filepath.Join(o.Dir.Path(), state.SeqFile))
	if !o.Dir.Read(state.SeqFile, &saved) && statErr == nil {
		// seq.json was there and could not be read: go on past any seq
		// it may have given, so none is given twice (design §6.1).
		saved.Seq = time.Now().UnixMilli()
		o.Log(fmt.Sprintf("los: %s could not be read; seq goes on from %d", state.SeqFile, saved.Seq))
		// Kept at once: a stop before the next notice must not find no
		// seq.json and start from the queue again.
		if err := o.Dir.Write(state.SeqFile, map[string]int64{"seq": saved.Seq}); err != nil {
			o.Log(fmt.Sprintf("los: cannot write %s: %v", state.SeqFile, err))
		}
	}
	s.seq = max(saved.Seq, s.queue.LastSeq())
	return s
}

// Queued is the number of stimuli waiting for los.
func (s *Sink) Queued() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queue.Len()
}

type stimulus struct {
	Type       string            `json:"type"`
	Seq        int64             `json:"seq"`
	Kind       string            `json:"kind"`
	DedupKey   string            `json:"dedup_key"`
	OccurredAt string            `json:"occurred_at,omitempty"`
	Fields     map[string]string `json:"fields"`
	Text       *string           `json:"text,omitempty"`
	Original   string            `json:"original,omitempty"`
}

// line builds a stimulus line, or ErrSkipped.
func (s *Sink) line(n events.Notice, seq int64) ([]byte, error) {
	st := stimulus{Type: "stimulus", Seq: seq, Kind: s.o.Means + "." + string(n.Kind), DedupKey: n.Key()}
	switch n.Kind {
	case events.Reply:
		st.Fields = map[string]string{"author": n.User, "in_reply_to": n.ThreadTS, "external_id": n.TS}
		if at, ok := events.TSTime(n.TS); ok {
			st.OccurredAt = at.Truncate(time.Second).Format(time.RFC3339)
		}
		text, original := Clip(n.Text)
		st.Text, st.Original = &text, original
	case events.Reaction:
		name, ok := ReactionName(n.Reaction)
		if !ok {
			return nil, ErrSkipped
		}
		st.Fields = map[string]string{"author": n.User, "in_reply_to": n.ItemTS, "name": name}
		if at, ok := events.TSTime(n.EventTS); ok {
			st.OccurredAt = at.Truncate(time.Second).Format(time.RFC3339)
		}
	case events.Mention, events.DM:
		st.Fields = map[string]string{"author": n.User, "channel": n.Channel, "external_id": n.TS}
		if n.ThreadTS != "" {
			st.Fields["thread_ts"] = n.ThreadTS
		}
		if n.ActionToken != "" {
			st.Fields["action_token"] = n.ActionToken
		}
		if at, ok := events.TSTime(n.TS); ok {
			st.OccurredAt = at.Truncate(time.Second).Format(time.RFC3339)
		}
		text, original := Clip(n.Text)
		st.Text, st.Original = &text, original
	default:
		return nil, fmt.Errorf("a notice of kind %q", n.Kind)
	}
	return json.Marshal(st)
}

// Offer queues a notice without waiting: state.ErrQueueFull when the queue
// is full, in which case the event must not be acknowledged to Slack.
func (s *Sink) Offer(n events.Notice) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.add(n)
}

// Room is closed when an entry next leaves the queue. Take it before an
// Offer that may find the queue full, then wait on it.
func (s *Sink) Room() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.space
}

func (s *Sink) add(n events.Notice) error {
	b, err := s.line(n, s.seq+1)
	if errors.Is(err, ErrSkipped) {
		s.o.Log(fmt.Sprintf("los: a reaction whose name is longer than %d characters was not sent (%s)", MaxName, n.Key()))
		return ErrSkipped
	}
	if err != nil {
		return err
	}
	if !s.queue.Fits(len(b)) {
		return state.ErrQueueFull
	}
	// The seq is kept before the entry, so a seq is never given twice.
	if err := s.o.Dir.Write(state.SeqFile, map[string]int64{"seq": s.seq + 1}); err != nil {
		return err
	}
	s.seq++
	if err := s.queue.Append(state.QueueItem{Seq: s.seq, Line: b}); err != nil {
		return err
	}
	s.poke()
	return nil
}

func (s *Sink) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Split sends split_delivery as a fault of the connection (design §5.6).
func (s *Sink) Split(on bool, _, _ int) { s.Fault("socket", "split_delivery", on) }

// Gap: the los form reports it on standard error only, which the watch has
// done (design §4.5).
func (s *Sink) Gap(_, _ time.Time) {}

// Fault records that source has (on) or no longer has a fault for reason,
// and sends health when the set of faults changes as design §6.1 says:
// ok:false for each new reason, ok:true when the set becomes empty.
func (s *Sink) Fault(source, reason string, on bool) {
	s.mu.Lock()
	key := source + "\x00" + reason
	_, had := s.faults[key]
	var send map[string]any
	switch {
	case on && !had:
		present := false
		for _, r := range s.faults {
			present = present || r == reason
		}
		s.faults[key] = reason
		if !present {
			send = map[string]any{"type": "health", "ok": false, "reason": reason}
		}
	case !on && had:
		delete(s.faults, key)
		if len(s.faults) == 0 {
			send = map[string]any{"type": "health", "ok": true}
		}
	}
	s.mu.Unlock()
	if send != nil {
		b, _ := json.Marshal(send)
		s.write(b)
	}
}

func (s *Sink) write(b []byte) error {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.outErr != nil {
		return s.outErr
	}
	_, err := s.o.Out.Write(append(b, '\n'))
	s.outErr = err
	return err
}

// Output is one entry of a watch line.
type Output struct {
	Work       string `json:"work"`
	Target     string `json:"target"`
	ExternalID string `json:"external_id"`
}

// Run sends the queue and reads stdin until stdin ends (nil), stdout fails or
// ctx ends. onWatch gets each watch line's posts, those of the wrong shape
// dropped and logged.
func (s *Sink) Run(ctx context.Context, onWatch func([]events.Post)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sendErr := make(chan error, 1)
	go func() { sendErr <- s.send(ctx) }()
	readErr := make(chan error, 1)
	go func() { readErr <- s.read(onWatch) }()
	select {
	case err := <-readErr:
		return err
	case err := <-sendErr:
		return err
	case <-ctx.Done():
		return nil
	}
}

// send writes the queue's front and waits for its answer, one at a time.
func (s *Sink) send(ctx context.Context) error {
	for {
		s.mu.Lock()
		front, ok := s.queue.Front()
		busy := s.inflight != 0
		if ok && !busy {
			s.inflight = front.Seq
		}
		s.mu.Unlock()
		if ok && !busy {
			if err := s.write(front.Line); err != nil {
				return fmt.Errorf("writing to los: %w", err)
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.wake:
		}
	}
}

// answer takes an ack or reject for seq.
func (s *Sink) answer(seq int64, kind, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight == 0 || seq != s.inflight {
		s.o.Log(fmt.Sprintf("los: an %s for seq %d, which is not the one waiting, was dropped", kind, seq))
		return
	}
	if kind == "reject" {
		s.o.Log(fmt.Sprintf("los: seq %d was rejected: %s", seq, clipLog(reason)))
	}
	if err := s.queue.RemoveFront(); err != nil {
		// Kept in the queue: it is sent again after a restart.
		s.o.Log(fmt.Sprintf("los: the queue could not be written: %v", err))
	}
	s.inflight = 0
	close(s.space)
	s.space = make(chan struct{})
	s.poke()
}

func (s *Sink) read(onWatch func([]events.Post)) error {
	r := bufio.NewReaderSize(s.o.In, 64<<10)
	for {
		line, err := readBounded(r, s.o.MaxLine)
		if errors.Is(err, errLineTooLong) {
			s.o.Log(fmt.Sprintf("los: a stdin line longer than %d bytes was dropped", s.o.MaxLine))
			continue
		}
		if len(bytes.TrimSpace(line)) > 0 {
			s.handle(line, onWatch)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading from los: %w", err)
		}
	}
}

var errLineTooLong = errors.New("line too long")

// readBounded reads a line without its newline. A line over max is read to
// its newline and dropped (errLineTooLong), so reading goes on.
func readBounded(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	long := false
	for {
		part, err := r.ReadSlice('\n')
		if !long {
			line = append(line, part...)
			if len(bytes.TrimSuffix(line, []byte("\n"))) > max {
				long, line = true, nil
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if long {
			if err == nil {
				return nil, errLineTooLong
			}
			return nil, err
		}
		return bytes.TrimSuffix(line, []byte("\n")), err
	}
}

func strict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one value")
	}
	return nil
}

func (s *Sink) handle(line []byte, onWatch func([]events.Post)) {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &head) != nil {
		s.o.Log("los: a stdin line that is not a JSON object was dropped")
		return
	}
	switch head.Type {
	case "ack", "reject":
		var m struct {
			Type   string  `json:"type"`
			Seq    *int64  `json:"seq"`
			Reason *string `json:"reason"`
		}
		if strict(line, &m) != nil || m.Seq == nil || (head.Type == "ack" && m.Reason != nil) {
			s.o.Log(fmt.Sprintf("los: a %s line of the wrong shape was dropped", head.Type))
			return
		}
		reason := ""
		if m.Reason != nil {
			reason = *m.Reason
		}
		s.answer(*m.Seq, head.Type, reason)
	case "watch":
		var m struct {
			Type    string    `json:"type"`
			Outputs *[]Output `json:"outputs"`
		}
		if strict(line, &m) != nil || m.Outputs == nil {
			s.o.Log("los: a watch line of the wrong shape was dropped")
			return
		}
		posts := make([]events.Post, 0, len(*m.Outputs))
		bad := 0
		for _, o := range *m.Outputs {
			if !events.ValidChannel(o.Target) || !events.ValidTS(o.ExternalID) {
				bad++
				continue
			}
			posts = append(posts, events.Post{Channel: o.Target, TS: o.ExternalID})
		}
		if bad > 0 {
			s.o.Log(fmt.Sprintf("los: %d watch entries whose target or external_id is not a Slack channel and message were dropped", bad))
		}
		onWatch(posts)
	default:
		s.o.Log(fmt.Sprintf("los: a stdin line of type %q was dropped", clipLog(head.Type)))
	}
}

// Clip cuts text to MaxText bytes on a UTF-8 boundary; when it cuts, original
// is the whole text in base64.
func Clip(text string) (clipped, original string) {
	if len(text) <= MaxText {
		return text, ""
	}
	cut := MaxText
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], base64.StdEncoding.EncodeToString([]byte(text))
}

// ReactionName gives Slack's reaction name in the form los takes (design
// §6.1): +1 becomes thumbsup with its skin tone kept, and each byte outside
// [A-Za-z0-9._:-] becomes "." and two hex digits. false past MaxName.
func ReactionName(name string) (string, bool) {
	if name == "+1" || strings.HasPrefix(name, "+1::") {
		name = "thumbsup" + name[2:]
	}
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == ':', c == '-':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, ".%02x", c)
		}
	}
	out := b.String()
	if out == "" || len(out) > MaxName {
		return "", false
	}
	return out, true
}

func clipLog(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
	if len(s) > 200 {
		s = s[:200]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}
