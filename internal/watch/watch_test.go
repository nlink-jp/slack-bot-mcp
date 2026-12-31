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

	mu         sync.Mutex
	replies    map[string][]string // post ts → people's reply ts
	reactions  map[string]map[string][]string
	failNext   int // the next calls to conversations.replies that fail
	numConns   func(n int) int
	opens      int
	gets       int // reactions.get calls: one per post read back
	peers      chan *peer
	convs      []map[string]any            // users.conversations
	history    map[string][]map[string]any // channel → parents
	ownReplies map[string][]string         // post ts → the bot's own reply ts
	oldests    map[string][]string         // post ts → the oldest asked for in conversations.replies
	hold       chan struct{}               // when set, conversations.replies waits for it
	held       int                         // calls waiting on hold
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
	if method == "conversations.replies" {
		s.mu.Lock()
		hold := s.hold
		if hold != nil {
			s.held++
		}
		s.mu.Unlock()
		if hold != nil {
			<-hold
		}
	}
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
		if s.oldests == nil {
			s.oldests = map[string][]string{}
		}
		s.oldests[ts] = append(s.oldests[ts], oldest)
		msgs := []map[string]any{{"type": "message", "user": botU, "bot_id": botB, "ts": ts, "thread_ts": ts}}
		for _, rts := range s.ownReplies[ts] {
			if rts > oldest {
				msgs = append(msgs, map[string]any{"type": "message", "user": botU, "bot_id": botB, "ts": rts, "thread_ts": ts, "text": "mine"})
			}
		}
		for _, rts := range s.replies[ts] {
			if rts > oldest {
				msgs = append(msgs, map[string]any{"type": "message", "user": human, "ts": rts, "thread_ts": ts, "text": "reply " + rts})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": msgs, "has_more": false})
	case "users.conversations":
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "channels": s.convs})
	case "conversations.history":
		var msgs []map[string]any
		for _, m := range s.history[q.Get("channel")] {
			if m["ts"].(string) > q.Get("oldest") {
				msgs = append(msgs, m)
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

func (m *memSink) Split(on bool, num, own int) { m.Fault("socket", "split_delivery", on) }

func (m *memSink) Gap(from, to time.Time) {
	m.mu.Lock()
	m.faults = append(m.faults, "gap "+from.UTC().Format(time.RFC3339)+" "+to.UTC().Format(time.RFC3339))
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

// RFP success criterion 3: the connection dies while the process lives (the
// network silently drops; no answer to pings), the wall clock jumps 10 minutes; the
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
	// The missing ack says nothing of when the range was written: on a busy
	// machine the watch had not got to it within the second acked waits.
	eventually(t, "the range open", func() bool { return readCoverage(t, path) != nil })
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

const dmCh = "D0TESTDM"

func mentionEvent(kind, ts, thread string) string {
	th := ""
	if thread != "" {
		th = fmt.Sprintf(`,"thread_ts":%q`, thread)
	}
	return fmt.Sprintf(`{"type":%q,"channel":%q,"user":%q,"text":"<@%s> hi","ts":%q%s,"action_token":"1.2.abc"}`, kind, ch, human, botU, ts, th)
}

// Mentions and DMs go out at once, even before the first watch; one in a
// thread waits for the watch, then goes out as a reply or a mention; the
// message and app_mention events of one post make one notice (design §4.1,
// §4.2).
func TestMentionsAndDMs(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	post := tsAt(base.Add(-time.Hour))
	other := tsAt(base.Add(-2 * time.Hour))
	r := start(t, sl, filepath.Join(t.TempDir(), "s"), clk, nil)
	p := sl.peer()

	m1 := tsAt(base.Add(time.Second))
	p.send(base, mentionEvent("message", m1, ""))
	id := p.send(base, mentionEvent("app_mention", m1, ""))
	if !p.acked(t, id) {
		t.Fatal("not acknowledged")
	}
	dm := tsAt(base.Add(2 * time.Second))
	id = p.send(base, fmt.Sprintf(`{"type":"message","channel":%q,"channel_type":"im","user":%q,"text":"hello","ts":%q}`, dmCh, human, dm))
	if !p.acked(t, id) {
		t.Fatal("not acknowledged")
	}
	eventually(t, "the mention and the DM before any watch", func() bool {
		return r.sink.has(replyKey(m1)) && r.sink.has("msg:"+dmCh+":"+dm)
	})
	inWatched := tsAt(base.Add(3 * time.Second))
	inOther := tsAt(base.Add(4 * time.Second))
	p.acked(t, p.send(base, mentionEvent("app_mention", inWatched, post)))
	p.acked(t, p.send(base, mentionEvent("app_mention", inOther, other)))
	if r.sink.has(replyKey(inWatched)) || r.sink.has(replyKey(inOther)) {
		t.Fatal("thread posts went out before the watch")
	}
	r.sink.watches <- []events.Post{{Channel: ch, TS: post}}
	eventually(t, "the held thread posts", func() bool { return r.sink.has(replyKey(inWatched)) && r.sink.has(replyKey(inOther)) })
	r.sink.mu.Lock()
	defer r.sink.mu.Unlock()
	kinds := map[string]events.Kind{}
	count := map[string]int{}
	for _, n := range r.sink.got {
		kinds[n.TS] = n.Kind
		count[n.TS]++
	}
	if kinds[m1] != events.Mention || kinds[dm] != events.DM || kinds[inWatched] != events.Reply || kinds[inOther] != events.Mention || count[m1] != 1 {
		t.Errorf("kinds %v counts %v", kinds, count)
	}
}

// Catchup reads the DMs and the channel posts that mention the bot made while
// the watch was stopped (design §4.5 step 2).
func TestMentionsReadBack(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	sl.convs = []map[string]any{{"id": ch}, {"id": dmCh, "is_im": true}}
	path := filepath.Join(t.TempDir(), "s")
	types := func(o *Options) { o.Types = "private_channel,im" }
	r := start(t, sl, path, clk, types)
	sl.peer()
	r.sink.watches <- []events.Post{}
	eventually(t, "the alive time", func() bool {
		_, err := os.Stat(filepath.Join(path, state.AliveFile))
		return err == nil
	})
	r.end()

	clk.Add(20 * time.Minute)
	dm := tsAt(clk.Now().Add(-5 * time.Minute))
	mention := tsAt(clk.Now().Add(-4 * time.Minute))
	sl.mu.Lock()
	sl.history = map[string][]map[string]any{
		dmCh: {{"type": "message", "user": human, "ts": dm, "text": "while stopped"}},
		ch:   {{"type": "message", "user": human, "ts": mention, "text": "<@" + botU + "> while stopped"}, {"type": "message", "user": human, "ts": tsAt(clk.Now().Add(-3 * time.Minute)), "text": "no mention"}},
	}
	sl.mu.Unlock()
	r = start(t, sl, path, clk, types)
	sl.peer()
	r.sink.watches <- []events.Post{}
	eventually(t, "the DM and the mention read back", func() bool {
		return r.sink.has("msg:"+dmCh+":"+dm) && r.sink.has(replyKey(mention))
	})
	if n := len(r.sink.keys()); n != 2 {
		t.Errorf("got %v", r.sink.keys())
	}
}

// The jsonl form watches the bot's own posts: seen live, kept across a
// restart, and found by catchup while stopped (design §4.4, §4.5 step 2).
func TestOwnPosts(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	sl.convs = []map[string]any{{"id": ch}}
	path := filepath.Join(t.TempDir(), "s")
	jsonl := func(o *Options) { o.OwnPosts = true; o.Types = "private_channel" }
	r := start(t, sl, path, clk, jsonl)
	p := sl.peer()
	own := tsAt(base.Add(time.Second))
	p.acked(t, p.send(base, fmt.Sprintf(`{"type":"message","channel":%q,"user":%q,"bot_id":%q,"text":"mine","ts":%q}`, ch, botU, botB, own)))
	live := tsAt(base.Add(2 * time.Second))
	p.acked(t, p.send(base, replyEvent(own, live)))
	eventually(t, "the reply to the bot's own post, with no watch from los", func() bool { return r.sink.has(replyKey(live)) })
	r.end()

	// Stopped: the bot posts (through the MCP server) and someone replies.
	clk.Add(20 * time.Minute)
	later := tsAt(clk.Now().Add(-10 * time.Minute))
	reply := tsAt(clk.Now().Add(-9 * time.Minute))
	again := tsAt(clk.Now().Add(-8 * time.Minute))
	sl.mu.Lock()
	sl.history = map[string][]map[string]any{ch: {{"type": "message", "user": botU, "bot_id": botB, "ts": later, "text": "while stopped"}}}
	sl.mu.Unlock()
	sl.addReply(later, reply)
	sl.addReply(own, again)
	r = start(t, sl, path, clk, jsonl)
	sl.peer()
	eventually(t, "replies to both own posts read back", func() bool { return r.sink.has(replyKey(reply)) && r.sink.has(replyKey(again)) })
	r.end()
	b, err := os.ReadFile(filepath.Join(path, state.OwnPostsFile))
	if err != nil || !strings.Contains(string(b), own) || !strings.Contains(string(b), later) {
		t.Errorf("own_posts.json: %s %v", b, err)
	}

	// Seven days on, the posts are no longer watched.
	clk.Add(8 * 24 * time.Hour)
	r = start(t, sl, path, clk, jsonl)
	p = sl.peer()
	gone := tsAt(clk.Now())
	p.acked(t, p.send(clk.Now(), replyEvent(own, gone)))
	time.Sleep(100 * time.Millisecond)
	if r.sink.has(replyKey(gone)) {
		t.Error("a reply to a post seen more than 7 days ago was reported")
	}
	// The stretch older than 7 days is reported once, as a gap.
	eventually(t, "the gap", func() bool {
		r.sink.mu.Lock()
		defer r.sink.mu.Unlock()
		n := 0
		for _, f := range r.sink.faults {
			if strings.HasPrefix(f, "gap ") {
				n++
			}
		}
		return n == 1
	})
}

// A stop just under 7 days is read back whole, with no gap, though the
// margin before it reaches past 7 days (design §4.5).
func TestNoGapJustUnderSevenDays(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	sl.convs = []map[string]any{{"id": ch}}
	path := filepath.Join(t.TempDir(), "s")
	jsonl := func(o *Options) { o.OwnPosts = true; o.Types = "private_channel" }
	r := start(t, sl, path, clk, jsonl)
	p := sl.peer()
	p.acked(t, p.send(base, fmt.Sprintf(`{"type":"message","channel":%q,"user":%q,"bot_id":%q,"text":"mine","ts":%q}`, ch, botU, botB, tsAt(base))))
	time.Sleep(100 * time.Millisecond)
	r.end()
	clk.Add(7*24*time.Hour - time.Minute)
	r = start(t, sl, path, clk, jsonl)
	sl.peer()
	time.Sleep(300 * time.Millisecond)
	r.end()
	r.sink.mu.Lock()
	defer r.sink.mu.Unlock()
	for _, f := range r.sink.faults {
		if strings.HasPrefix(f, "gap ") {
			t.Errorf("a stop under 7 days reported %s", f)
		}
	}
}

// The connection dies while catchup runs: the finished catchup does not
// clear uncovered_since, and the next connection reads back again (design
// §4.5, §8.1).
func TestConnectionDiesDuringCatchup(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	post := tsAt(base.Add(-time.Hour))
	watched := []events.Post{{Channel: ch, TS: post}}
	r := start(t, sl, path, clk, nil)
	sl.peer()
	r.sink.watches <- watched
	eventually(t, "the first catchup", func() bool { return sl.readBack() >= 1 && readCoverage(t, path) == nil })
	r.end()

	clk.Add(8 * time.Minute)
	hold := make(chan struct{})
	sl.mu.Lock()
	sl.hold = hold
	sl.mu.Unlock()
	r = start(t, sl, path, clk, nil)
	p := sl.peer()
	r.sink.watches <- watched
	eventually(t, "catchup waiting on Slack", func() bool { sl.mu.Lock(); defer sl.mu.Unlock(); return sl.held > 0 })
	before := sl.readBack()
	p.Close() // the connection dies in the middle
	sl.peer() // and the watch connects again
	sl.mu.Lock()
	sl.hold = nil
	sl.mu.Unlock()
	close(hold)
	eventually(t, "read back again after the second connection", func() bool { return sl.readBack() >= before+2 })
	eventually(t, "uncovered_since cleared at last", func() bool { return readCoverage(t, path) == nil })
}

// The jsonl form: the bot's own reply in a watched thread, made while the
// watch was stopped, is found by catchup step 1 and watched (design §4.5).
func TestOwnReplyReadBack(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	jsonl := func(o *Options) { o.OwnPosts = true; o.Types = "private_channel" }
	r := start(t, sl, path, clk, jsonl)
	p := sl.peer()
	own := tsAt(base.Add(time.Second))
	p.acked(t, p.send(base, fmt.Sprintf(`{"type":"message","channel":%q,"user":%q,"bot_id":%q,"text":"mine","ts":%q}`, ch, botU, botB, own)))
	eventually(t, "the own post recorded", func() bool {
		b, _ := os.ReadFile(filepath.Join(path, state.OwnPostsFile))
		return strings.Contains(string(b), own)
	})
	r.end()

	clk.Add(10 * time.Minute)
	mine := tsAt(base.Add(5 * time.Minute))
	sl.mu.Lock()
	sl.ownReplies = map[string][]string{own: {mine}}
	sl.mu.Unlock()
	r = start(t, sl, path, clk, jsonl)
	sl.peer()
	eventually(t, "the own reply watched", func() bool {
		b, _ := os.ReadFile(filepath.Join(path, state.OwnPostsFile))
		return strings.Contains(string(b), mine)
	})
}

// A post los starts watching is not read back further than 7 days (design
// §4.5).
func TestNewlyWatchedSevenDayFloor(t *testing.T) {
	clk := &clock{t: base}
	sl := newSlack(t)
	path := filepath.Join(t.TempDir(), "s")
	old := tsAt(base.Add(-10 * 24 * time.Hour))
	r := start(t, sl, path, clk, nil)
	sl.peer()
	r.sink.watches <- []events.Post{{Channel: ch, TS: old}}
	eventually(t, "the post read back", func() bool { return sl.readBack() >= 1 })
	floor := tsAt(base.Add(-7 * 24 * time.Hour))
	sl.mu.Lock()
	defer sl.mu.Unlock()
	for _, o := range sl.oldests[old] {
		if o < floor {
			t.Errorf("read back from %s, before the 7-day floor %s", o, floor)
		}
	}
}
