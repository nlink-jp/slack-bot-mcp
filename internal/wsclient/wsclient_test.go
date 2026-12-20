package wsclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/wsclient/wstest"
)

// The examples of RFC 6455 §1.3 and §5.7.
func TestAcceptKeyRFCExample(t *testing.T) {
	if got := AcceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Errorf("AcceptKey = %s", got)
	}
}

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

func TestFrameRFCExamples(t *testing.T) {
	// A single-frame masked text message.
	got := appendFrameKey(nil, opText, []byte("Hello"), [4]byte{0x37, 0xfa, 0x21, 0x3d})
	if want := unhex("81 85 37 fa 21 3d 7f 9f 4d 51 58"); !bytes.Equal(got, want) {
		t.Errorf("masked Hello = % x, want % x", got, want)
	}
	read := func(b []byte) frame {
		t.Helper()
		f, err := readFrame(bufio.NewReader(bytes.NewReader(b)), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	// A single-frame unmasked text message.
	if f := read(unhex("81 05 48 65 6c 6c 6f")); !f.fin || f.op != opText || string(f.payload) != "Hello" {
		t.Errorf("unmasked Hello: %+v", f)
	}
	// A fragmented unmasked text message.
	f1 := read(unhex("01 03 48 65 6c"))
	f2 := read(unhex("80 02 6c 6f"))
	if f1.fin || f1.op != opText || !f2.fin || f2.op != opContinuation || string(f1.payload)+string(f2.payload) != "Hello" {
		t.Errorf("fragments: %+v %+v", f1, f2)
	}
	// Unmasked ping.
	if f := read(unhex("89 05 48 65 6c 6c 6f")); f.op != opPing || string(f.payload) != "Hello" {
		t.Errorf("ping: %+v", f)
	}
	// 256 bytes in one frame: 16-bit length.
	if f := read(append(unhex("82 7E 01 00")[:0:0], append([]byte{0x81, 0x7E, 0x01, 0x00}, make([]byte, 256)...)...)); len(f.payload) != 256 {
		t.Errorf("256 bytes: %d", len(f.payload))
	}
	// 64 KiB in one frame: 64-bit length.
	if f := read(append(unhex("81 7F 00 00 00 00 00 01 00 00"), make([]byte, 65536)...)); len(f.payload) != 65536 {
		t.Errorf("64 KiB: %d", len(f.payload))
	}
	// Sent lengths use the same three forms.
	for _, n := range []int{125, 126, 65535, 65536} {
		b := appendFrame(nil, opText, make([]byte, n))
		var hdr int
		switch {
		case n < 126:
			hdr = 2
		case n <= 0xFFFF:
			hdr = 4
		default:
			hdr = 10
		}
		if b[1]&0x80 == 0 || len(b) != hdr+4+n {
			t.Errorf("%d bytes: frame of %d, mask bit %v", n, len(b), b[1]&0x80 != 0)
		}
	}
}

func TestFrameRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		b    []byte
		code int
	}{
		"reserved bit":         {unhex("C1 00"), CloseProtocolError},
		"masked by server":     {unhex("81 80 00 00 00 00"), CloseProtocolError},
		"64-bit top bit":       {unhex("81 7F 80 00 00 00 00 00 00 01"), CloseProtocolError},
		"long control":         {append(unhex("89 7E 00 7E"), make([]byte, 126)...), CloseProtocolError},
		"fragmented control":   {unhex("09 00"), CloseProtocolError},
		"binary":               {unhex("82 00"), CloseUnsupportedData},
		"unknown opcode":       {unhex("83 00"), CloseProtocolError},
		"past the frame limit": {append(unhex("81 7E 04 01"), make([]byte, 1025)...), CloseTooBig},
	} {
		_, err := readFrame(bufio.NewReader(bytes.NewReader(c.b)), 1024)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != c.code {
			t.Errorf("%s: %v, want close %d", name, err, c.code)
		}
	}
}

func TestParseClose(t *testing.T) {
	if code, _, err := parseClose(nil); err != nil || code != 1005 {
		t.Errorf("empty: %d %v", code, err)
	}
	if code, reason, err := parseClose(closePayload(1001, "going")); err != nil || code != 1001 || reason != "going" {
		t.Errorf("1001: %d %q %v", code, reason, err)
	}
	for name, p := range map[string][]byte{
		"one byte":         {0x03},
		"code 999":         closePayload(999, ""),
		"code 1005":        closePayload(1005, ""),
		"code 1006":        closePayload(1006, ""),
		"code 2000":        closePayload(2000, ""),
		"reason not UTF-8": append(closePayload(1000, ""), 0xff, 0xfe),
	} {
		if _, _, err := parseClose(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// --- a WebSocket server for the tests ---------------------------------------

type peer struct {
	t  *testing.T
	nc net.Conn
	rw *bufio.ReadWriter
}

// write sends an unmasked frame.
func (p *peer) write(fin bool, op byte, payload []byte) {
	b := op
	if fin {
		b |= 0x80
	}
	h := []byte{b}
	switch n := len(payload); {
	case n < 126:
		h = append(h, byte(n))
	case n <= 0xFFFF:
		h = append(h, 126)
		h = binary.BigEndian.AppendUint16(h, uint16(n))
	default:
		h = append(h, 127)
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	p.rw.Write(h)
	p.rw.Write(payload)
	p.rw.Flush()
}

// read reads a client frame and checks that it is masked.
func (p *peer) read() (frame, error) {
	var h [2]byte
	if _, err := io.ReadFull(p.rw, h[:]); err != nil {
		return frame{}, err
	}
	if h[1]&0x80 == 0 {
		p.t.Errorf("the client sent an unmasked frame")
	}
	n := uint64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		io.ReadFull(p.rw, b[:])
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		io.ReadFull(p.rw, b[:])
		n = binary.BigEndian.Uint64(b[:])
	}
	var key [4]byte
	io.ReadFull(p.rw, key[:])
	payload := make([]byte, n)
	if _, err := io.ReadFull(p.rw, payload); err != nil {
		return frame{}, err
	}
	for i := range payload {
		payload[i] ^= key[i%4]
	}
	return frame{fin: h[0]&0x80 != 0, op: h[0] & 0x0F, payload: payload}, nil
}

// drain reads client frames until the connection ends.
func (p *peer) drain() {
	for {
		if _, err := p.read(); err != nil {
			return
		}
	}
}

// readUntil reads client frames until one with op, answering nothing.
func (p *peer) readUntil(op byte) frame {
	p.t.Helper()
	for {
		f, err := p.read()
		if err != nil {
			p.t.Fatalf("waiting for op %d: %v", op, err)
		}
		if f.op == op {
			return f
		}
	}
}

type upgrade struct {
	accept     func(key string) string
	extraHeads string
}

// serve starts a server that upgrades and hands the connection to script.
func serve(t *testing.T, up upgrade, script func(p *peer)) string {
	if up.accept == nil {
		up.accept = AcceptKey
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sec-WebSocket-Version") != "13" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			t.Errorf("handshake headers: %v", r.Header)
		}
		if r.URL.Query().Get("ticket") != "secret-ticket" {
			t.Errorf("the query did not reach the server: %q", r.URL.RawQuery)
		}
		nc, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer nc.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			up.accept(r.Header.Get("Sec-WebSocket-Key")) + "\r\n" + up.extraHeads + "\r\n")
		rw.Flush()
		script(&peer{t: t, nc: nc, rw: rw})
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/link/?ticket=secret-ticket&app_id=A0TEST"
}

func dial(t *testing.T, url string, o Options) *Conn {
	t.Helper()
	c, err := Dial(context.Background(), url, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.end(ErrClosed) })
	return c
}

func next(t *testing.T, c *Conn) string {
	t.Helper()
	select {
	case m, ok := <-c.Messages():
		if !ok {
			t.Fatalf("no message: %v", c.Err())
		}
		return string(m)
	case <-time.After(5 * time.Second):
		t.Fatal("no message in time")
	}
	return ""
}

func ended(t *testing.T, c *Conn) error {
	t.Helper()
	select {
	case <-c.Done():
		return c.Err()
	case <-time.After(5 * time.Second):
		t.Fatal("the connection did not end")
	}
	return nil
}

// --- the connection ----------------------------------------------------------

func TestMessagesFragmentsPingAndSend(t *testing.T) {
	got := make(chan string, 4)
	url := serve(t, upgrade{}, func(p *peer) {
		p.write(true, opText, []byte(`{"type":"hello"}`))
		p.write(false, opText, []byte("Hel"))
		p.write(true, opPing, []byte("are you there"))
		p.write(true, opContinuation, []byte("lo"))
		pong := p.readUntil(opPong)
		got <- "pong:" + string(pong.payload)
		f := p.readUntil(opText)
		got <- "text:" + string(f.payload)
		p.drain()
	})
	frames := 0
	c := dial(t, url, Options{OnFrame: func() { frames++ }})
	if m := next(t, c); m != `{"type":"hello"}` {
		t.Errorf("first message %q", m)
	}
	if m := next(t, c); m != "Hello" {
		t.Errorf("fragmented message %q", m)
	}
	if g := <-got; g != "pong:are you there" {
		t.Errorf("%s", g)
	}
	c.Send([]byte(`{"envelope_id":"e1"}`))
	if g := <-got; g != `text:{"envelope_id":"e1"}` {
		t.Errorf("%s", g)
	}
	if frames != 4 {
		t.Errorf("OnFrame called %d times, want 4", frames)
	}
}

func TestServerClose(t *testing.T) {
	reply := make(chan []byte, 1)
	url := serve(t, upgrade{}, func(p *peer) {
		p.write(true, opClose, closePayload(1001, "going away"))
		f := p.readUntil(opClose)
		reply <- f.payload
		// The client closes TCP after its reply.
		if _, err := p.read(); err == nil {
			t.Error("the client kept the connection open")
		}
	})
	c := dial(t, url, Options{})
	var sc *ServerClose
	if err := ended(t, c); !errors.As(err, &sc) || sc.Code != 1001 || sc.Reason != "going away" {
		t.Fatalf("ended with %v", err)
	}
	if b := <-reply; !bytes.Equal(b, closePayload(1001, "")) {
		t.Errorf("the reply's body is % x", b)
	}
}

func TestClientCloseWaitsAndStillDelivers(t *testing.T) {
	url := serve(t, upgrade{}, func(p *peer) {
		f := p.readUntil(opClose)
		if !bytes.Equal(f.payload, closePayload(CloseNormal, "")) {
			t.Errorf("close body % x", f.payload)
		}
		p.write(true, opText, []byte("late event"))
		time.Sleep(100 * time.Millisecond)
		p.write(true, opClose, f.payload)
	})
	c := dial(t, url, Options{})
	got := make(chan string, 1)
	go func() {
		for m := range c.Messages() {
			got <- string(m)
		}
	}()
	c.Close()
	if err := c.Err(); !errors.Is(err, ErrClosed) {
		t.Errorf("ended with %v", err)
	}
	select {
	case m := <-got:
		if m != "late event" {
			t.Errorf("message %q", m)
		}
	case <-time.After(time.Second):
		t.Error("the message sent during the close was lost")
	}
}

func TestClientCloseGivesUpOnASilentServer(t *testing.T) {
	url := serve(t, upgrade{}, func(p *peer) {
		p.readUntil(opClose)
		time.Sleep(2 * time.Second)
	})
	c := dial(t, url, Options{CloseWait: 200 * time.Millisecond})
	start := time.Now()
	c.Close()
	if d := time.Since(start); d > time.Second || !errors.Is(c.Err(), ErrClosed) {
		t.Errorf("Close took %v and ended with %v", d, c.Err())
	}
}

func TestNoPongIsDeath(t *testing.T) {
	url := serve(t, upgrade{}, func(p *peer) {
		p.readUntil(opPing) // and answer nothing
		time.Sleep(2 * time.Second)
	})
	c := dial(t, url, Options{PingInterval: 100 * time.Millisecond, PongTimeout: 100 * time.Millisecond})
	if err := ended(t, c); !errors.Is(err, ErrDead) {
		t.Errorf("ended with %v", err)
	}
}

func TestPongKeepsItAlive(t *testing.T) {
	url := serve(t, upgrade{}, func(p *peer) {
		for {
			f, err := p.read()
			if err != nil {
				return
			}
			if f.op == opPing {
				p.write(true, opPong, f.payload)
			}
		}
	})
	c := dial(t, url, Options{PingInterval: 50 * time.Millisecond, PongTimeout: 100 * time.Millisecond})
	time.Sleep(300 * time.Millisecond)
	select {
	case <-c.Done():
		t.Fatalf("ended with %v", c.Err())
	default:
	}
}

func TestBrokenMessagesCloseWithTheirCode(t *testing.T) {
	for name, c := range map[string]struct {
		send func(p *peer)
		code int
	}{
		"too big": {func(p *peer) {
			p.write(false, opText, make([]byte, 600))
			p.write(true, opContinuation, make([]byte, 600))
		}, CloseTooBig},
		"not UTF-8":             {func(p *peer) { p.write(true, opText, []byte{0xff, 0xfe}) }, CloseInvalidPayload},
		"continuation alone":    {func(p *peer) { p.write(true, opContinuation, []byte("x")) }, CloseProtocolError},
		"text inside fragments": {func(p *peer) { p.write(false, opText, []byte("a")); p.write(true, opText, []byte("b")) }, CloseProtocolError},
		"bad close code":        {func(p *peer) { p.write(true, opClose, closePayload(1006, "")) }, CloseProtocolError},
	} {
		t.Run(name, func(t *testing.T) {
			sent := make(chan int, 1)
			url := serve(t, upgrade{}, func(p *peer) {
				c.send(p)
				f := p.readUntil(opClose)
				sent <- int(binary.BigEndian.Uint16(f.payload))
			})
			conn := dial(t, url, Options{MaxMessage: 1000})
			var pe *ProtocolError
			if err := ended(t, conn); !errors.As(err, &pe) || pe.Code != c.code {
				t.Errorf("ended with %v", err)
			}
			if code := <-sent; code != c.code {
				t.Errorf("sent close %d, want %d", code, c.code)
			}
		})
	}
}

func TestHandshakeRefusals(t *testing.T) {
	for name, up := range map[string]upgrade{
		"wrong accept": {accept: func(string) string { return "AAAA" }},
		"extension":    {extraHeads: "Sec-WebSocket-Extensions: permessage-deflate\r\n"},
		"subprotocol":  {extraHeads: "Sec-WebSocket-Protocol: chat\r\n"},
	} {
		url := serve(t, up, func(p *peer) {})
		_, err := Dial(context.Background(), url, Options{})
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "secret-ticket") {
			t.Errorf("%s: the error holds the ticket: %v", name, err)
		}
	}
	if _, err := Dial(context.Background(), "https://example.com/?ticket=secret-ticket", Options{}); err == nil || strings.Contains(err.Error(), "secret-ticket") {
		t.Errorf("https URL: %v", err)
	}
	// A refused connection does not quote the query either.
	if _, err := Dial(context.Background(), "ws://127.0.0.1:1/?ticket=secret-ticket", Options{}); err == nil || strings.Contains(err.Error(), "secret-ticket") {
		t.Errorf("refused: %v", err)
	}
}

// A server that never reads: the queue fills, the connection ends, and no
// goroutine is left behind (design §5.2).
func TestQueueFullEndsTheConnection(t *testing.T) {
	release := make(chan struct{})
	url := serve(t, upgrade{}, func(p *peer) { <-release })
	before := runtime.NumGoroutine()
	c := dial(t, url, Options{QueueSize: 4, WriteTimeout: 200 * time.Millisecond})
	big := make([]byte, 1<<20)
	var err error
	for range 200 {
		if err = c.Send(big); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrQueueFull) && !errors.Is(c.Err(), ErrQueueFull) {
		ended(t, c)
	}
	ended(t, c)
	close(release)
	time.Sleep(300 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Errorf("goroutines %d → %d", before, after)
	}
}

// RFC 6455 §5.5.1: nothing may follow this side's Close.
func TestNoSendAfterClose(t *testing.T) {
	release := make(chan struct{})
	url := serve(t, upgrade{}, func(p *peer) {
		p.readUntil(opClose)
		<-release
	})
	c := dial(t, url, Options{CloseWait: time.Second})
	go c.Close()
	time.Sleep(100 * time.Millisecond)
	if err := c.Send([]byte("x")); !errors.Is(err, ErrClosing) {
		t.Errorf("Send after Close: %v", err)
	}
	close(release)
}

// The connection is TLS 1.3 only (design §5.1): a server that speaks at most
// TLS 1.2 is refused, even when the caller's configuration would allow it.
func TestTLSVersion(t *testing.T) {
	for _, c := range []struct {
		name   string
		max    uint16
		wantOK bool
	}{{"1.2", tls.VersionTLS12, false}, {"1.3", tls.VersionTLS13, true}} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p, err := wstest.Upgrade(w, r)
				if err != nil {
					return
				}
				defer p.Close()
				p.Serve(func(string) {})
			}))
			srv.TLS = &tls.Config{MaxVersion: c.max}
			srv.StartTLS()
			t.Cleanup(srv.Close)
			pool := x509.NewCertPool()
			pool.AddCert(srv.Certificate())
			base := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS10}
			url := "wss" + strings.TrimPrefix(srv.URL, "https") + "/link/?ticket=t"
			conn, err := Dial(context.Background(), url, Options{TLS: base})
			if c.wantOK {
				if err != nil {
					t.Fatalf("Dial: %v", err)
				}
				conn.end(ErrClosed)
				return
			}
			if err == nil {
				conn.end(ErrClosed)
				t.Fatal("a TLS 1.2 server was accepted")
			}
			if !strings.Contains(err.Error(), "TLS with") {
				t.Errorf("error %v, want a TLS failure", err)
			}
		})
	}
}
