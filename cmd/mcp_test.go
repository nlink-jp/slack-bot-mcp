package cmd

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

// The server's reads, post_message's check of the parent included, go
// through the one window it makes for itself (design §2.2, §8.1).
func TestMCPUsesOneWindow(t *testing.T) {
	answers := map[string]string{
		"/auth.test":             authOK,
		"/conversations.history": `{"ok":true,"messages":[],"response_metadata":{"next_cursor":""}}`,
		"/conversations.replies": `{"ok":true,"messages":[{"ts":"1712345678.000100","text":"parent"}],"response_metadata":{"next_cursor":""}}`,
		"/chat.postMessage":      `{"ok":true,"channel":"C0TEST01","ts":"1712345679.000100"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := answers[r.URL.Path]
		if !ok {
			t.Errorf("called %s", r.URL.Path)
		}
		if r.URL.Path == "/auth.test" {
			w.Header().Set("X-Oauth-Scopes", "chat:write,channels:history")
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var gated []string
	gates := 0
	old := newGate
	newGate = func() func(context.Context, string) error {
		gates++
		return func(_ context.Context, method string) error {
			mu.Lock()
			defer mu.Unlock()
			gated = append(gated, method)
			return nil
		}
	}
	t.Cleanup(func() { newGate = old })

	env := withProfile(t)
	tok, err := config.Resolve(env, config.Request{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := newMCPServer(context.Background(), tok, slackapi.Options{BaseURL: srv.URL}, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	c := tooltest.Open(t, func(testing.TB) *mcptool.Server { return s })
	if r := tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01"}`); r.IsError {
		t.Fatalf("read_channel: %v", r.Content)
	}
	if r := tooltest.Call(t, c, "post_message", `{"channel":"C0TEST01","text":"hi","thread_ts":"1712345678.000100"}`); r.IsError {
		t.Fatalf("post_message: %v", r.Content)
	}
	mu.Lock()
	defer mu.Unlock()
	got := strings.Join(gated, ",")
	if gates != 1 || !strings.Contains(got, "conversations.history") || !strings.Contains(got, "conversations.replies") || !strings.Contains(got, "chat.postMessage") {
		t.Fatalf("%d gates; gated %s", gates, got)
	}
}
