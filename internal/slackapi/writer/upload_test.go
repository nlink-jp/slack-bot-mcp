package writer

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

func TestUploadURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://files.slack.com/upload/v1/abc":      true,
		"http://files.slack.com/upload/v1/abc":       false,
		"https://files.slack.com.evil/upload":        false,
		"https://evil.example/upload":                false,
		"https://user@files.slack.com/upload/v1/abc": false,
		"https://slack.com/upload":                   false,
	} {
		u, _ := url.Parse(raw)
		if UploadURL(u) != ok {
			t.Errorf("%s: %v", raw, !ok)
		}
	}
}

// The body goes with no token; a redirect is not followed; errors do not
// quote the URL (design §3.4).
func TestUpload(t *testing.T) {
	var got []byte
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok/secret-upload-id":
			auth = r.Header.Get("Authorization")
			got, _ = io.ReadAll(r.Body)
		case "/redirect/secret-upload-id":
			http.Redirect(w, r, "/ok/secret-upload-id", http.StatusFound)
		default:
			http.Error(w, "no", http.StatusForbidden)
		}
	}))
	defer srv.Close()
	w := New("xoxb-test-token-0000", slackapi.Options{BaseURL: srv.URL + "/"})
	anyURL := func(*url.URL) bool { return true }
	if err := w.Upload(context.Background(), srv.URL+"/ok/secret-upload-id", []byte("body"), anyURL); err != nil {
		t.Fatal(err)
	}
	if string(got) != "body" || auth != "" {
		t.Errorf("body %q auth %q", got, auth)
	}
	got = nil
	err := w.Upload(context.Background(), srv.URL+"/redirect/secret-upload-id", []byte("body"), anyURL)
	if err == nil || got != nil {
		t.Errorf("a redirect was followed: %v %q", err, got)
	}
	if err := w.Upload(context.Background(), srv.URL+"/other/secret-upload-id", []byte("x"), anyURL); err == nil || strings.Contains(err.Error(), "secret-upload-id") {
		t.Errorf("err %v", err)
	}
	if err := w.Upload(context.Background(), srv.URL+"/ok/secret-upload-id", []byte("x"), nil); err != ErrUploadURL {
		t.Errorf("a test server's http URL passed the default check: %v", err)
	}
	if err := w.Upload(context.Background(), "http://127.0.0.1:1/secret-upload-id", []byte("x"), anyURL); err == nil || strings.Contains(err.Error(), "secret-upload-id") {
		t.Errorf("unreachable: %v", err)
	}
}
