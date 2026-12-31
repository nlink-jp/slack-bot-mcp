// Package core makes Slack Web API calls (design §2.1–§2.3). It is internal
// to slackapi: only slackapi (the methods that read) and slackapi/writer (the
// methods that write) can import it, so the watch, which imports slackapi
// only, cannot reach a writing method at all (architecture §5.1).
package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/ratewin"
)

// DefaultBaseURL is Slack's Web API.
const DefaultBaseURL = "https://slack.com/api/"

// Bounds (design §2.1, §2.2).
const (
	RequestTimeout  = 30 * time.Second
	MaxBody         = 8 << 20
	MaxRetries      = 3
	MaxWait         = 60 * time.Second
	DefaultRetry    = 30 * time.Second
	maxErrorDetail  = 200
	jsonContentType = "application/json; charset=utf-8"
	formContentType = "application/x-www-form-urlencoded"
)

// Method is one Web API method.
type Method struct {
	Name   string
	AsJSON bool // arguments as a JSON body (Block Kit); otherwise a form
	// Writes marks a method whose repetition shows in Slack: a failure that
	// may have come after Slack did it is KindMaybeDone (design §2.3).
	Writes bool
}

// Options are a client's options. The zero value talks to Slack.
type Options struct {
	BaseURL string       // default DefaultBaseURL; only https outside a test
	HTTP    *http.Client // default a client that does not follow redirects
	// Sleep waits d or until ctx ends (tests replace it).
	Sleep func(ctx context.Context, d time.Duration) error
	// Gate, when set, is waited on before every request, retries included
	// (design §2.2). It returns ratewin.ErrDeadline when the wait would pass
	// ctx's deadline.
	Gate func(ctx context.Context, method string) error
}

type client struct {
	base  string
	token string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
	gate  func(context.Context, string) error
}

func newClient(token string, o Options) *client {
	base := o.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	if !strings.HasPrefix(base, "https://") && !testing.Testing() {
		panic("slackapi/core: a base URL other than https outside a test")
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	hc := o.HTTP
	if hc == nil {
		hc = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	sleep := o.Sleep
	if sleep == nil {
		sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return &client{base: base, token: token, http: hc, sleep: sleep, gate: o.Gate}
}

// Client calls methods with one token.
type Client struct{ c *client }

// New returns a client with token.
func New(token string, o Options) *Client { return &Client{newClient(token, o)} }

// Call calls m.
func (c *Client) Call(ctx context.Context, m Method, args Args) (*Response, error) {
	return c.c.call(ctx, m, args)
}

// Args are a method's arguments. In a form, a value is written as its
// string; nil values are left out.
type Args map[string]any

// Response is a successful call.
type Response struct {
	Body   json.RawMessage
	Scopes []string // from X-Oauth-Scopes, sorted; nil when the header is absent
}

// Decode reads the body into v.
func (r *Response) Decode(v any) error {
	if err := json.Unmarshal(r.Body, v); err != nil {
		return &Error{Kind: KindBadResponse, msg: "Slack's answer does not have the expected shape"}
	}
	return nil
}

func (c *client) call(ctx context.Context, m Method, args Args) (*Response, error) {
	body, contentType, err := encode(m, args)
	if err != nil {
		return nil, err
	}
	var waited time.Duration
	for attempt := 0; ; attempt++ {
		if c.gate != nil {
			if err := c.gate(ctx, m.Name); err != nil {
				if errors.Is(err, ratewin.ErrDeadline) {
					return nil, &Error{Kind: KindRateLimited, Deadline: true, msg: "the wait for the rate of calls to Slack would pass the call's deadline"}
				}
				return nil, &Error{Kind: KindUnreachable, msg: "the call was cancelled while waiting for the rate of calls to Slack"}
			}
		}
		resp, retryAfter, err := c.once(ctx, m, body, contentType)
		if err == nil {
			return resp, nil
		}
		var se *Error
		if !errors.As(err, &se) || se.Kind != KindRateLimited || retryAfter == 0 {
			return nil, err
		}
		if attempt >= MaxRetries || waited+retryAfter > MaxWait {
			return nil, err
		}
		if dl, ok := ctx.Deadline(); ok && time.Now().Add(retryAfter).After(dl) {
			// Sleeping would only use up the time left (design §2.2).
			return nil, &Error{Kind: KindRateLimited, Deadline: true, RetryAfter: se.RetryAfter, msg: "Slack is limiting requests, and its wait would pass the call's deadline"}
		}
		if err := c.sleep(ctx, retryAfter); err != nil {
			return nil, &Error{Kind: KindUnreachable, msg: "the call was cancelled while waiting for Slack's rate limit"}
		}
		waited += retryAfter
	}
}

// once makes one request. retryAfter is non-zero only on HTTP 429.
//
// For a method that writes, every failure after a connection was had is
// KindMaybeDone, unless Slack's answer says that it did not do it (design
// §2.3).
func (c *client) once(ctx context.Context, m Method, body []byte, contentType string) (*Response, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+m.Name, bytes.NewReader(body))
	if err != nil {
		return nil, 0, &Error{Kind: KindUnreachable, msg: "cannot make the request"}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", contentType)
	req, sending := watchSending(req)
	resp, err := c.http.Do(req)
	if err != nil {
		if m.Writes && sending.Load() {
			return nil, 0, &Error{Kind: KindMaybeDone, msg: "no answer came back after sending began: " + transportError(err)}
		}
		return nil, 0, &Error{Kind: KindUnreachable, msg: "cannot reach Slack: " + transportError(err)}
	}
	// From here on the request has arrived somewhere.
	unreachable, badResponse := KindUnreachable, KindBadResponse
	if m.Writes {
		unreachable, badResponse = KindMaybeDone, KindMaybeDone
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		io.Copy(io.Discard, io.LimitReader(resp.Body, MaxBody))
		d := retryAfter(resp.Header.Get("Retry-After"))
		return nil, d, &Error{Kind: KindRateLimited, RetryAfter: int(d / time.Second), msg: "Slack is limiting requests"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return nil, 0, &Error{Kind: unreachable, msg: "the answer was cut off: " + transportError(err)}
	}
	if len(data) > MaxBody {
		return nil, 0, &Error{Kind: badResponse, Status: resp.StatusCode, msg: fmt.Sprintf("Slack's answer is larger than %d bytes", MaxBody)}
	}
	var env struct {
		OK      *bool  `json:"ok"`
		Error   string `json:"error"`
		Needed  string `json:"needed"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(data, &env); err != nil || env.OK == nil {
		return nil, 0, &Error{Kind: badResponse, Status: resp.StatusCode, msg: fmt.Sprintf("Slack answered HTTP %d without a Web API result", resp.StatusCode)}
	}
	if !*env.OK {
		se := classify(env.Error, env.Needed)
		if m.Writes && mayBeDone(se, resp.StatusCode) {
			se.Kind, se.Status = KindMaybeDone, resp.StatusCode
			se.msg = fmt.Sprintf("Slack failed while handling the request (%s, HTTP %d)", se.Slack, resp.StatusCode)
		}
		return nil, 0, se
	}
	return &Response{Body: data, Scopes: scopes(resp.Header)}, 0, nil
}

// watchSending returns req with a mark that is set once a connection was had
// for it: no byte of a request leaves before that. The mark may be set for a
// request that then never left, but not the other way round; WroteHeaders
// would not do, since the writing goes on in another goroutine and can come
// after Do has returned a cancellation.
//
// Asking for a connection again clears it. The transport resends a POST only
// when nothing was written on a reused connection or an HTTP/2 peer says it
// did not process it, so the attempt before did not arrive (design §2.3).
// That would not hold for a request with an Idempotency-Key header, or for a
// client that follows redirects; neither is used here.
func watchSending(req *http.Request) (*http.Request, *atomic.Bool) {
	var sending atomic.Bool
	trace := &httptrace.ClientTrace{
		GetConn: func(string) { sending.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { sending.Store(true) },
	}
	return req.WithContext(httptrace.WithClientTrace(req.Context(), trace)), &sending
}

func encode(m Method, args Args) ([]byte, string, error) {
	if m.AsJSON {
		clean := map[string]any{}
		for k, v := range args {
			if v != nil {
				clean[k] = v
			}
		}
		b, err := json.Marshal(clean)
		if err != nil {
			return nil, "", &Error{Kind: KindBadResponse, msg: "cannot write the request"}
		}
		return b, jsonContentType, nil
	}
	form := url.Values{}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch v := args[k].(type) {
		case nil:
		case string:
			form.Set(k, v)
		case int:
			form.Set(k, strconv.Itoa(v))
		case int64:
			form.Set(k, strconv.FormatInt(v, 10))
		case bool:
			form.Set(k, strconv.FormatBool(v))
		case json.RawMessage:
			form.Set(k, string(v))
		default:
			panic(fmt.Sprintf("slackapi/core: argument %s has a type a form cannot hold (%T)", k, v))
		}
	}
	return []byte(form.Encode()), formContentType, nil
}

// retryAfter reads Retry-After in seconds; missing or unreadable is 30 s.
func retryAfter(h string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || n < 0 {
		return DefaultRetry
	}
	if n == 0 {
		n = 1
	}
	return time.Duration(n) * time.Second
}

func scopes(h http.Header) []string {
	v, ok := h["X-Oauth-Scopes"]
	if !ok {
		return nil
	}
	var out []string
	for _, line := range v {
		for _, s := range strings.Split(line, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	if out == nil {
		out = []string{}
	}
	return out
}

// transportError is a transport error without the URL. Go's url.Error quotes
// the whole URL, and a Socket Mode URL carries its connection ticket.
func transportError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "no answer in time"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	s := err.Error()
	if i := strings.Index(s, "?"); i >= 0 {
		s = s[:i]
	}
	if len(s) > maxErrorDetail {
		s = s[:maxErrorDetail]
	}
	return s
}
