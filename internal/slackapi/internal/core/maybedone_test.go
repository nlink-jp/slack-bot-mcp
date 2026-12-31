package core

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var postWrites = Method{Name: "chat.postMessage", AsJSON: true, Writes: true}

// cut closes the connection (HTTP/1.1) or resets the stream (HTTP/2) without
// ending the answer.
func cut() { panic(http.ErrAbortHandler) }

func kindOf(t *testing.T, err error) *Error {
	t.Helper()
	var se *Error
	if !errors.As(err, &se) {
		t.Fatalf("err %v", err)
	}
	return se
}

// startServer starts a test server that logs nothing about cut connections.
func startServer(t *testing.T, h2 bool, h http.HandlerFunc) (*httptest.Server, *http.Client) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = h2
	if h2 {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	hc := srv.Client()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return srv, hc
}

// What happens once Slack has the request: a write may have been done, a
// read keeps its kind (design §2.3). Neither is sent twice.
func TestFailuresAfterSending(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, c := range []struct {
			name, read string
			answer     func(w http.ResponseWriter)
		}{
			{"cut before the answer", KindUnreachable, func(w http.ResponseWriter) { cut() }},
			{"cut in the middle of the answer", KindUnreachable, func(w http.ResponseWriter) {
				w.Header().Set("Content-Length", "100")
				io.WriteString(w, `{"ok":true,`)
				w.(http.Flusher).Flush()
				cut()
			}},
			{"5xx page", KindBadResponse, func(w http.ResponseWriter) { w.WriteHeader(502); io.WriteString(w, "<html>") }},
			{"5xx empty", KindBadResponse, func(w http.ResponseWriter) { w.WriteHeader(503) }},
			{"no ok", KindBadResponse, func(w http.ResponseWriter) { io.WriteString(w, `{}`) }},
			{"too large", KindBadResponse, func(w http.ResponseWriter) {
				io.WriteString(w, `{"ok":true,"x":"`+strings.Repeat("a", MaxBody)+`"}`)
			}},
			{"a redirect", KindBadResponse, func(w http.ResponseWriter) {
				w.Header().Set("Location", "https://example.invalid/")
				w.WriteHeader(302)
			}},
		} {
			for _, m := range []Method{postWrites, history} {
				want := c.read
				if m.Writes {
					want = KindMaybeDone
				}
				var requests atomic.Int32
				srv, hc := startServer(t, h2, func(w http.ResponseWriter, r *http.Request) {
					if h2 != (r.ProtoMajor == 2) {
						t.Errorf("HTTP/%d, want h2 %v", r.ProtoMajor, h2)
					}
					io.Copy(io.Discard, r.Body)
					requests.Add(1)
					c.answer(w)
				})
				_, err := New(token, Options{BaseURL: srv.URL, HTTP: hc}).Call(context.Background(), m, Args{"text": "x"})
				if se := kindOf(t, err); se.Kind != want {
					t.Errorf("%s, %s, h2 %v: %v, want %s", c.name, m.Name, h2, err, want)
				}
				if n := requests.Load(); n != 1 {
					t.Errorf("%s, %s, h2 %v: %d requests", c.name, m.Name, h2, n)
				}
			}
		}
	}
}

// A call given up while Slack handles the request: by its deadline, and by a
// cancellation.
func TestGivingUpAfterSending(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, byDeadline := range []bool{false, true} {
			for _, m := range []Method{postWrites, history} {
				arrived := make(chan struct{})
				release := make(chan struct{})
				srv, hc := startServer(t, h2, func(w http.ResponseWriter, r *http.Request) {
					io.Copy(io.Discard, r.Body)
					close(arrived)
					<-release
				})
				ctx, cancel := context.WithCancel(context.Background())
				if byDeadline {
					cancel()
					ctx, cancel = context.WithTimeout(context.Background(), 500*time.Millisecond)
				} else {
					go func() { <-arrived; cancel() }()
				}
				_, err := New(token, Options{BaseURL: srv.URL, HTTP: hc}).Call(ctx, m, Args{"text": "x"})
				cancel()
				close(release)
				want := KindUnreachable
				if m.Writes {
					want = KindMaybeDone
				}
				if se := kindOf(t, err); se.Kind != want {
					t.Errorf("%s, h2 %v, deadline %v: %v, want %s", m.Name, h2, byDeadline, err, want)
				}
			}
		}
	}
}

// Nothing was sent: a write is unreachable, as before.
func TestFailuresBeforeSending(t *testing.T) {
	call := func(o Options, ctx context.Context) *Error {
		t.Helper()
		_, err := New(token, o).Call(ctx, postWrites, Args{"text": "x"})
		return kindOf(t, err)
	}
	t.Run("connection refused", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		if se := call(Options{BaseURL: srv.URL}, context.Background()); se.Kind != KindUnreachable {
			t.Errorf("%v", se)
		}
	})
	t.Run("cut during the TLS handshake", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
		if se := call(Options{BaseURL: "https://" + l.Addr().String()}, context.Background()); se.Kind != KindUnreachable {
			t.Errorf("%v", se)
		}
	})
	t.Run("no connection before the deadline", func(t *testing.T) {
		hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if se := call(Options{BaseURL: "http://127.0.0.1", HTTP: hc}, ctx); se.Kind != KindUnreachable {
			t.Errorf("%v", se)
		}
	})
	t.Run("cancelled while waiting after a 429", func(t *testing.T) {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		})
		sleep := func(context.Context, time.Duration) error { return context.Canceled }
		if se := call(Options{BaseURL: srv.URL, Sleep: sleep}, context.Background()); se.Kind != KindUnreachable {
			t.Errorf("%v", se)
		}
	})
}

// deadConn refuses every write, without writing anything, once dead is set.
type deadConn struct {
	net.Conn
	dead *atomic.Bool
}

func (c deadConn) Write(b []byte) (int, error) {
	if c.dead.Load() {
		return 0, errors.New("broken pipe")
	}
	return c.Conn.Write(b)
}

// A kept connection that takes no byte makes the transport connect again.
// When that is refused, nothing was sent; when it works and the answer is cut,
// the write may have been done.
func TestReusedConnection(t *testing.T) {
	for _, refused := range []bool{true, false} {
		var dead atomic.Bool
		var requests, dials atomic.Int32
		srv, _ := startServer(t, false, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			if requests.Add(1) > 1 {
				cut()
			}
			io.WriteString(w, `{"ok":true}`)
		})
		var d net.Dialer
		hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if dials.Add(1) > 1 {
				if refused {
					return nil, errors.New("connection refused")
				}
				return d.DialContext(ctx, network, addr)
			}
			c, err := d.DialContext(ctx, network, addr)
			return deadConn{c, &dead}, err
		}}}
		c := New(token, Options{BaseURL: srv.URL, HTTP: hc})
		if _, err := c.Call(context.Background(), postWrites, Args{"text": "1"}); err != nil {
			t.Fatal(err)
		}
		dead.Store(true)
		_, err := c.Call(context.Background(), postWrites, Args{"text": "2"})
		want, wantRequests := KindMaybeDone, int32(2)
		if refused {
			want, wantRequests = KindUnreachable, 1
		}
		if se := kindOf(t, err); se.Kind != want {
			t.Errorf("refused %v: %v, want %s", refused, err, want)
		}
		if dials.Load() != 2 || requests.Load() != wantRequests {
			t.Errorf("refused %v: %d dials, %d requests", refused, dials.Load(), requests.Load())
		}
	}
}

// Slack's own names for a failure (design §2.3, from Slack's error tables).
func TestSlackNamesThatLeaveItOpen(t *testing.T) {
	for _, c := range []struct {
		body   string
		status int
		write  string
		read   string
		slack  string
	}{
		{`{"ok":false,"error":"internal_error"}`, 200, KindMaybeDone, KindSlackError, "internal_error"},
		{`{"ok":false,"error":"fatal_error"}`, 200, KindMaybeDone, KindSlackError, "fatal_error"},
		{`{"ok":false,"error":"service_unavailable"}`, 503, KindMaybeDone, KindSlackError, "service_unavailable"},
		{`{"ok":false,"error":"file_update_failed"}`, 200, KindMaybeDone, KindSlackError, "file_update_failed"},
		{`{"ok":false}`, 200, KindMaybeDone, KindSlackError, "unknown"},
		{`{"ok":false,"error":"something_new"}`, 500, KindMaybeDone, KindSlackError, "something_new"},
		{`{"ok":false,"error":"request_timeout"}`, 200, KindSlackError, KindSlackError, "request_timeout"},
		{`{"ok":false,"error":"cant_update_message"}`, 200, KindSlackError, KindSlackError, "cant_update_message"},
		{`{"ok":false,"error":"channel_not_found"}`, 200, KindNotInChannel, KindNotInChannel, "channel_not_found"},
		{`{"ok":false,"error":"invalid_auth"}`, 500, KindAuth, KindAuth, "invalid_auth"},
		{`{"ok":false,"error":"ratelimited"}`, 200, KindRateLimited, KindRateLimited, "ratelimited"},
	} {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		})
		for _, m := range []Method{postWrites, history} {
			want := c.read
			if m.Writes {
				want = c.write
			}
			_, err := New(token, Options{BaseURL: srv.URL}).Call(context.Background(), m, nil)
			if se := kindOf(t, err); se.Kind != want || se.Slack != c.slack {
				t.Errorf("%s HTTP %d, %s: %v (%s), want %s", c.body, c.status, m.Name, err, se.Slack, want)
			}
		}
	}
}

// A 429 is not done, for a write too.
func TestRateLimitedWrite(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(429)
	})
	var s sleeps
	_, err := New(token, Options{BaseURL: srv.URL, Sleep: s.sleep}).Call(context.Background(), postWrites, nil)
	if se := kindOf(t, err); se.Kind != KindRateLimited || len(f.requests) != 1+MaxRetries {
		t.Errorf("%v after %d requests", err, len(f.requests))
	}
}
