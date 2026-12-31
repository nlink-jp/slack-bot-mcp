package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/mcp/client"
	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/slack-bot-mcp/internal/manifest"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/writer"
	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

const token = "xoxb-test-0000000000-abcdefghij"

// fakeSlack answers Web API methods from handlers by method name and records
// each call's arguments.
type fakeSlack struct {
	mu      sync.Mutex
	calls   []call
	answers map[string]func(args map[string]any) string
	// cut: a method whose answer never comes; the connection is closed once
	// the request was received.
	cut map[string]bool
	// status maps an answer to the HTTP status it is sent with (429 with
	// Retry-After 1).
	status map[string]int
}

type call struct {
	method string
	args   map[string]any
}

func (f *fakeSlack) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/")
		body, _ := io.ReadAll(r.Body)
		args := map[string]any{}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			json.Unmarshal(body, &args)
		} else {
			form, _ := url.ParseQuery(string(body))
			for k := range form {
				args[k] = form.Get(k)
			}
		}
		f.mu.Lock()
		f.calls = append(f.calls, call{method, args})
		h := f.answers[method]
		cut := f.cut[method]
		f.mu.Unlock()
		if cut {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		if h == nil {
			io.WriteString(w, `{"ok":false,"error":"unknown_method"}`)
			return
		}
		body = []byte(h(args))
		f.mu.Lock()
		code, ok := f.status[string(body)]
		f.mu.Unlock()
		if ok {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(code)
			io.WriteString(w, `{"ok":false,"error":"ratelimited"}`)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeSlack) last(t *testing.T, method string) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].method == method {
			return f.calls[i].args
		}
	}
	t.Fatalf("%s was not called", method)
	return nil
}

func (f *fakeSlack) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

func open(t *testing.T, f *fakeSlack, scopes []string) *client.Client {
	return openWith(t, f, scopes, nil)
}

// openWith opens a server whose Slack set may change before it starts. Rate
// limits are not waited for.
func openWith(t *testing.T, f *fakeSlack, scopes []string, set func(*Slack)) *client.Client {
	srv := f.serve(t)
	opts := slackapi.Options{BaseURL: srv.URL, Sleep: func(context.Context, time.Duration) error { return nil }}
	return tooltest.Open(t, func(t testing.TB) *mcptool.Server {
		s, err := mcptool.New(mcptool.Info{Name: "slack-bot-mcp", Version: "test", Instructions: Instructions}, mcptool.Options{})
		if err != nil {
			t.Fatal(err)
		}
		sl := Slack{Read: slackapi.NewReader(token, opts), Write: writer.New(token, opts)}
		if set != nil {
			set(&sl)
		}
		if err := Register(s, sl, scopes); err != nil {
			t.Fatal(err)
		}
		return s
	})
}

var all = manifest.BotScopes()

func result(t *testing.T, r *client.ToolResult, v any) {
	t.Helper()
	if r.IsError {
		t.Fatalf("tool error: %s", r.Content[0])
	}
	var b struct{ Text string }
	if err := json.Unmarshal(r.Content[0], &b); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(b.Text), v); err != nil {
		t.Fatalf("result %q: %v", b.Text, err)
	}
}

func toolError(t *testing.T, r *client.ToolResult, code string) *mcptool.Error {
	t.Helper()
	e, ok := tooltest.ToolError(r)
	if !ok || e.Code != code {
		t.Fatalf("want error %s, got %s", code, r.Content)
	}
	return e
}

func TestToolsByPermission(t *testing.T) {
	for _, c := range []struct {
		scopes []string
		want   []string
	}{
		{all, []string{"post_message", "update_message", "delete_message", "add_reaction", "read_channel", "read_thread", "search_joined", "search_slack", "list_channels", "get_user", "list_members", "upload_file", "get_usage"}},
		{[]string{"search:read.public"}, []string{"search_slack", "get_usage"}},
		{nil, []string{"get_usage"}},
		{[]string{"chat:write"}, []string{"post_message", "update_message", "delete_message", "get_usage"}},
		{[]string{"im:history"}, []string{"read_channel", "read_thread", "get_usage"}},
		{[]string{"groups:read", "users:read"}, []string{"list_channels", "get_user", "list_members", "get_usage"}},
		{[]string{"users:read"}, []string{"get_user", "get_usage"}},
		{[]string{"reactions:write", "files:write"}, []string{"add_reaction", "upload_file", "get_usage"}},
		{[]string{"channels:history", "channels:read"}, []string{"read_channel", "read_thread", "search_joined", "list_channels", "get_usage"}},
	} {
		if got := Names(c.scopes); !slices.Equal(got, c.want) {
			t.Errorf("%v: %v, want %v", c.scopes, got, c.want)
		}
	}
	// The server shows the same list.
	c := open(t, &fakeSlack{}, []string{"chat:write"})
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "delete_message,get_usage,post_message,update_message" {
		t.Errorf("listed %v", names)
	}
}

func TestProbesAndContract(t *testing.T) {
	newServer := func(t testing.TB) *mcptool.Server {
		s, _ := mcptool.New(mcptool.Info{Name: "slack-bot-mcp", Version: "test"}, mcptool.Options{})
		if err := Register(s, Slack{}, all); err != nil {
			t.Fatal(err)
		}
		tooltest.SchemaContract(t, s, tooltest.Contract{})
		return s
	}
	tooltest.ProbeMatrix(t, newServer)
}

func TestPostMessage(t *testing.T) {
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"chat.postMessage": func(a map[string]any) string {
			return fmt.Sprintf(`{"ok":true,"channel":%q,"ts":"1712345678.000200","message":{"thread_ts":"1712345678.000100"}}`, a["channel"])
		},
		"conversations.replies": func(map[string]any) string { return `{"ok":true,"messages":[{"ts":"1712345678.000100"}]}` },
	}}
	c := open(t, f, all)
	var out postResult
	result(t, tooltest.Call(t, c, "post_message", `{"channel":"C0TEST01","text":"hello","thread_ts":"1712345678.000100","blocks":[{"type":"divider"}]}`), &out)
	if out.Channel != "C0TEST01" || out.TS != "1712345678.000200" || out.ThreadTS != "1712345678.000100" || out.InThread != nil {
		t.Errorf("result %+v", out)
	}
	if a := f.last(t, "conversations.replies"); a["ts"] != "1712345678.000100" || a["limit"] != "1" {
		t.Errorf("checked the thread with %v", a)
	}
	a := f.last(t, "chat.postMessage")
	if a["text"] != "hello" || a["thread_ts"] != "1712345678.000100" {
		t.Errorf("sent %v", a)
	}
	if blocks, ok := a["blocks"].([]any); !ok || len(blocks) != 1 {
		t.Errorf("blocks sent as %T %v", a["blocks"], a["blocks"])
	}

	for _, bad := range []struct{ args, argument string }{
		{`{"channel":"general","text":"x"}`, "channel"},
		{`{"channel":"C0TEST01","text":""}`, "text"},
		{`{"channel":"C0TEST01","text":"` + strings.Repeat("あ", MaxPostText+1) + `"}`, "text"},
		{`{"channel":"C0TEST01","text":"x","thread_ts":"yesterday"}`, "thread_ts"},
		{`{"channel":"C0TEST01","text":"x","blocks":[` + strings.Repeat(`{},`, MaxBlocks) + `{}]}`, "blocks"},
		{`{"channel":"C0TEST01","text":"x","unknown":1}`, "unknown"},
	} {
		e := toolError(t, tooltest.Call(t, c, "post_message", bad.args), toolerr.CodeInvalidArguments)
		if e.Details["argument"] != bad.argument {
			t.Errorf("%s: argument %v", bad.args[:40], e.Details["argument"])
		}
	}
	toolError(t, tooltest.Call(t, c, "post_message", `{"text":"x"}`), toolerr.CodeMissingArgument)
}

func TestSlackErrorsBecomeCodes(t *testing.T) {
	answer := ""
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"chat.update": func(map[string]any) string { return answer },
	}}
	c := open(t, f, all)
	args := `{"channel":"C0TEST01","ts":"1712345678.000100","text":"x"}`
	for _, tc := range []struct {
		answer, code string
		check        func(*mcptool.Error) bool
	}{
		{`{"ok":false,"error":"channel_not_found"}`, toolerr.CodeNotInChannel, nil},
		{`{"ok":false,"error":"missing_scope","needed":"chat:write"}`, toolerr.CodeMissingScope, func(e *mcptool.Error) bool { return e.Details["needed"] == "chat:write" }},
		{`{"ok":false,"error":"invalid_auth"}`, toolerr.CodeAuth, nil},
		{`{"ok":false,"error":"cant_update_message"}`, toolerr.CodeSlackError, func(e *mcptool.Error) bool { return e.Details["slack_error"] == "cant_update_message" }},
		{`{"ok":false,"error":"ratelimited"}`, toolerr.CodeRateLimited, func(e *mcptool.Error) bool { return e.Retryable }},
		{`<html>`, toolerr.CodeMaybeDone, func(e *mcptool.Error) bool { return !e.Retryable }},
		{`{"ok":true}`, toolerr.CodeMaybeDone, func(e *mcptool.Error) bool { return !e.Retryable }}, // no channel and ts
		{`{"ok":false,"error":"internal_error"}`, toolerr.CodeMaybeDone, func(e *mcptool.Error) bool {
			return !e.Retryable && e.Details["slack_error"] == "internal_error"
		}},
	} {
		answer = tc.answer
		e := toolError(t, tooltest.Call(t, c, "update_message", args), tc.code)
		if tc.check != nil && !tc.check(e) {
			t.Errorf("%s: %+v", tc.answer, e)
		}
	}
}

func TestAddReaction(t *testing.T) {
	answer := `{"ok":true}`
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"reactions.add": func(map[string]any) string { return answer },
	}}
	c := open(t, f, all)
	var out map[string]bool
	result(t, tooltest.Call(t, c, "add_reaction", `{"channel":"C0TEST01","ts":"1712345678.000100","name":":thumbsup::skin-tone-3:"}`), &out)
	if !out["added"] {
		t.Errorf("result %v", out)
	}
	if a := f.last(t, "reactions.add"); a["name"] != "thumbsup::skin-tone-3" || a["timestamp"] != "1712345678.000100" {
		t.Errorf("sent %v", a)
	}
	answer = `{"ok":false,"error":"already_reacted"}`
	out = nil
	result(t, tooltest.Call(t, c, "add_reaction", `{"channel":"C0TEST01","ts":"1712345678.000100","name":"+1"}`), &out)
	if out["added"] || !out["already"] {
		t.Errorf("already reacted: %v", out)
	}
	toolError(t, tooltest.Call(t, c, "add_reaction", `{"channel":"C0TEST01","ts":"1712345678.000100","name":"Thumbs Up"}`), toolerr.CodeInvalidArguments)
}

func slackMessages(n int, text string) string {
	var b strings.Builder
	b.WriteString(`{"ok":true,"messages":[`)
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"ts":"1712345678.%06d","user":"U0TEST01","text":%q,"files":[{"name":%q}],"reactions":[{"name":"+1","count":2}]}`, i, text, "report.pdf")
	}
	b.WriteString(`],"response_metadata":{"next_cursor":"dXNlcjpVMDYxTkZUVDI="}}`)
	return b.String()
}

func TestReadChannelBoundsAndCursor(t *testing.T) {
	var answer string
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"conversations.history": func(map[string]any) string { return answer },
	}}
	c := open(t, f, all)

	// Tier 1: a long text is cut, and the note says how to read the rest.
	answer = slackMessages(2, strings.Repeat("字", MaxText+10))
	var out messageList
	result(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01","limit":2}`), &out)
	m := out.Messages[0]
	if !m.TextTruncated || m.TextLength != MaxText+10 || len([]rune(m.Text)) != MaxText || out.Note == "" {
		t.Errorf("tier 1: truncated %v length %d note %q", m.TextTruncated, m.TextLength, out.Note)
	}
	if m.Reactions[0].Name != "+1" || m.Files[0].Name != "report.pdf" {
		t.Errorf("message %+v", m)
	}
	if out.NextCursor == "" || out.NextCursor == "dXNlcjpVMDYxTkZUVDI=" {
		t.Fatalf("the cursor was not wrapped: %q", out.NextCursor)
	}

	// The cursor works for the same query only.
	result(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01","limit":5,"cursor":"`+out.NextCursor+`"}`), &out)
	if a := f.last(t, "conversations.history"); a["cursor"] != "dXNlcjpVMDYxTkZUVDI=" || a["limit"] != "5" {
		t.Errorf("sent %v", a)
	}
	e := toolError(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST02","cursor":"`+out.NextCursor+`"}`), toolerr.CodeInvalidArguments)
	if e.Details["argument"] != "cursor" {
		t.Errorf("%+v", e)
	}
	toolError(t, tooltest.Call(t, c, "read_thread", `{"channel":"C0TEST01","thread_ts":"1712345678.000000","cursor":"`+out.NextCursor+`"}`), toolerr.CodeInvalidArguments)
	toolError(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01","cursor":"not-ours"}`), toolerr.CodeInvalidArguments)

	// Tier 2: a long file name is cut and named.
	answer = strings.Replace(slackMessages(1, "x"), "report.pdf", strings.Repeat("f", MaxOther+1), 1)
	result(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01"}`), &out)
	if len(out.Messages[0].Files[0].Name) != MaxOther || !slices.Contains(out.TruncatedFields, "messages.files.name") {
		t.Errorf("tier 2: %d %v", len(out.Messages[0].Files[0].Name), out.TruncatedFields)
	}

	// Tier 3: past 256 KiB, the last messages go and so does next_cursor.
	answer = slackMessages(100, strings.Repeat("y", 3900))
	out = messageList{}
	result(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01","limit":100}`), &out)
	b, _ := json.Marshal(out)
	if out.Omitted == 0 || out.NextCursor != "" || len(b) > MaxResult || len(out.Messages)+out.Omitted != 100 {
		t.Errorf("tier 3: omitted %d, kept %d, size %d, cursor %q", out.Omitted, len(out.Messages), len(b), out.NextCursor)
	}
	if !strings.Contains(out.Note, "lower limit") {
		t.Errorf("note %q", out.Note)
	}

	// No cursor from Slack, none given back.
	answer = `{"ok":true,"messages":[],"response_metadata":{"next_cursor":""}}`
	out = messageList{}
	result(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01"}`), &out)
	if out.NextCursor != "" || out.Messages == nil {
		t.Errorf("empty: %+v", out)
	}
	toolError(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01","limit":101}`), toolerr.CodeInvalidArguments)
	toolError(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01","oldest":"1"}`), toolerr.CodeInvalidArguments)
}

func TestReadThreadOneText(t *testing.T) {
	long := strings.Repeat("あ", ReadChunk) + "tail"
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"conversations.replies": func(a map[string]any) string {
			// Slack may put the parent first; the tool picks message_ts.
			return fmt.Sprintf(`{"ok":true,"messages":[{"ts":"1712345678.000100","text":"parent"},{"ts":"1712345678.000200","text":%q}]}`, long)
		},
	}}
	c := open(t, f, all)
	var out messageText
	result(t, tooltest.Call(t, c, "read_thread", `{"channel":"C0TEST01","thread_ts":"1712345678.000100","message_ts":"1712345678.000200"}`), &out)
	if out.TextLength != ReadChunk+4 || out.NextOffset == nil || *out.NextOffset != ReadChunk || len([]rune(out.Text)) != ReadChunk {
		t.Fatalf("first chunk: %+v", out)
	}
	a := f.last(t, "conversations.replies")
	if a["ts"] != "1712345678.000100" || a["oldest"] != "1712345678.000200" || a["latest"] != "1712345678.000200" || a["inclusive"] != "true" {
		t.Errorf("sent %v", a)
	}
	out = messageText{}
	result(t, tooltest.Call(t, c, "read_thread", fmt.Sprintf(`{"channel":"C0TEST01","thread_ts":"1712345678.000100","message_ts":"1712345678.000200","text_offset":%d}`, ReadChunk)), &out)
	if out.Text != "tail" || out.NextOffset != nil {
		t.Errorf("last chunk: %+v", out)
	}
	toolError(t, tooltest.Call(t, c, "read_thread", `{"channel":"C0TEST01","thread_ts":"1712345678.000100","message_ts":"1712345678.000999"}`), toolerr.CodeInvalidArguments)
	toolError(t, tooltest.Call(t, c, "read_thread", `{"channel":"C0TEST01","thread_ts":"1712345678.000100","text_offset":3}`), toolerr.CodeInvalidArguments)
	toolError(t, tooltest.Call(t, c, "read_thread", `{"channel":"C0TEST01","thread_ts":"1712345678.000100","message_ts":"1712345678.000200","limit":3}`), toolerr.CodeInvalidArguments)
}

func TestListChannelsAndUser(t *testing.T) {
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"users.conversations": func(map[string]any) string {
			return `{"ok":true,"channels":[{"id":"C0TEST01","name":"ops","is_private":false},{"id":"D0TEST01","is_im":true,"user":"U0TEST01"}]}`
		},
		"users.info": func(map[string]any) string {
			return `{"ok":true,"user":{"id":"U0TEST01","name":"pat","real_name":"","is_bot":false,"tz":"Asia/Tokyo","profile":{"display_name":"` + strings.Repeat("n", MaxOther+5) + `","real_name":"Pat"}}}`
		},
	}}
	c := open(t, f, []string{"channels:read", "im:read", "users:read"})
	var list channelList
	result(t, tooltest.Call(t, c, "list_channels", `{}`), &list)
	if len(list.Channels) != 2 || list.Channels[1].User != "U0TEST01" {
		t.Errorf("channels %+v", list)
	}
	if a := f.last(t, "users.conversations"); a["types"] != "public_channel,im" || a["limit"] != "100" {
		t.Errorf("sent %v", a)
	}
	var u user
	result(t, tooltest.Call(t, c, "get_user", `{"user":"U0TEST01"}`), &u)
	if u.RealName != "Pat" || len(u.DisplayName) != MaxOther || !slices.Contains(u.TruncatedFields, "display_name") {
		t.Errorf("user %+v", u)
	}
	toolError(t, tooltest.Call(t, c, "get_user", `{"user":"pat"}`), toolerr.CodeInvalidArguments)
}

func TestUsageHasEveryCode(t *testing.T) {
	c := open(t, &fakeSlack{}, all)
	r := tooltest.Call(t, c, "get_usage", `{}`)
	var b struct{ Text string }
	json.Unmarshal(r.Content[0], &b)
	for _, code := range toolerr.Codes {
		if !strings.Contains(b.Text, "| "+code.Code+" |") {
			t.Errorf("get_usage lacks %s", code.Code)
		}
	}
	for _, name := range Names(all) {
		if !strings.Contains(b.Text, "- "+name+":") {
			t.Errorf("get_usage lacks %s", name)
		}
	}
}

// Slack posts a reply to a thread_ts that names no message into the channel
// (measurement 2026-12-20, output core), so post_message checks the parent
// first (design §3.4).
func TestPostMessageChecksTheThread(t *testing.T) {
	replies := ""
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"conversations.replies": func(map[string]any) string { return replies },
		"chat.postMessage": func(map[string]any) string {
			return `{"ok":true,"channel":"C0TEST01","ts":"1712345678.000200","message":{}}`
		},
	}}
	c := open(t, f, all)
	args := `{"channel":"C0TEST01","text":"x","thread_ts":"1000000000.000001"}`

	replies = `{"ok":false,"error":"thread_not_found"}`
	e := toolError(t, tooltest.Call(t, c, "post_message", args), toolerr.CodeInvalidArguments)
	if e.Details["argument"] != "thread_ts" || !strings.Contains(e.Message, "nothing was posted") {
		t.Errorf("%+v", e)
	}
	replies = `{"ok":false,"error":"channel_not_found"}`
	toolError(t, tooltest.Call(t, c, "post_message", args), toolerr.CodeNotInChannel)
	if n := f.count("chat.postMessage"); n != 0 {
		t.Fatalf("posted %d times after a failed check", n)
	}

	// The check cannot be made: post, and say where it went.
	replies = `{"ok":false,"error":"missing_scope","needed":"groups:history"}`
	var out postResult
	result(t, tooltest.Call(t, c, "post_message", args), &out)
	if out.InThread == nil || *out.InThread || !strings.Contains(out.Note, "to the channel itself") || out.ThreadTS != "" {
		t.Errorf("missing_scope: %+v", out)
	}

	// Without any history permission, no check is tried.
	c = open(t, f, []string{"chat:write"})
	before := f.count("conversations.replies")
	out = postResult{}
	result(t, tooltest.Call(t, c, "post_message", args), &out)
	if f.count("conversations.replies") != before || out.InThread == nil || *out.InThread {
		t.Errorf("no history permission: %+v", out)
	}

	// No thread_ts: no check, no in_thread.
	out = postResult{}
	result(t, tooltest.Call(t, c, "post_message", `{"channel":"C0TEST01","text":"x"}`), &out)
	if out.InThread != nil || out.Note != "" {
		t.Errorf("top level: %+v", out)
	}
}
