package socketmode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/wsclient"
	"github.com/nlink-jp/slack-bot-mcp/internal/wsclient/wstest"
)

// fakeSlack answers apps.connections.open and runs each WebSocket connection
// with the next script; numbering starts at 1.
type fakeSlack struct {
	t       *testing.T
	mu      sync.Mutex
	opens   int
	open    func(n int) string // the Web API answer for the n-th open; default a URL
	scripts []func(p *wstest.Peer)
	srv     *httptest.Server
}

func (f *fakeSlack) start() {
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apps.connections.open" {
			io.ReadAll(r.Body)
			f.mu.Lock()
			f.opens++
			n := f.opens
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if f.open != nil {
				if a := f.open(n); a != "" {
					io.WriteString(w, a)
					return
				}
			}
			fmt.Fprintf(w, `{"ok":true,"url":"ws://%s/link/?ticket=t%d&app_id=A0TEST"}`, r.Host, n)
			return
		}
		p, err := wstest.Upgrade(w, r)
		if err != nil {
			return
		}
		defer p.Close()
		var n int
		fmt.Sscanf(r.URL.Query().Get("ticket"), "t%d", &n)
		f.mu.Lock()
		var script func(*wstest.Peer)
		if n-1 < len(f.scripts) {
			script = f.scripts[n-1]
		}
		f.mu.Unlock()
		if script == nil {
			p.Text(`{"type":"hello","num_connections":1}`)
			p.Serve(nil)
			return
		}
		script(p)
	}))
	f.t.Cleanup(f.srv.Close)
}

// rec is a Handler that records what it is told.
type rec struct {
	mu        sync.Mutex
	calls     []string
	events    chan Event
	keep      bool
	frames    int
	connected chan bool
}

func newRec() *rec {
	return &rec{events: make(chan Event, 16), keep: true, connected: make(chan bool, 16)}
}

func (r *rec) log(s string) {
	r.mu.Lock()
	r.calls = append(r.calls, s)
	r.mu.Unlock()
}

func (r *rec) has(s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if c == s {
			return true
		}
	}
	return false
}

func (r *rec) count(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (r *rec) Frame(time.Time) { r.mu.Lock(); r.frames++; r.mu.Unlock() }
func (r *rec) Event(e Event) bool {
	r.log(fmt.Sprintf("event %s closing=%v", e.EnvelopeID, e.Closing))
	r.events <- e
	return r.keep
}
func (r *rec) Connected(b bool) { r.log(fmt.Sprintf("connected %v", b)); r.connected <- b }
func (r *rec) Lost()            { r.log("lost") }
func (r *rec) Fault(reason string, on bool) {
	r.log(fmt.Sprintf("fault %s %v", reason, on))
}
func (r *rec) Suspect(last time.Time, s Split) {
	r.log(fmt.Sprintf("suspect %d/%d", s.NumConnections, s.Own))
}
func (r *rec) SplitConfirmed(s Split) {
	r.log(fmt.Sprintf("confirmed %d/%d", s.NumConnections, s.Own))
}
func (r *rec) SplitCleared(confirmed bool) { r.log(fmt.Sprintf("cleared %v", confirmed)) }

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

func run(t *testing.T, f *fakeSlack, h Handler, tweak func(*Options)) (stop func()) {
	t.Helper()
	f.t = t
	f.start()
	o := Options{
		App:              slackapi.NewReader("xapp-test-token-0000", slackapi.Options{BaseURL: f.srv.URL + "/"}),
		AllowURL:         func(u *url.URL) bool { return u.Scheme == "ws" },
		Backoff:          func(int) time.Duration { return 20 * time.Millisecond },
		SuspectWait:      150 * time.Millisecond,
		ConfirmedRecheck: 150 * time.Millisecond,
		Dial:             wsclient.Options{CloseWait: 300 * time.Millisecond},
	}
	if tweak != nil {
		tweak(&o)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { New(o, h).Run(ctx); close(done) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not return")
		}
	}
	t.Cleanup(stop)
	return stop
}

func envelope(id string) string {
	return fmt.Sprintf(`{"type":"events_api","envelope_id":%q,"payload":{"event_id":"Ev%s","event":{"type":"message"}}}`, id, id)
}

func TestEventsAreAcknowledgedOnlyWhenKept(t *testing.T) {
	acks := make(chan string, 4)
	f := &fakeSlack{scripts: []func(*wstest.Peer){func(p *wstest.Peer) {
		p.Text(`{"type":"hello","num_connections":1}`)
		p.Text(envelope("e1"))
		p.Text(envelope("e2"))
		p.Serve(func(s string) { acks <- s })
	}}}
	h := newRec()
	h.keep = true
	first := true
	var mu sync.Mutex
	hk := &keepFirst{rec: h, keep: func() bool { mu.Lock(); defer mu.Unlock(); k := first; first = false; return k }}
	run(t, f, hk, nil)
	if e := <-h.events; e.EnvelopeID != "e1" || string(e.Payload) == "" {
		t.Errorf("first event %+v", e)
	}
	<-h.events
	select {
	case a := <-acks:
		if a != `{"envelope_id":"e1"}` {
			t.Errorf("ack %s", a)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no acknowledgement")
	}
	select {
	case a := <-acks:
		t.Errorf("an event that was not kept was acknowledged: %s", a)
	case <-time.After(200 * time.Millisecond):
	}
	if !h.has("connected true") {
		t.Errorf("calls %v", h.calls)
	}
}

type keepFirst struct {
	*rec
	keep func() bool
}

func (k *keepFirst) Event(e Event) bool { k.rec.Event(e); return k.keep() }

// A disconnect switches connections: the new one says hello with the old one
// still counted (2 connections, both ours: no split), then the old one closes.
func TestDisconnectSwitches(t *testing.T) {
	closed := make(chan bool, 1)
	f := &fakeSlack{scripts: []func(*wstest.Peer){
		func(p *wstest.Peer) {
			p.Text(`{"type":"hello","num_connections":1}`)
			p.Text(`{"type":"disconnect","reason":"refresh_requested"}`)
			for {
				fr, err := p.Read()
				if err != nil {
					closed <- false
					return
				}
				if fr.Op == wstest.OpClose {
					// An event that arrives after the client's Close.
					p.Text(envelope("late"))
					p.Write(wstest.OpClose, fr.Payload)
					closed <- true
					return
				}
			}
		},
		func(p *wstest.Peer) {
			p.Text(`{"type":"hello","num_connections":2}`)
			p.Serve(nil)
		},
	}}
	h := newRec()
	run(t, f, h, nil)
	if !<-closed {
		t.Fatal("the old connection was not closed with a handshake")
	}
	e := <-h.events
	if e.EnvelopeID != "late" || !e.Closing {
		t.Errorf("the late event: %+v", e)
	}
	eventually(t, "the second connection", func() bool { return h.count("connected false") == 1 })
	if h.count("suspect") != 0 || h.count("lost") != 0 {
		t.Errorf("calls %v", h.calls)
	}
}

// Design §5.6: one hello with an extra connection is only a suspicion; the
// checking connection confirms it; a hello with none clears it.
func TestSplitDelivery(t *testing.T) {
	f := &fakeSlack{scripts: []func(*wstest.Peer){
		func(p *wstest.Peer) { // another watch holds a connection
			p.Text(`{"type":"hello","num_connections":2}`)
			p.Serve(nil)
		},
		func(p *wstest.Peer) { // the checking connection: ours 2 + theirs 1
			p.Text(`{"type":"hello","num_connections":3}`)
			p.Serve(nil)
		},
		func(p *wstest.Peer) { // the recheck: the other watch stopped
			p.Text(`{"type":"hello","num_connections":2}`)
			p.Serve(nil)
		},
	}}
	h := newRec()
	run(t, f, h, nil)
	eventually(t, "suspect", func() bool { return h.has("suspect 2/1") })
	if h.count("confirmed") != 0 {
		t.Fatal("confirmed on one hello")
	}
	eventually(t, "confirmed", func() bool { return h.has("confirmed 3/2") })
	eventually(t, "cleared", func() bool { return h.has("cleared true") })
}

// A connection that dies without a close handshake is counted as ours for T:
// Slack's count after reconnecting is not a split.
func TestLostConnectionCountsWithinT(t *testing.T) {
	f := &fakeSlack{scripts: []func(*wstest.Peer){
		func(p *wstest.Peer) {
			p.Text(`{"type":"hello","num_connections":1}`)
			time.Sleep(50 * time.Millisecond)
			p.Close() // no close handshake
		},
		func(p *wstest.Peer) {
			p.Text(`{"type":"hello","num_connections":2}`) // Slack still counts the dead one
			p.Serve(nil)
		},
	}}
	h := newRec()
	run(t, f, h, nil)
	eventually(t, "reconnected", func() bool { return h.count("connected true") == 2 })
	if !h.has("lost") || h.count("suspect") != 0 {
		t.Errorf("calls %v", h.calls)
	}

	// With T over, the same count is a suspicion.
	f2 := &fakeSlack{scripts: f.scripts}
	h2 := newRec()
	run(t, f2, h2, func(o *Options) { o.LostWindow = time.Nanosecond })
	eventually(t, "suspect", func() bool { return h2.has("suspect 2/1") })
}

func TestOpenFailuresAreFaults(t *testing.T) {
	f := &fakeSlack{open: func(n int) string {
		switch n {
		case 1:
			return `{"ok":false,"error":"invalid_auth"}`
		case 2:
			return `{"ok":true,"url":"wss://evil.example.com/link/?ticket=t2"}`
		}
		return ""
	}}
	h := newRec()
	run(t, f, h, nil)
	eventually(t, "connected", func() bool { return h.has("connected true") })
	for _, want := range []string{"fault auth true", "fault bad_response true", "fault auth false", "fault bad_response false"} {
		if !h.has(want) {
			t.Errorf("no %q in %v", want, h.calls)
		}
	}
}

func TestLinkDisabledStopsReconnecting(t *testing.T) {
	f := &fakeSlack{scripts: []func(*wstest.Peer){func(p *wstest.Peer) {
		p.Text(`{"type":"hello","num_connections":1}`)
		p.Text(`{"type":"disconnect","reason":"link_disabled"}`)
		p.Serve(nil)
	}}}
	h := newRec()
	run(t, f, h, func(o *Options) { o.LinkDisabledRecheck = time.Hour })
	eventually(t, "auth fault", func() bool { return h.has("fault auth true") })
	time.Sleep(200 * time.Millisecond)
	f.mu.Lock()
	opens := f.opens
	f.mu.Unlock()
	if opens != 1 {
		t.Errorf("reconnected %d times after link_disabled", opens-1)
	}
	if !h.has("lost") {
		t.Error("link_disabled did not report the connection lost: the time it is off would not be read back")
	}
}

// After link_disabled, a failed open waits the recheck interval, not the
// backoff, and the auth fault clears only once a connection has lived
// ResetAfter (design §5.4).
func TestLinkDisabledRecheck(t *testing.T) {
	f := &fakeSlack{
		open: func(n int) string {
			if n == 2 {
				return `{"ok":false,"error":"invalid_auth"}`
			}
			return ""
		},
		scripts: []func(*wstest.Peer){
			func(p *wstest.Peer) {
				p.Text(`{"type":"hello","num_connections":1}`)
				p.Text(`{"type":"disconnect","reason":"link_disabled"}`)
				p.Serve(nil)
			},
			nil, // the second open is refused
			func(p *wstest.Peer) { // opened on the third try
				p.Text(`{"type":"hello","num_connections":1}`)
				p.Serve(nil)
			},
		}}
	h := newRec()
	run(t, f, h, func(o *Options) {
		o.LinkDisabledRecheck = 300 * time.Millisecond
		o.ResetAfter = 300 * time.Millisecond
	})
	eventually(t, "the first recheck", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.opens >= 2 })
	t0 := time.Now()
	eventually(t, "the second recheck", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.opens >= 3 })
	if d := time.Since(t0); d < 250*time.Millisecond {
		t.Errorf("a failed open after link_disabled was retried after %v, not the recheck interval", d)
	}
	eventually(t, "connected again", func() bool { return h.count("connected") >= 2 })
	if h.has("fault auth false") {
		t.Error("the auth fault cleared as soon as the connection opened")
	}
	eventually(t, "auth fault cleared", func() bool { return h.has("fault auth false") })
}

func TestStopClosesWithAHandshake(t *testing.T) {
	closed := make(chan []byte, 1)
	f := &fakeSlack{scripts: []func(*wstest.Peer){func(p *wstest.Peer) {
		p.Text(`{"type":"hello","num_connections":1}`)
		for {
			fr, err := p.Read()
			if err != nil {
				return
			}
			if fr.Op == wstest.OpClose {
				closed <- fr.Payload
				p.Write(wstest.OpClose, fr.Payload)
				return
			}
		}
	}}}
	h := newRec()
	stop := run(t, f, h, nil)
	<-h.connected
	stop()
	select {
	case b := <-closed:
		if len(b) < 2 || int(b[0])<<8|int(b[1]) != 1000 {
			t.Errorf("close body % x", b)
		}
	default:
		t.Error("no Close was sent")
	}
}

func TestUnknownMessagesAreDropped(t *testing.T) {
	var logs []string
	var mu sync.Mutex
	f := &fakeSlack{scripts: []func(*wstest.Peer){func(p *wstest.Peer) {
		p.Text(`{"type":"hello","num_connections":1}`)
		p.Text(`{"type":"something_new"}`)
		p.Text(`not json`)
		p.Text(`{"type":"events_api"}`)
		p.Text(envelope("ok"))
		p.Serve(nil)
	}}}
	h := newRec()
	run(t, f, h, func(o *Options) {
		o.Log = func(s string) { mu.Lock(); logs = append(logs, s); mu.Unlock() }
	})
	if e := <-h.events; e.EnvelopeID != "ok" {
		t.Errorf("event %+v", e)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logs) != 4 || !strings.HasPrefix(logs[0], "socketmode: connected; Slack counts 1 connections") {
		t.Errorf("logs %v", logs)
	}
	for _, l := range logs {
		if strings.Contains(l, "ticket") {
			t.Errorf("a log holds the ticket: %s", l)
		}
	}
}

func TestBackoff(t *testing.T) {
	for n, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 5: 16 * time.Second, 9: 256 * time.Second, 10: 5 * time.Minute, 40: 5 * time.Minute} {
		if got := Backoff(n, 0.5); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", n, got, want)
		}
	}
	if lo, hi := Backoff(3, 0), Backoff(3, 0.999999); lo != 3200*time.Millisecond || hi < 4790*time.Millisecond || hi > 4800*time.Millisecond {
		t.Errorf("spread: %v %v", lo, hi)
	}
}

func TestSlackURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"wss://wss-primary.slack.com/link/?ticket=x": true,
		"wss://slack.com/link":                       true,
		"ws://wss-primary.slack.com/link":            false,
		"wss://slack.com.evil.example/link":          false,
		"wss://evilslack.com/link":                   false,
	} {
		u, _ := url.Parse(raw)
		if SlackURL(u) != want {
			t.Errorf("%s: %v", raw, !want)
		}
	}
}

var _ = json.Marshal

// doctor --socket: one connection, its hello's count, a closing handshake,
// and no acknowledgement of an event that arrives (design §1.5 step 5).
func TestProbe(t *testing.T) {
	got := make(chan string, 4)
	f := &fakeSlack{t: t, scripts: []func(*wstest.Peer){func(p *wstest.Peer) {
		p.Text(`{"type":"hello","num_connections":2}`)
		p.Text(envelope("E1"))
		for {
			fr, err := p.Read()
			if err != nil {
				return
			}
			if fr.Op == wstest.OpClose {
				got <- "close"
				p.Write(wstest.OpClose, fr.Payload)
				return
			}
			got <- string(fr.Payload)
		}
	}}}
	f.start()
	o := Options{
		App:      slackapi.NewReader("xapp-test-token-0000", slackapi.Options{BaseURL: f.srv.URL + "/"}),
		AllowURL: func(u *url.URL) bool { return u.Scheme == "ws" },
		Dial:     wsclient.Options{CloseWait: 300 * time.Millisecond},
	}
	n, err := Probe(context.Background(), o)
	if err != nil || n != 2 {
		t.Fatalf("Probe = %d, %v", n, err)
	}
	select {
	case s := <-got:
		if s != "close" {
			t.Errorf("sent %q before closing", s)
		}
	case <-time.After(2 * time.Second):
		t.Error("no Close was sent")
	}

	// A URL off Slack is not dialled.
	f.scripts = nil
	o.AllowURL = nil
	if _, err := Probe(context.Background(), o); err != errBadURL {
		t.Errorf("err %v", err)
	}
}

// A connection that lived ResetAfter starts the backoff over; one that did
// not goes on counting (design §5.5).
func TestBackoffResetsAfterALongConnection(t *testing.T) {
	f := &fakeSlack{open: func(n int) string {
		if n == 1 {
			return `{"ok":false,"error":"internal_error"}` // the count starts at 1
		}
		return ""
	}, scripts: []func(*wstest.Peer){
		nil,
		func(p *wstest.Peer) { // lives past ResetAfter
			p.Text(`{"type":"hello","num_connections":1}`)
			time.Sleep(300 * time.Millisecond)
		},
		func(p *wstest.Peer) { // dies at once
			p.Text(`{"type":"hello","num_connections":1}`)
			time.Sleep(20 * time.Millisecond)
		},
		func(p *wstest.Peer) {
			p.Text(`{"type":"hello","num_connections":1}`)
			p.Serve(nil)
		},
	}}
	var mu sync.Mutex
	var attempts []int
	h := newRec()
	run(t, f, h, func(o *Options) {
		o.ResetAfter = 200 * time.Millisecond
		o.Backoff = func(n int) time.Duration {
			mu.Lock()
			attempts = append(attempts, n)
			mu.Unlock()
			return 10 * time.Millisecond
		}
	})
	eventually(t, "the third connection", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.opens >= 4 })
	mu.Lock()
	defer mu.Unlock()
	// The failed open counts 1; the long connection starts over at 1; the
	// short one after it counts 2.
	if len(attempts) < 3 || attempts[0] != 1 || attempts[1] != 1 || attempts[2] != 2 {
		t.Errorf("backoff attempts %v, want [1 1 2]", attempts)
	}
}
