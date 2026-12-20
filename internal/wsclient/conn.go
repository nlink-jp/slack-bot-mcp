// Package wsclient is the client side of WebSocket (RFC 6455), as much as
// Socket Mode needs (design §5.1–§5.3): text messages only, no extensions, a
// bound on each message, every sent frame masked, pings answered, and a
// connection that stops answering found dead.
package wsclient

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// Options bound a connection. The zero value is the design's.
type Options struct {
	// Dialer opens the TCP connection; the default waits HandshakeTimeout.
	Dialer func(ctx context.Context, network, addr string) (net.Conn, error)
	// TLS is the base TLS configuration (tests add their root); the server
	// name is always the URL's host and the version at least TLS 1.2.
	TLS *tls.Config

	HandshakeTimeout time.Duration // TCP, TLS and the upgrade: 15 s
	PingInterval     time.Duration // 30 s
	PongTimeout      time.Duration // after a ping, any frame within 15 s
	IdleTimeout      time.Duration // no frame for 60 s is death
	WriteTimeout     time.Duration // one frame's write: 10 s
	CloseWait        time.Duration // for the server's Close: 5 s
	MaxMessage       int           // 1 MiB
	QueueSize        int           // frames waiting to be written: 64

	// OnFrame is called for every frame received, before it is handled.
	OnFrame func()
}

func (o Options) withDefaults() Options {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.HandshakeTimeout, 15*time.Second)
	def(&o.PingInterval, 30*time.Second)
	def(&o.PongTimeout, 15*time.Second)
	def(&o.IdleTimeout, 60*time.Second)
	def(&o.WriteTimeout, 10*time.Second)
	def(&o.CloseWait, 5*time.Second)
	if o.MaxMessage <= 0 {
		o.MaxMessage = 1 << 20
	}
	if o.QueueSize <= 0 {
		o.QueueSize = 64
	}
	if o.OnFrame == nil {
		o.OnFrame = func() {}
	}
	return o
}

// Why a connection ended.
var (
	// ErrDead: no answer to a ping, or no frame for the idle time.
	ErrDead = errors.New("the connection stopped answering")
	// ErrQueueFull: frames waited faster than they could be written.
	ErrQueueFull = errors.New("the write queue is full")
	// ErrClosing: a Close was sent; no message may follow it.
	ErrClosing = errors.New("the connection is closing")
	// ErrClosed: this side's close handshake ended.
	ErrClosed = errors.New("closed")
)

// ServerClose is a Close the server sent.
type ServerClose struct {
	Code   int
	Reason string
}

func (e *ServerClose) Error() string {
	return fmt.Sprintf("the server closed the connection (%d %q)", e.Code, e.Reason)
}

// Conn is one WebSocket connection.
type Conn struct {
	nc   net.Conn
	br   *bufio.Reader
	o    Options
	msgs chan []byte
	out  chan outFrame
	done chan struct{}

	mu        sync.Mutex
	err       error
	ended     bool
	closeSent bool
	lastFrame time.Time
	pingSent  time.Time
}

type outFrame struct {
	b []byte
	// end, when set, ends the connection with it once the frame is written.
	end error
}

// Dial opens a connection to rawURL (wss; ws only in tests). An error never
// holds the URL's query, which carries Slack's connection ticket.
func Dial(ctx context.Context, rawURL string, o Options) (*Conn, error) {
	o = o.withDefaults()
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("the connection URL does not parse")
	}
	secure := u.Scheme == "wss"
	if !secure && !(u.Scheme == "ws" && testing.Testing()) {
		return nil, fmt.Errorf("the connection URL is %q, not wss", u.Scheme)
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "443"
		if !secure {
			port = "80"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, o.HandshakeTimeout)
	defer cancel()
	dial := o.Dialer
	if dial == nil {
		d := &net.Dialer{}
		dial = d.DialContext
	}
	nc, err := dial(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", host, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = nc.SetDeadline(deadline)
	}
	if secure {
		cfg := &tls.Config{}
		if o.TLS != nil {
			cfg = o.TLS.Clone()
		}
		cfg.ServerName = host
		if cfg.MinVersion < tls.VersionTLS12 {
			cfg.MinVersion = tls.VersionTLS12
		}
		tc := tls.Client(nc, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			nc.Close()
			return nil, fmt.Errorf("TLS with %s: %w", host, err)
		}
		nc = tc
	}
	br := bufio.NewReader(nc)
	if err := handshake(nc, br, u); err != nil {
		nc.Close()
		return nil, fmt.Errorf("WebSocket handshake with %s: %w", host, err)
	}
	_ = nc.SetDeadline(time.Time{})
	c := &Conn{
		nc: nc, br: br, o: o,
		msgs:      make(chan []byte),
		out:       make(chan outFrame, o.QueueSize),
		done:      make(chan struct{}),
		lastFrame: time.Now(),
	}
	go c.readLoop()
	go c.writeLoop()
	go c.watchLoop()
	return c, nil
}

// handshake sends the opening handshake and checks the answer (RFC 6455 §4.1).
func handshake(nc net.Conn, br *bufio.Reader, u *url.URL) error {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	key := base64.StdEncoding.EncodeToString(raw[:])
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	req := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + u.Host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := nc.Write([]byte(req)); err != nil {
		return err
	}
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Body.Close()
		return fmt.Errorf("status %d, not 101", resp.StatusCode)
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		return errors.New("no Upgrade: websocket")
	}
	if !headerHasToken(resp.Header, "Connection", "upgrade") {
		return errors.New("no Connection: Upgrade")
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != AcceptKey(key) {
		return errors.New("Sec-WebSocket-Accept does not match the key")
	}
	if resp.Header.Get("Sec-WebSocket-Extensions") != "" || resp.Header.Get("Sec-WebSocket-Protocol") != "" {
		return errors.New("the server chose an extension or subprotocol none was offered")
	}
	return nil
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// AcceptKey is the Sec-WebSocket-Accept for a key (RFC 6455 §1.3, §4.2.2).
func AcceptKey(key string) string {
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(h[:])
}

// Messages delivers each text message; it is closed when the connection ends.
func (c *Conn) Messages() <-chan []byte { return c.msgs }

// Done is closed when the connection has ended.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err says why the connection ended (nil while it lives).
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Send queues a text message. A full queue ends the connection: dropping an
// acknowledgement would only make Slack send the event again, so closing is
// no worse and frees the writer (design §5.2).
func (c *Conn) Send(b []byte) error {
	c.mu.Lock()
	closing := c.closeSent
	c.mu.Unlock()
	if closing {
		return ErrClosing
	}
	return c.enqueue(outFrame{b: appendFrame(nil, opText, b)})
}

func (c *Conn) enqueue(f outFrame) error {
	select {
	case <-c.done:
		return c.Err()
	default:
	}
	select {
	case c.out <- f:
		return nil
	default:
		c.end(ErrQueueFull)
		return ErrQueueFull
	}
}

// Close runs this side's close handshake: a Close (1000), then the server's
// Close or CloseWait, then the TCP connection. Messages that arrive meanwhile
// are still delivered. It returns when the connection has ended.
func (c *Conn) Close() {
	c.mu.Lock()
	already := c.closeSent || c.ended
	c.closeSent = true
	c.mu.Unlock()
	if !already {
		if c.enqueue(outFrame{b: appendFrame(nil, opClose, closePayload(CloseNormal, ""))}) == nil {
			t := time.AfterFunc(c.o.CloseWait, func() { c.end(ErrClosed) })
			defer t.Stop()
		}
	}
	<-c.done
}

// end ends the connection once, with why.
func (c *Conn) end(why error) {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		return
	}
	c.ended = true
	c.err = why
	c.mu.Unlock()
	c.nc.Close()
	close(c.done)
}

func (c *Conn) readLoop() {
	defer close(c.msgs)
	var msg []byte
	inMessage := false
	for {
		f, err := readFrame(c.br, c.o.MaxMessage)
		if err != nil {
			c.fail(err)
			return
		}
		c.mu.Lock()
		c.lastFrame = time.Now()
		c.mu.Unlock()
		c.o.OnFrame()
		switch f.op {
		case opPing:
			_ = c.enqueue(outFrame{b: appendFrame(nil, opPong, f.payload)})
		case opPong:
		case opClose:
			code, reason, err := parseClose(f.payload)
			if err != nil {
				c.fail(err)
				return
			}
			c.mu.Lock()
			sent := c.closeSent
			c.closeSent = true
			c.mu.Unlock()
			if sent {
				c.end(ErrClosed)
				return
			}
			var body []byte
			if code != 1005 {
				body = closePayload(code, "")
			}
			why := &ServerClose{Code: code, Reason: reason}
			if c.enqueue(outFrame{b: appendFrame(nil, opClose, body), end: why}) != nil {
				c.end(why)
			}
			return
		case opText, opContinuation:
			if f.op == opText && inMessage {
				c.fail(protocolErr(CloseProtocolError, "a new message inside a fragmented one"))
				return
			}
			if f.op == opContinuation && !inMessage {
				c.fail(protocolErr(CloseProtocolError, "a continuation with no message"))
				return
			}
			if len(msg)+len(f.payload) > c.o.MaxMessage {
				c.fail(protocolErr(CloseTooBig, "a message over %d bytes", c.o.MaxMessage))
				return
			}
			msg = append(msg, f.payload...)
			inMessage = !f.fin
			if f.fin {
				if !utf8.Valid(msg) {
					c.fail(protocolErr(CloseInvalidPayload, "a text message that is not UTF-8"))
					return
				}
				select {
				case c.msgs <- msg:
				case <-c.done:
					return
				}
				msg = nil
			}
		}
	}
}

// fail ends the connection after a read error: a broken frame is answered
// with a Close carrying its code.
func (c *Conn) fail(err error) {
	var pe *ProtocolError
	if errors.As(err, &pe) {
		c.mu.Lock()
		sent := c.closeSent
		c.closeSent = true
		c.mu.Unlock()
		if !sent && c.enqueue(outFrame{b: appendFrame(nil, opClose, closePayload(pe.Code, "")), end: err}) == nil {
			return
		}
	}
	c.end(err)
}

func (c *Conn) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case f := <-c.out:
			_ = c.nc.SetWriteDeadline(time.Now().Add(c.o.WriteTimeout))
			if _, err := c.nc.Write(f.b); err != nil {
				c.end(err)
				return
			}
			if f.end != nil {
				c.end(f.end)
				return
			}
		}
	}
}

// watchLoop pings every PingInterval and ends a connection that does not
// answer (design §5.3). After a sleep, the ticker fires late and the first
// ping finds the connection dead.
func (c *Conn) watchLoop() {
	tick := time.NewTicker(c.o.PingInterval)
	defer tick.Stop()
	check := time.NewTimer(time.Hour)
	check.Stop()
	defer check.Stop()
	waiting := false // a ping is out and its PongTimeout has not passed
	for {
		select {
		case <-c.done:
			return
		case <-tick.C:
			c.mu.Lock()
			idle := time.Since(c.lastFrame)
			c.mu.Unlock()
			if idle >= c.o.IdleTimeout {
				c.end(ErrDead)
				return
			}
			if waiting {
				continue
			}
			c.mu.Lock()
			c.pingSent = time.Now()
			c.mu.Unlock()
			if c.enqueue(outFrame{b: appendFrame(nil, opPing, nil)}) != nil {
				return
			}
			waiting = true
			check.Reset(c.o.PongTimeout)
		case <-check.C:
			waiting = false
			c.mu.Lock()
			answered := c.lastFrame.After(c.pingSent)
			idle := time.Since(c.lastFrame)
			c.mu.Unlock()
			if !answered || idle >= c.o.IdleTimeout {
				c.end(ErrDead)
				return
			}
		}
	}
}
