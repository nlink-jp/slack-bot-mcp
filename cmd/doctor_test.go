package cmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

func fakeAuth(t *testing.T, scopes string, body string) slackapi.Options {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth.test" {
			t.Errorf("called %s", r.URL.Path)
		}
		if scopes != "" {
			w.Header().Set("X-Oauth-Scopes", scopes)
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return slackapi.Options{BaseURL: srv.URL}
}

const authOK = `{"ok":true,"team":"Test Team","team_id":"T0TEST01","user":"testbot","user_id":"U0TEST01","bot_id":"B0TEST01"}`

func withProfile(t *testing.T) config.Env {
	env := testEnv(t)
	path := filepath.Join(env.Home, ".config", "slack-bot-mcp", "config.toml")
	if err := config.Write(path, &config.File{DefaultProfile: "dev", Profiles: map[string]config.Profile{"dev": {BotToken: testBot, AppToken: testApp}}}); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestDoctorGood(t *testing.T) {
	env := withProfile(t)
	opts := fakeAuth(t, "chat:write,channels:history,users:read", authOK)
	var out bytes.Buffer
	ok := doctor(context.Background(), env, config.Request{}, opts, &out)
	s := out.String()
	if !ok {
		t.Fatalf("doctor failed:\n%s", s)
	}
	for _, want := range []string{
		"slack-bot-mcp " + Version,
		"bot token from profile dev in",
		"workspace Test Team, bot user testbot (U0TEST01), bot B0TEST01",
		"reactions:write — without it: add_reaction",
		"files:write\n",
		"tools shown: post_message, update_message, delete_message, read_channel, read_thread, get_user, get_usage",
		"cannot recover mentions inside threads",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, testBot) || strings.Contains(s, testApp) || strings.Contains(s, "test-0000") {
		t.Fatalf("doctor printed a token:\n%s", s)
	}
}

func TestDoctorFailures(t *testing.T) {
	env := withProfile(t)
	var out bytes.Buffer
	if doctor(context.Background(), env, config.Request{}, fakeAuth(t, "", `{"ok":false,"error":"invalid_auth"}`), &out) {
		t.Fatal("a refused token passed")
	}
	if !strings.Contains(out.String(), "copy the Bot User OAuth Token again") {
		t.Errorf("no advice:\n%s", out.String())
	}
	out.Reset()
	if doctor(context.Background(), env, config.Request{}, fakeAuth(t, "", authOK), &out) {
		t.Fatal("no permission header passed")
	}
	out.Reset()
	if doctor(context.Background(), testEnv(t), config.Request{}, fakeAuth(t, "", authOK), &out) || !strings.Contains(out.String(), "no token") {
		t.Errorf("no settings file:\n%s", out.String())
	}
	// A settings file others can read fails before anything is sent.
	path := filepath.Join(env.Home, ".config", "slack-bot-mcp", "config.toml")
	os.Chmod(path, 0o644)
	out.Reset()
	if doctor(context.Background(), env, config.Request{}, fakeAuth(t, "", authOK), &out) || !strings.Contains(out.String(), "chmod 600") {
		t.Errorf("mode 644:\n%s", out.String())
	}
}

// mcp checks the token before the handshake: a refused token ends the
// command with a message on standard error and nothing on standard output.
func TestMCPChecksTheTokenFirst(t *testing.T) {
	env := withProfile(t)
	tok, err := config.Resolve(env, config.Request{})
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	pr, pw, _ := os.Pipe()
	defer pr.Close()
	pw.Close()
	err = serveMCP(context.Background(), tok, fakeAuth(t, "", `{"ok":false,"error":"token_revoked"}`), nil, streams{in: pr, out: &out, err: &errb})
	if err == nil || !strings.Contains(err.Error(), "slack-bot-mcp doctor") || !strings.Contains(err.Error(), "profile dev") {
		t.Fatalf("err = %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout got %q", out.String())
	}
	if strings.Contains(err.Error(), testBot) {
		t.Fatal("the error holds the token")
	}
}
