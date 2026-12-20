package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/ratewin"
)

const token = "xoxb-test-0000000000-abcdefghij"

type fake struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
	handler  func(w http.ResponseWriter, r *http.Request, n int)
}

func newFake(t *testing.T, h func(w http.ResponseWriter, r *http.Request, n int)) (*fake, *httptest.Server) {
	f := &fake{handler: h}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		n := len(f.requests)
		f.requests = append(f.requests, r)
		f.bodies = append(f.bodies, string(b))
		f.mu.Unlock()
		f.handler(w, r, n)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

type sleeps struct {
	mu  sync.Mutex
	got []time.Duration
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, d)
	return nil
}

func ok(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, body)
}

var post = Method{Name: "chat.postMessage", AsJSON: true}
var history = Method{Name: "conversations.history"}

func TestFormAndJSONAndHeaders(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("X-Oauth-Scopes", "chat:write, channels:history,groups:history")
		ok(w, `{"ok":true,"ts":"1.000001"}`)
	})
	c := New(token, Options{BaseURL: srv.URL})
	resp, err := c.Call(context.Background(), history, Args{"channel": "C1", "limit": 20, "inclusive": true, "absent": nil})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(resp.Scopes, ",") != "channels:history,chat:write,groups:history" {
		t.Errorf("scopes = %v", resp.Scopes)
	}
	r := f.requests[0]
	if r.URL.Path != "/conversations.history" || r.Method != http.MethodPost {
		t.Errorf("request %s %s", r.Method, r.URL.Path)
	}
	if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Content-Type") != formContentType {
		t.Errorf("headers %v", r.Header)
	}
	form, _ := url.ParseQuery(f.bodies[0])
	if form.Get("channel") != "C1" || form.Get("limit") != "20" || form.Get("inclusive") != "true" || form.Has("absent") {
		t.Errorf("form %v", form)
	}

	if _, err := c.Call(context.Background(), post, Args{"channel": "C1", "text": "hi", "blocks": json.RawMessage(`[{"type":"divider"}]`), "thread_ts": nil}); err != nil {
		t.Fatal(err)
	}
	if f.requests[1].Header.Get("Content-Type") != jsonContentType {
		t.Errorf("JSON content type %q", f.requests[1].Header.Get("Content-Type"))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.bodies[1]), &body); err != nil {
		t.Fatal(err)
	}
	if body["text"] != "hi" || body["blocks"] == nil {
		t.Errorf("JSON body %v", body)
	}
	if _, has := body["thread_ts"]; has {
		t.Error("a nil argument was sent")
	}
}

func TestErrorKinds(t *testing.T) {
	for _, c := range []struct {
		slack, kind, needed string
	}{
		{"invalid_auth", KindAuth, ""},
		{"not_authed", KindAuth, ""},
		{"account_inactive", KindAuth, ""},
		{"token_revoked", KindAuth, ""},
		{"token_expired", KindAuth, ""},
		{"not_allowed_token_type", KindAuth, ""},
		{"missing_scope", KindMissingScope, "chat:write"},
		{"channel_not_found", KindNotInChannel, ""},
		{"not_in_channel", KindNotInChannel, ""},
		{"ratelimited", KindRateLimited, ""},
		{"invalid_action_token", KindInvalidActionToken, ""},
		{"cant_update_message", KindSlackError, ""},
		{"<script>", KindSlackError, ""},
	} {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
			b, _ := json.Marshal(map[string]any{"ok": false, "error": c.slack, "needed": c.needed})
			ok(w, string(b))
		})
		_, err := New(token, Options{BaseURL: srv.URL}).Call(context.Background(), history, nil)
		var se *Error
		if !errors.As(err, &se) || se.Kind != c.kind {
			t.Errorf("%s: %v, want %s", c.slack, err, c.kind)
			continue
		}
		if se.Needed != c.needed {
			t.Errorf("%s: needed %q", c.slack, se.Needed)
		}
		if c.slack == "<script>" && (se.Slack != "unknown" || strings.Contains(err.Error(), "<script>")) {
			t.Errorf("an error name that is not a name was passed on: %v", err)
		}
		if c.kind == KindSlackError && c.slack != "<script>" && se.Slack != c.slack {
			t.Errorf("Slack's name was not kept: %q", se.Slack)
		}
	}
}

func TestBadResponses(t *testing.T) {
	for name, h := range map[string]func(w http.ResponseWriter){
		"not JSON":  func(w http.ResponseWriter) { w.WriteHeader(502); io.WriteString(w, "<html>bad gateway</html>") },
		"no ok":     func(w http.ResponseWriter) { ok(w, `{"error":"x"}`) },
		"too large": func(w http.ResponseWriter) { ok(w, `{"ok":true,"x":"`+strings.Repeat("a", MaxBody)+`"}`) },
		"a redirect": func(w http.ResponseWriter) {
			w.Header().Set("Location", "https://example.invalid/")
			w.WriteHeader(302)
		},
		"wrong shape": func(w http.ResponseWriter) { ok(w, `[1,2]`) },
	} {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { h(w) })
		_, err := New(token, Options{BaseURL: srv.URL}).Call(context.Background(), history, nil)
		var se *Error
		if !errors.As(err, &se) || se.Kind != KindBadResponse {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRateLimitWaitsAndCounts(t *testing.T) {
	t.Run("retries then succeeds", func(t *testing.T) {
		f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
			if n < 2 {
				w.Header().Set("Retry-After", "5")
				w.WriteHeader(429)
				return
			}
			ok(w, `{"ok":true}`)
		})
		var s sleeps
		if _, err := New(token, Options{BaseURL: srv.URL, Sleep: s.sleep}).Call(context.Background(), history, nil); err != nil {
			t.Fatal(err)
		}
		if len(f.requests) != 3 || len(s.got) != 2 || s.got[0] != 5*time.Second {
			t.Fatalf("requests %d, sleeps %v", len(f.requests), s.got)
		}
	})
	t.Run("at most three retries", func(t *testing.T) {
		f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		})
		var s sleeps
		_, err := New(token, Options{BaseURL: srv.URL, Sleep: s.sleep}).Call(context.Background(), history, nil)
		var se *Error
		if !errors.As(err, &se) || se.Kind != KindRateLimited || se.RetryAfter != 1 {
			t.Fatalf("err %v", err)
		}
		if len(f.requests) != 1+MaxRetries || len(s.got) != MaxRetries {
			t.Fatalf("requests %d, sleeps %v", len(f.requests), s.got)
		}
	})
	t.Run("at most 60 seconds of waiting", func(t *testing.T) {
		f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Retry-After", "40")
			w.WriteHeader(429)
		})
		var s sleeps
		_, err := New(token, Options{BaseURL: srv.URL, Sleep: s.sleep}).Call(context.Background(), history, nil)
		var se *Error
		if !errors.As(err, &se) || se.RetryAfter != 40 {
			t.Fatalf("err %v", err)
		}
		if len(f.requests) != 2 || len(s.got) != 1 {
			t.Fatalf("requests %d, sleeps %v", len(f.requests), s.got)
		}
	})
	t.Run("missing Retry-After counts as 30 seconds", func(t *testing.T) {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
			if n == 0 {
				w.WriteHeader(429)
				return
			}
			ok(w, `{"ok":true}`)
		})
		var s sleeps
		if _, err := New(token, Options{BaseURL: srv.URL, Sleep: s.sleep}).Call(context.Background(), history, nil); err != nil {
			t.Fatal(err)
		}
		if len(s.got) != 1 || s.got[0] != DefaultRetry {
			t.Fatalf("sleeps %v", s.got)
		}
	})
	t.Run("ok:false ratelimited is not retried", func(t *testing.T) {
		f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { ok(w, `{"ok":false,"error":"ratelimited"}`) })
		var s sleeps
		New(token, Options{BaseURL: srv.URL, Sleep: s.sleep}).Call(context.Background(), history, nil)
		if len(f.requests) != 1 {
			t.Fatalf("requests %d", len(f.requests))
		}
	})
	t.Run("the wait ends with the call", func(t *testing.T) {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(429)
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		start := time.Now()
		_, err := New(token, Options{BaseURL: srv.URL}).Call(ctx, history, nil)
		if err == nil || time.Since(start) > 5*time.Second {
			t.Fatalf("err %v after %v", err, time.Since(start))
		}
	})
}

// A 429 whose wait would pass the deadline is not waited for (design §2.2),
// and the error says so; one that fits is waited for.
func TestRateLimitPastTheDeadline(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 0 {
			w.Header().Set("Retry-After", "20")
			w.WriteHeader(429)
			return
		}
		ok(w, `{"ok":true}`)
	})
	var s sleeps
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := New(token, Options{BaseURL: srv.URL, Sleep: s.sleep}).Call(ctx, history, nil)
	var se *Error
	if !errors.As(err, &se) || se.Kind != KindRateLimited || !se.Deadline || se.RetryAfter != 20 {
		t.Fatalf("err %v (%+v)", err, se)
	}
	if len(s.got) != 0 || len(f.requests) != 1 {
		t.Fatalf("slept %v, %d requests", s.got, len(f.requests))
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Minute)
	defer cancel2()
	if _, err := New(token, Options{BaseURL: srv.URL, Sleep: s.sleep}).Call(ctx2, history, nil); err != nil || len(s.got) != 0 {
		// the fake answers ok from the second request on
		t.Fatalf("err %v slept %v", err, s.got)
	}
}

// The gate is waited on before every request, retries included, and its
// refusals become errors without a request.
func TestGate(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 0 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		ok(w, `{"ok":true}`)
	})
	var gated []string
	gate := func(ctx context.Context, method string) error { gated = append(gated, method); return nil }
	var s sleeps
	if _, err := New(token, Options{BaseURL: srv.URL, Sleep: s.sleep, Gate: gate}).Call(context.Background(), history, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Join(gated, ",") != "conversations.history,conversations.history" || len(f.requests) != 2 {
		t.Fatalf("gated %v, %d requests", gated, len(f.requests))
	}
	for _, c := range []struct {
		gateErr  error
		kind     string
		deadline bool
	}{
		{ratewin.ErrDeadline, KindRateLimited, true},
		{context.Canceled, KindUnreachable, false},
	} {
		n := len(f.requests)
		_, err := New(token, Options{BaseURL: srv.URL, Gate: func(context.Context, string) error { return c.gateErr }}).Call(context.Background(), history, nil)
		var se *Error
		if !errors.As(err, &se) || se.Kind != c.kind || se.Deadline != c.deadline {
			t.Errorf("gate %v: err %v", c.gateErr, err)
		}
		if len(f.requests) != n {
			t.Errorf("gate %v: a request was made", c.gateErr)
		}
	}
}

func TestTransportErrorHidesTheQuery(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "wss://wss-primary.slack.com/link/?ticket=SECRET&app_id=A1", Err: errors.New("dial tcp: lookup failed")}
	if got := transportError(err); strings.Contains(got, "SECRET") || strings.Contains(got, "ticket") {
		t.Fatalf("transportError = %q", got)
	}
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {})
	srv.Close()
	_, cerr := New(token, Options{BaseURL: srv.URL}).Call(context.Background(), history, Args{"q": "x"})
	var se *Error
	if !errors.As(cerr, &se) || se.Kind != KindUnreachable || strings.Contains(cerr.Error(), token) {
		t.Fatalf("closed server: %v", cerr)
	}
}

func TestScopesHeaderAbsent(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { ok(w, `{"ok":true}`) })
	resp, err := New(token, Options{BaseURL: srv.URL}).Call(context.Background(), history, nil)
	if err != nil || resp.Scopes != nil {
		t.Fatalf("scopes %v %v", resp, err)
	}
}
