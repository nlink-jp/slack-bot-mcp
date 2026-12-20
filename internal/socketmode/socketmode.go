// Package socketmode keeps a Socket Mode connection (design §5.1, §5.4–§5.6):
// it opens connections with the connection token, hands events_api payloads
// to the watch and acknowledges them once the watch has taken them, switches
// connections on disconnect, reconnects with backoff, and finds when the
// app's events are split with another connection.
package socketmode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/wsclient"
)

// Event is one events_api envelope's payload.
type Event struct {
	EnvelopeID string
	Payload    json.RawMessage
	// Closing: it came on a connection this side has already sent Close on,
	// so it cannot be acknowledged (RFC 6455 §5.5.1); Slack sends it again.
	Closing bool
}

// Split is what the hello of a connection says about other connections.
type Split struct {
	NumConnections int // Slack's count
	Own            int // this process's, with connections lost uncleanly within T
}

// Handler is what the watch does with the connection. Its methods are called
// from one goroutine, except Frame, which is called from the reader.
type Handler interface {
	// Frame: a frame arrived (proof the connection lives) at this wall time.
	Frame(at time.Time)
	// Event takes an event; true means it is kept (the los queue holds it)
	// and may be acknowledged.
	Event(e Event) bool
	// Connected: a connection said hello. A switch (disconnect, a checking
	// connection) is not a break; a first connection or one after a loss is.
	Connected(afterBreak bool)
	// Lost: the only live connection ended without this side closing it,
	// or was closed because Socket Mode was turned off (link_disabled).
	Lost()
	// Fault reports a fault starting (on) or ending (off): auth,
	// unreachable, rate_limited, bad_response.
	Fault(reason string, on bool)
	// Suspect: another connection may be taking events; nothing is sent
	// yet. Events after lastClean may have gone to it.
	Suspect(lastClean time.Time, s Split)
	// SplitConfirmed: a checking connection still saw another connection.
	SplitConfirmed(s Split)
	// SplitCleared: a hello with no other connection; confirmed says
	// whether the split had been confirmed.
	SplitCleared(confirmed bool)
}

// Options are the client's. Zero durations are the design's.
type Options struct {
	// App calls apps.connections.open with the connection token.
	App *slackapi.Reader
	// Dial bounds each WebSocket connection.
	Dial wsclient.Options
	// AllowURL decides whether a connection URL may be used; the default
	// takes wss on slack.com and its subdomains only (design §5.1).
	AllowURL func(*url.URL) bool
	// Log records what is dropped or unusual; never a URL's query.
	Log func(string)

	HelloTimeout        time.Duration // 15 s
	LostWindow          time.Duration // T of design §5.6: 10 min until measured
	SuspectWait         time.Duration // 5 min
	ConfirmedRecheck    time.Duration // 10 min
	LinkDisabledRecheck time.Duration // 10 min
	// Backoff is the wait before the n-th reconnection (n from 1); the
	// default is 1 s doubling to 5 min, ±20%.
	Backoff func(n int) time.Duration
	// ResetAfter: a connection that lived this long resets the backoff (1 min).
	ResetAfter time.Duration
}

func (o Options) withDefaults() Options {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.HelloTimeout, 15*time.Second)
	def(&o.LostWindow, 10*time.Minute)
	def(&o.SuspectWait, 5*time.Minute)
	def(&o.ConfirmedRecheck, 10*time.Minute)
	def(&o.LinkDisabledRecheck, 10*time.Minute)
	def(&o.ResetAfter, time.Minute)
	if o.Backoff == nil {
		o.Backoff = func(n int) time.Duration { return Backoff(n, rand.Float64()) }
	}
	if o.AllowURL == nil {
		o.AllowURL = SlackURL
	}
	if o.Log == nil {
		o.Log = func(string) {}
	}
	return o
}

// SlackURL accepts wss on slack.com or a subdomain of it.
func SlackURL(u *url.URL) bool {
	h := strings.ToLower(u.Hostname())
	return u.Scheme == "wss" && (h == "slack.com" || strings.HasSuffix(h, ".slack.com"))
}

// Backoff is the wait before the n-th reconnection: 1 s doubling to 5 min,
// spread ±20% by r in [0, 1) (design §5.5).
func Backoff(n int, r float64) time.Duration {
	d := time.Second
	for i := 1; i < n && d < 5*time.Minute; i++ {
		d *= 2
	}
	d = min(d, 5*time.Minute)
	return time.Duration(float64(d) * (0.8 + 0.4*r))
}

// The faults.
const (
	FaultAuth        = "auth"
	FaultUnreachable = "unreachable"
	FaultRateLimited = "rate_limited"
	FaultBadResponse = "bad_response"
)

// Client runs the connections.
type Client struct {
	o Options
	h Handler

	msgs chan message
	ends chan *conn

	current  *conn
	closing  map[*conn]bool
	lost     []time.Time // connections lost without a close handshake
	faults   map[string]bool
	attempts int

	lastClean time.Time // the last hello that saw no other connection
	suspect   bool
	confirmed bool
	checkAt   <-chan time.Time
	// disabled: Socket Mode was turned off (link_disabled). Opening is
	// tried every LinkDisabledRecheck, and the auth fault stays until a
	// connection has lived ResetAfter (enableAt), so health does not flap
	// if Slack opens a connection only to disable it again.
	disabled bool
	enableAt <-chan time.Time
	stopping bool
}

type conn struct {
	ws     *wsclient.Conn
	opened time.Time
}

type message struct {
	c *conn
	b []byte
}

// New returns a client.
func New(o Options, h Handler) *Client {
	return &Client{
		o: o.withDefaults(), h: h,
		msgs:    make(chan message),
		ends:    make(chan *conn),
		closing: map[*conn]bool{},
		faults:  map[string]bool{},
	}
}

// errLinkDisabled: Socket Mode was turned off for the app.
var errLinkDisabled = errors.New("Socket Mode is disabled for the app (link_disabled)")

// Run keeps a connection until ctx ends, then closes every connection with
// the close handshake and returns.
func (c *Client) Run(ctx context.Context) {
	defer c.shutdown()
	var wait <-chan time.Time
	broken := true // the next hello follows a break
	for {
		if c.current == nil && wait == nil {
			if err := c.open(ctx, broken); err != nil {
				if ctx.Err() != nil {
					return
				}
				d := c.failed(err)
				if c.disabled {
					d = c.o.LinkDisabledRecheck
				}
				wait = time.After(d)
				continue
			}
			broken = false
		}
		select {
		case <-ctx.Done():
			return
		case <-wait:
			wait = nil
		case m := <-c.msgs:
			if err := c.handle(ctx, m); errors.Is(err, errLinkDisabled) {
				c.fault(FaultAuth, true)
				c.closeConn(c.current)
				c.current = nil
				c.h.Lost() // what comes while it is off is read back (design §4.5)
				broken = true
				c.disabled, c.enableAt = true, nil
				wait = time.After(c.o.LinkDisabledRecheck)
			}
		case <-c.enableAt:
			c.enableAt = nil
			if c.current != nil && c.disabled {
				c.disabled = false
				c.fault(FaultAuth, false)
			}
		case e := <-c.ends:
			if e == c.current {
				c.current = nil
				// Slack may count a connection that died without a close
				// handshake for a while (design §5.6).
				var sc *wsclient.ServerClose
				if !errors.As(e.ws.Err(), &sc) {
					c.lost = append(c.lost, time.Now())
				}
				if e.ws.Err() != nil {
					c.o.Log(fmt.Sprintf("socketmode: connection lost: %v", e.ws.Err()))
				}
				c.h.Lost()
				broken = true
				if time.Since(e.opened) >= c.o.ResetAfter {
					c.attempts = 0
				}
				c.attempts++
				wait = time.After(c.o.Backoff(c.attempts))
			} else {
				delete(c.closing, e)
			}
		case <-c.checkAt:
			c.checkAt = nil
			if c.current != nil {
				c.switchConn(ctx)
			}
		}
	}
}

// failed records why opening failed and says how long to wait.
func (c *Client) failed(err error) time.Duration {
	c.o.Log(fmt.Sprintf("socketmode: cannot connect: %v", err))
	c.attempts++
	d := c.o.Backoff(c.attempts)
	var se *slackapi.Error
	switch {
	case errors.As(err, &se) && se.Kind == slackapi.KindAuth:
		c.fault(FaultAuth, true)
	case errors.As(err, &se) && se.Kind == slackapi.KindRateLimited:
		c.fault(FaultRateLimited, true)
		d = max(d, time.Duration(se.RetryAfter)*time.Second)
	case errors.As(err, &se) && se.Kind == slackapi.KindUnreachable:
		c.fault(FaultUnreachable, true)
	case errors.As(err, &se):
		c.fault(FaultBadResponse, true)
	case errors.Is(err, errBadURL):
		c.fault(FaultBadResponse, true)
	default:
		c.fault(FaultUnreachable, true)
	}
	return d
}

func (c *Client) fault(reason string, on bool) {
	if c.faults[reason] == on {
		return
	}
	if on {
		c.faults[reason] = true
	} else {
		delete(c.faults, reason)
	}
	c.h.Fault(reason, on)
}

var errBadURL = errors.New("apps.connections.open gave a URL that is not wss on Slack")

// connect asks for a connection URL and opens it.
func (c *Client) connect(ctx context.Context, dial wsclient.Options) (*wsclient.Conn, error) {
	resp, err := c.o.App.Call(ctx, slackapi.AppsConnectionsOpen, nil)
	if err != nil {
		return nil, err
	}
	var open struct {
		URL string `json:"url"`
	}
	if err := resp.Decode(&open); err != nil {
		return nil, err
	}
	u, err := url.Parse(open.URL)
	if err != nil || !c.o.AllowURL(u) {
		return nil, errBadURL
	}
	return wsclient.Dial(ctx, open.URL, dial)
}

// Probe opens one connection, waits for its hello and closes it, for doctor
// --socket (design §1.5 step 5). Nothing that arrives is acknowledged, so
// Slack sends it again to another connection. It returns Slack's
// num_connections, or -1 when hello did not say.
func Probe(ctx context.Context, o Options) (int, error) {
	c := &Client{o: o.withDefaults()}
	ws, err := c.connect(ctx, c.o.Dial)
	if err != nil {
		return 0, err
	}
	n, err := c.hello(ws)
	// Read what else arrives until the close ends, unanswered.
	go func() {
		for range ws.Messages() {
		}
	}()
	ws.Close()
	return n, err
}

// dial opens a connection and waits for its hello.
func (c *Client) dial(ctx context.Context) (*conn, int, error) {
	dial := c.o.Dial
	frame := dial.OnFrame
	dial.OnFrame = func() {
		c.h.Frame(time.Now())
		if frame != nil {
			frame()
		}
	}
	ws, err := c.connect(ctx, dial)
	if err != nil {
		return nil, 0, err
	}
	n, err := c.hello(ws)
	if err != nil {
		ws.Close()
		return nil, 0, err
	}
	cn := &conn{ws: ws, opened: time.Now()}
	go func() {
		for b := range ws.Messages() {
			c.msgs <- message{cn, b}
		}
		c.ends <- cn
	}()
	return cn, n, nil
}

// hello reads the connection's first message, which must be hello.
func (c *Client) hello(ws *wsclient.Conn) (int, error) {
	select {
	case b, ok := <-ws.Messages():
		if !ok {
			return 0, fmt.Errorf("the connection ended before hello: %w", ws.Err())
		}
		var h struct {
			Type           string `json:"type"`
			NumConnections *int   `json:"num_connections"`
		}
		if json.Unmarshal(b, &h) != nil || h.Type != "hello" {
			return 0, errors.New("the first message was not hello")
		}
		if h.NumConnections == nil {
			c.o.Log("socketmode: hello without num_connections")
			return -1, nil
		}
		return *h.NumConnections, nil
	case <-time.After(c.o.HelloTimeout):
		return 0, errors.New("no hello in time")
	}
}

// open opens the first connection, or one after a loss.
func (c *Client) open(ctx context.Context, afterBreak bool) error {
	cn, n, err := c.dial(ctx)
	if err != nil {
		return err
	}
	c.current = cn
	// A connection after a break is a change worth one line; the counts
	// are what design §5.6 and measurement M7 judge by.
	c.o.Log(fmt.Sprintf("socketmode: connected; Slack counts %d connections for the app, %d of them this watch's", n, c.own(nil)))
	c.helloArrived(n, nil)
	for _, f := range []string{FaultAuth, FaultUnreachable, FaultRateLimited, FaultBadResponse} {
		if f == FaultAuth && c.disabled {
			c.enableAt = time.After(c.o.ResetAfter)
			continue
		}
		c.fault(f, false)
	}
	c.h.Connected(afterBreak)
	return nil
}

// switchConn opens a new connection, then closes the old one (design §5.4):
// not a break.
func (c *Client) switchConn(ctx context.Context) {
	old := c.current
	cn, n, err := c.dial(ctx)
	if err != nil {
		c.o.Log(fmt.Sprintf("socketmode: cannot open the next connection: %v", err))
		// The old one goes on until it ends; then the loop reconnects.
		return
	}
	c.current = cn
	// Slack counts the old connection too until it is closed.
	c.helloArrived(n, old)
	c.h.Connected(false)
	c.closeConn(old)
}

func (c *Client) closeConn(cn *conn) {
	if cn == nil || c.closing[cn] {
		return
	}
	c.closing[cn] = true
	go cn.ws.Close()
}

// own counts this process's connections as Slack may: those open (the
// closing ones too, until they end) and those lost uncleanly within T.
func (c *Client) own(switching *conn) int {
	n := len(c.closing)
	if c.current != nil {
		n++
	}
	if switching != nil && !c.closing[switching] {
		n++
	}
	keep := c.lost[:0]
	for _, at := range c.lost {
		if time.Since(at) < c.o.LostWindow {
			keep = append(keep, at)
		}
	}
	c.lost = keep
	return n + len(c.lost)
}

// helloArrived applies design §5.6 to a hello's count.
// switching is the connection being replaced, still open.
func (c *Client) helloArrived(num int, switching *conn) {
	now := time.Now()
	if num < 0 {
		return
	}
	s := Split{NumConnections: num, Own: c.own(switching)}
	if s.NumConnections-s.Own <= 0 {
		if c.suspect || c.confirmed {
			c.h.SplitCleared(c.confirmed)
		}
		c.suspect, c.confirmed = false, false
		c.checkAt = nil
		c.lastClean = now
		return
	}
	switch {
	case c.confirmed:
		c.checkAt = time.After(c.o.ConfirmedRecheck)
	case c.suspect:
		c.suspect, c.confirmed = false, true
		c.h.SplitConfirmed(s)
		c.checkAt = time.After(c.o.ConfirmedRecheck)
	default:
		c.suspect = true
		last := c.lastClean
		if last.IsZero() {
			last = now
		}
		c.h.Suspect(last, s)
		c.checkAt = time.After(c.o.SuspectWait)
	}
}

// handle reads one message.
func (c *Client) handle(ctx context.Context, m message) error {
	var env struct {
		Type       string          `json:"type"`
		EnvelopeID string          `json:"envelope_id"`
		Reason     string          `json:"reason"`
		Payload    json.RawMessage `json:"payload"`
		NumConns   *int            `json:"num_connections"`
	}
	if err := json.Unmarshal(m.b, &env); err != nil {
		c.o.Log("socketmode: a message that is not JSON was dropped")
		return nil
	}
	closing := c.closing[m.c]
	switch env.Type {
	case "events_api":
		if env.EnvelopeID == "" || len(env.Payload) == 0 {
			c.o.Log("socketmode: an events_api message without envelope_id or payload was dropped")
			return nil
		}
		kept := c.h.Event(Event{EnvelopeID: env.EnvelopeID, Payload: env.Payload, Closing: closing})
		if kept && !closing {
			c.ack(m.c, env.EnvelopeID)
		}
	case "disconnect":
		if env.Reason == "link_disabled" {
			return errLinkDisabled
		}
		if m.c == c.current && !c.stopping {
			c.switchConn(ctx)
		}
	case "slash_commands", "interactive":
		if !closing && env.EnvelopeID != "" {
			c.ack(m.c, env.EnvelopeID)
		}
	case "hello":
		if env.NumConns != nil && m.c == c.current {
			c.helloArrived(*env.NumConns, nil)
		}
	default:
		c.o.Log(fmt.Sprintf("socketmode: a message of type %q was dropped", truncate(env.Type, 40)))
	}
	return nil
}

func (c *Client) ack(cn *conn, id string) {
	b, _ := json.Marshal(map[string]string{"envelope_id": id})
	if err := cn.ws.Send(b); err != nil {
		c.o.Log(fmt.Sprintf("socketmode: the acknowledgement could not be queued: %v", err))
	}
}

// shutdown closes every connection with the close handshake. Events that
// arrive meanwhile are still handed over (unacknowledged), and it returns
// once every connection has ended.
func (c *Client) shutdown() {
	c.stopping = true
	if c.current != nil {
		c.closeConn(c.current)
		c.current = nil
	}
	for len(c.closing) > 0 {
		select {
		case m := <-c.msgs:
			c.handle(context.Background(), m)
		case e := <-c.ends:
			delete(c.closing, e)
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
