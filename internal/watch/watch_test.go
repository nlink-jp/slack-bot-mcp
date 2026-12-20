package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/catchup"
	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/socketmode"
	"github.com/nlink-jp/slack-bot-mcp/internal/state"
	"github.com/nlink-jp/slack-bot-mcp/internal/wsclient"
	"github.com/nlink-jp/slack-bot-mcp/internal/wsclient/wstest"
)

// The IDs are made up.
const (
	ch    = "G0TESTCHAN"
	botU  = "U0TESTBOT"
	botB  = "B0TESTBOT"
	human = "U0TESTHUMAN"
)

var base = time.Unix(1797800000, 0).UTC()

// clock is the watch's wall clock, moved by the tests.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func tsAt(t time.Time) string { return events.TSOf(t) }

// slack is a fake Slack: the Web API reads and the Socket Mode connections.
type slack struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	replies   map[string][]string // post ts → people's reply ts
	reactions map[string]map[string][]string
	failNext  int // the next calls to conversations.replies that fail
	numConns  func(n int) int
	opens     int
	gets      int // reactions.get calls: one per post read back
	peers     chan *peer
}

type peer struct {
	*wstest.Peer
	n      int
	frozen atomic.Bool
	acks   chan string
}

func newSlack(t *testing.T) *slack {
	s := &slack{t: t, replies: map[string][]string{}, reactions: map[string]map[string][]string{}, peers: make(chan *peer, 16)}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *slack) serve(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/")
	if method == "link/" {
		s.socket(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	q, _ := url.ParseQuery(string(body))
	w.Header().Set("Content-Type", "application/json")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch method {
	case "apps.connections.open":
		s.opens++
		fmt.Fprintf(w, `{"ok":true,"url":"ws://%s/link/?ticket=t%d"}`, r.Host, s.opens)
	case "conversations.replies":
		if s.failNext > 0 {
			s.failNext--
			fmt.Fprint(w, `{"ok":false,"error":"internal_error"}`)
			return
		}
		ts, oldest := q.Get("ts"), q.Get("oldest")
		msgs := []map[string]any{{"type": "message", "user": botU, "bot_id": botB, "ts": ts, "thread_ts": ts}}
		for _, rts := range s.replies[ts] {
			if rts > oldest {
				msgs = append(msgs, map[string]any{"type": "message", "user": human, "ts": rts, "thread_ts": ts, "text": "reply " + rts})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": msgs, "has_more": false})
	case "reactions.get":
		s.gets++
		var rs []map[string]any
		for name, users := range s.reactions[q.Get("timestamp")] {
			rs = append(rs, map[string]any{"name": name, "users": users})
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "message", "message": map[string]any{"reactions": rs}})
	default:
		fmt.Fprint(w, `{"ok":false,"error":"unknown_method"}`)
	}
}

func (s *slack) socket(w http.ResponseWriter, r *http.Request) {
	wp, err := wstest.Upgrade(w, r)
	if err != nil {
		return
	}
	defer wp.Close()
	s.mu.Lock()
	n := s.opens
	num := 1
	if s.numConns != nil {
		num = s.numConns(n)
	}
	s.mu.Unlock()
	p := &peer{Peer: wp, n: n, acks: make(chan string, 64)}
	p.Text(fmt.Sprintf(`{"type":"hello","num_connections":%d}`, num))
	s.peers <- p
	for {
		f, err := p.Read()
		if err != nil {
			return
		}
		if p.frozen.Load() {
			continue // a dead connection: nothing goes back
		}
		switch f.Op {
		case wstest.OpPing:
			p.Write(wstest.OpPong, f.Payload)
		case wstest.OpText:
			p.acks <- string(f.Payload)
		case wstest.OpClose:
			p.Write(wstest.OpClose, f.Payload)
			return
		}
	}
}

func (s *slack) peer() *peer {
	s.t.Helper()
	select {
	case p := <-s.peers:
		return p
	case <-time.After(5 * time.Second):
		s.t.Fatal("no connection")
	}
	return nil
}

func (s *slack) readBack() int { s.mu.Lock(); defer s.mu.Unlock(); return s.gets }

func (s *slack) addReply(post, reply string) {
	s.mu.Lock()
	s.replies[post] = append(s.replies[post], reply)
	s.mu.Unlock()
}

var envelopes atomic.Int64

// send sends an events_api envelope and returns its envelope ID.
func (p *peer) send(at time.Time, event string) string {
	id := fmt.Sprintf("env%d", envelopes.Add(1))
	p.Text(fmt.Sprintf(`{"type":"events_api","envelope_id":%q,"payload":{"event_id":"Ev%s","event_time":%d,"event":%s}}`, id, id, at.Unix(), event))
	return id
}

func replyEvent(post, ts string) string {
	return fmt.Sprintf(`{"type":"message","channel":%q,"user":%q,"text":"live %s","ts":%q,"thread_ts":%q}`, ch, human, ts, ts, post)
}

func reactionEvent(post, name string) string {
	return fmt.Sprintf(`{"type":"reaction_added","user":%q,"reaction":%q,"item":{"type":"message","channel":%q,"ts":%q},"event_ts":%q}`, human, name, ch, post, post)
}

func (p *peer) acked(t *testing.T, id string) bool {
	t.Helper()
	want := `{"envelope_id":"` + id + `"}`
	deadline := time.After(time.Second)
	for {
		select {
		case a := <-p.acks:
			if a == want {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// memSink is a sink kept in memory.
type memSink struct {
	mu      sync.Mutex
	got     []events.Notice
	limit   int
	room    chan struct{}
	faults  []string
	watches chan []events.Post
	end     chan struct{}
}

func newSink() *memSink {
	return &memSink{limit: 1 << 30, room: make(chan struct{}), watches: make(chan []events.Post, 8), end: make(chan struct{})}
}

func (m *memSink) Offer(n events.Notice) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.got) >= m.limit {
		return state.ErrQueueFull
	}
	m.got = append(m.got, n)
	return nil
}

func (m *memSink) Room() <-chan struct{} { m.mu.Lock(); defer m.mu.Unlock(); return m.room }

func (m *memSink) setLimit(n int) {
	m.mu.Lock()
	m.limit = n
	close(m.room)
	m.room = make(chan struct{})
	m.mu.Unlock()
}

func (m *memSink) Fault(source, reason string, on bool) {
	m.mu.Lock()
	m.faults = append(m.faults, fmt.Sprintf("%s %s %v", source, reason, on))
	m.mu.Unlock()
}

func (m *memSink) Run(ctx context.Context, onWatch func([]events.Post)) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-m.end:
			return nil
		case p := <-m.watches:
			onWatch(p)
		}
	}
}

func (m *memSink) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, n := range m.got {
		out = append(out, n.Key())
	}
	return out
}

func (m *memSink) has(key string) bool {
	for _, k := range m.keys() {
		if k == key {
			return true
		}
	}
	return false
}

func (m *memSink) hasFault(f string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.faults {
		if x == f {
			return true
		}
	}
	return false
}

type run struct {
	t     *testing.T
	slack *slack
	sink  *memSink
	clock *clock
	path  string
	done  chan error
	stop  context.CancelFunc
	once  sync.Once
	logs  []string
	logMu sync.Mutex
}

func start(t *testing.T, sl *slack, path string, clk *clock, tweak func(*Options)) *run {
	t.Helper()
	dir, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &run{t: t, slack: sl, sink: newSink(), clock: clk, path: path, done: make(chan error, 1)}
	o := Options{
		Dir:   dir,
		Bot:   events.Bot{User: botU, ID: botB},
		Slack: slackapi.NewReader("xoxb-test-token-0000", slackapi.Options{BaseURL: sl.srv.URL + "/"}),
		Sink:  r.sink,
		Socket: socketmode.Options{
			App:      slackapi.NewReader("xapp-test-token-0000", slackapi.Options{BaseURL: sl.srv.URL + "/"}),
			AllowURL: func(u *url.URL) bool { return u.Scheme == "ws" },
			Backoff:  func(int) time.Duration { return 20 * time.Millisecond },
			Dial:     wsclient.Options{PingInterval: 50 * time.Millisecond, PongTimeout: 100 * time.Millisecond, CloseWait: 300 * time.Millisecond},
		},
		Now:     clk.Now,
		Catchup: catchup.Options{Interval: time.Millisecond},
		Retry:   func(int) time.Duration { return 50 * time.Millisecond },
		Log:     func(s string) { r.logMu.Lock(); r.logs = append(r.logs, s); r.logMu.Unlock() },
	}
	if tweak != nil {
		tweak(&o)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	go func() { r.done <- Run(ctx, o); dir.Close() }()
	t.Cleanup(r.end)
	return r
}

func (r *run) end() {
	r.once.Do(func() {
		r.stop()
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			r.t.Error("the watch did not end")
		}
	})
}

func (r *run) logged(sub string) bool {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	for _, l := range r.logs {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// readCoverage reads coverage.json beside a running watch, without its lock.
func readCoverage(t *testing.T, path string) *time.Time {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(path, state.CoverageFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var c coverage
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c.UncoveredSince
}

func replyKey(ts string) string { return "msg:" + ch + ":" + ts }
func reactionKey(post, name string) string {
	return "reaction:" + ch + ":" + post + ":" + human + ":" + name
}

// Live replies and reactions on watched posts arrive and are acknowledged
// once queued; the first watch reads each new post back from its ts.
func TestLiveAndFirstWatch(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	post := tsAt(base.Add(-time.Hour))
	early := tsAt(base.Add(-30 * time.Minute))
	sl.addReply(post, early) // made before the watch ever ran
	r := start(t, sl, filepath.Join(t.TempDir(), "s"), clk, nil)
	p := sl.peer()
	r.sink.watches <- []events.Post{{Channel: ch, TS: post}}
	eventually(t, "the early reply", func() bool { return r.sink.has(replyKey(early)) })

	live := tsAt(base.Add(time.Second))
	id := p.send(base, replyEvent(post, live))
	if !p.acked(t, id) {
		t.Fatal("not acknowledged")
	}
	id = p.send(base, reactionEvent(post, "+1"))
	if !p.acked(t, id) {
		t.Fatal("not acknowledged")
	}
	if !r.sink.has(replyKey(live)) || !r.sink.has(reactionKey(post, "+1")) {
		t.Fatalf("got %v", r.sink.keys())
	}
	// A reply elsewhere is acknowledged and dropped.
	id = p.send(base, replyEvent(tsAt(base.Add(-2*time.Hour)), tsAt(base.Add(2*time.Second))))
	if !p.acked(t, id) || len(r.sink.keys()) != 3 {
		t.Errorf("got %v", r.sink.keys())
	}
}

// Before the first watch, possible replies are held, acknowledged, and the
// range stays open (design §4.1 step 7).
func TestHeldUntilTheFirstWatch(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	post := tsAt(base.Add(-time.Hour))
	r := start(t, sl, path, clk, nil)
	p := sl.peer()
	held := tsAt(base.Add(time.Second))
	id := p.send(base, replyEvent(post, held))
	if !p.acked(t, id) {
		t.Fatal("a held event was not acknowledged")
	}
	if len(r.sink.keys()) != 0 {
		t.Fatal("sent before the watch")
	}
	r.end()
	if c := readCoverage(t, path); c == nil || !c.Equal(base) {
		t.Fatalf("uncovered_since %v, want the held event's time", c)
	}

	// The next run gets the watch: the held reply is read back.
	sl.addReply(post, held)
	r = start(t, sl, path, clk, nil)
	sl.peer()
	r.sink.watches <- []events.Post{{Channel: ch, TS: post}}
	eventually(t, "the held reply", func() bool { return r.sink.has(replyKey(held)) })
	eventually(t, "the range cleared", func() bool {
		return readCoverage(t, path) == nil
	})
}

// RFP success criterion 3, the sleep form: the connection dies while the
// process lives (no answer to pings), the wall clock jumps 10 minutes; the
// last-alive time stays before the death and the reply made meanwhile comes
// back through catchup.
func TestConnectionDiesWhileAlive(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	post := tsAt(base.Add(-time.Hour))
	r := start(t, sl, path, clk, nil)
	p := sl.peer()
	r.sink.watches <- []events.Post{{Channel: ch, TS: post}}
	eventually(t, "the first catchup", func() bool { return sl.readBack() >= 1 && readCoverage(t, path) == nil })

	p.frozen.Store(true) // the Mac sleeps: nothing comes back
	clk.Add(10 * time.Minute)
	missed := tsAt(base.Add(5 * time.Minute))
	sl.addReply(post, missed)
	sl.mu.Lock()
	sl.reactions[post] = map[string][]string{"eyes": {human}}
	sl.mu.Unlock()

	sl.peer() // the watch reconnects
	eventually(t, "the missed reply", func() bool { return r.sink.has(replyKey(missed)) })
	eventually(t, "the missed reaction", func() bool { return r.sink.has(reactionKey(post, "eyes")) })
	r.end()
	d, _ := state.Open(path)
	var a alive
	d.Read(state.AliveFile, &a)
	d.Close()
	if a.At.After(base.Add(time.Minute)) && a.At.Before(base.Add(10*time.Minute)) {
		t.Errorf("alive %v: moved by a timer", a.At)
	}
}

// RFP success criterion 3, the stopped form: the watch stops for 8 minutes.
func TestStoppedWatch(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	post := tsAt(base.Add(-time.Hour))
	r := start(t, sl, path, clk, nil)
	sl.peer()
	r.sink.watches <- []events.Post{{Channel: ch, TS: post}}
	eventually(t, "the first catchup", func() bool { return sl.readBack() >= 1 && readCoverage(t, path) == nil })
	r.end()

	clk.Add(8 * time.Minute)
	missed := tsAt(base.Add(4 * time.Minute))
	sl.addReply(post, missed)
	r = start(t, sl, path, clk, nil)
	sl.peer()
	r.sink.watches <- []events.Post{{Channel: ch, TS: post}}
	eventually(t, "the reply made while stopped", func() bool { return r.sink.has(replyKey(missed)) })
}

// A full queue: the event is not acknowledged, the range opens at its time,
// and once there is room catchup reads it back.
func TestFullQueue(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	post := tsAt(base.Add(-time.Hour))
	r := start(t, sl, path, clk, nil)
	p := sl.peer()
	r.sink.watches <- []events.Post{{Channel: ch, TS: post}}
	eventually(t, "the first catchup", func() bool { return sl.readBack() >= 1 && readCoverage(t, path) == nil })

	r.sink.setLimit(0)
	at := base.Add(3 * time.Minute)
	ts := tsAt(at.Add(time.Second))
	sl.addReply(post, ts)
	id := p.send(at, replyEvent(post, ts))
	if p.acked(t, id) {
		t.Fatal("acknowledged with the queue full")
	}
	if c := readCoverage(t, path); c == nil || !c.Equal(at) {
		t.Fatalf("uncovered_since %v", c)
	}
	r.sink.setLimit(1 << 30)
	eventually(t, "the reply read back", func() bool { return r.sink.has(replyKey(ts)) })
}

// A catchup that fails is tried again while the connection lives, and its
// fault is reported and then cleared.
func TestCatchupRetries(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	post := tsAt(base.Add(-time.Hour))
	ts := tsAt(base.Add(-time.Minute))
	sl.addReply(post, ts)
	sl.failNext = 2
	r := start(t, sl, path, clk, nil)
	sl.peer()
	r.sink.watches <- []events.Post{{Channel: ch, TS: post}}
	eventually(t, "the reply after retries", func() bool { return r.sink.has(replyKey(ts)) })
	eventually(t, "the fault cleared", func() bool { return r.sink.hasFault("catchup bad_response false") })
	if !r.sink.hasFault("catchup bad_response true") {
		t.Error("the fault was not reported")
	}
}

// Another connection takes some of the app's events: reported only once a
// checking connection confirms it, cleared when it goes.
func TestSplitDelivery(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	sl.numConns = func(n int) int {
		switch n {
		case 1:
			return 2 // another watch holds a connection
		case 2:
			return 3 // the checking connection: ours 2 + theirs 1
		}
		return 2 // the other went: ours 2 while switching
	}
	path := filepath.Join(t.TempDir(), "s")
	r := start(t, sl, path, clk, func(o *Options) {
		o.Socket.SuspectWait = 100 * time.Millisecond
		o.Socket.ConfirmedRecheck = 100 * time.Millisecond
	})
	r.sink.watches <- []events.Post{{Channel: ch, TS: tsAt(base.Add(-time.Hour))}}
	eventually(t, "split reported", func() bool { return r.sink.hasFault("socket split_delivery true") })
	eventually(t, "split cleared", func() bool { return r.sink.hasFault("socket split_delivery false") })
	eventually(t, "the range cleared after the split", func() bool {
		return readCoverage(t, path) == nil
	})
}

// Watched posts past 2,000 keep the newest; a malformed state file is set
// aside and the watch goes on.
func TestWatchedBoundAndBrokenState(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	d, _ := state.Open(path)
	d.WriteBytes(state.WatchedFile, []byte("{broken"))
	d.Close()
	r := start(t, sl, path, clk, func(o *Options) { o.Catchup.Interval = time.Microsecond })
	sl.peer()
	var posts []events.Post
	for i := range MaxWatched + 5 {
		posts = append(posts, events.Post{Channel: ch, TS: tsAt(base.Add(-time.Duration(i+1) * time.Second))})
	}
	r.sink.watches <- posts
	eventually(t, "the bound logged", func() bool { return r.logged("5 watched posts past 2000") })
	if !r.logged("set aside") {
		t.Error("the broken file was not logged")
	}
}
