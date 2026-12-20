package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/socketmode"
	"github.com/nlink-jp/slack-bot-mcp/internal/wsclient/wstest"
)

func TestWatchUsage(t *testing.T) {
	env := withProfile(t)
	for args, want := range map[string]string{
		"":                                "--format is required",
		"--format jsonl":                  "not available in this version",
		"--format text":                   `--format "text"`,
		"--format los --means Slack":      "not a los means name",
		"--format los --state-dir /tmp/x": "--state-dir is for --format jsonl",
		"--format los extra":              "takes no arguments",
		"--format los":                    "LOS_STATE_DIR is not set",
	} {
		code, _, errOut := run(t, env, "", append([]string{"watch"}, strings.Fields(args)...)...)
		if code == 0 || !strings.Contains(errOut, want) {
			t.Errorf("%q: %d %q", args, code, errOut)
		}
	}
	rel := env
	rel.Getenv = func(k string) string {
		if k == "LOS_STATE_DIR" {
			return "relative/dir"
		}
		return ""
	}
	if code, _, errOut := run(t, rel, "", "watch", "--format", "los"); code == 0 || !strings.Contains(errOut, "not an absolute path") {
		t.Errorf("relative: %d %q", code, errOut)
	}
}

// The IDs are made up.
const (
	wChan  = "G0TESTCHAN"
	wHuman = "U0TESTHUMAN"
	wPost  = "1797742515.905879"
)

// fakeWorkspace is a fake Slack for the whole watch: auth.test, the reads
// and a Socket Mode connection that sends one reply.
func fakeWorkspace(t *testing.T) (slackapi.Options, chan string) {
	acks := make(chan string, 8)
	var mu sync.Mutex
	opens := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/link/" {
			p, err := wstest.Upgrade(w, r)
			if err != nil {
				return
			}
			defer p.Close()
			p.Text(`{"type":"hello","num_connections":1}`)
			p.Text(fmt.Sprintf(`{"type":"events_api","envelope_id":"env1","payload":{"event_id":"Ev1","event_time":1797744425,"event":{"type":"message","channel":%q,"user":%q,"text":"live","ts":"1797744425.241149","thread_ts":%q}}}`, wChan, wHuman, wPost))
			p.Serve(func(s string) { acks <- s })
			return
		}
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth.test":
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xoxb-") {
				t.Errorf("auth.test with the wrong token")
			}
			io.WriteString(w, `{"ok":true,"team":"Test Team","user":"testbot","user_id":"U0TESTBOT","bot_id":"B0TESTBOT"}`)
		case "/apps.connections.open":
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xapp-") {
				t.Errorf("apps.connections.open with the wrong token")
			}
			mu.Lock()
			opens++
			mu.Unlock()
			fmt.Fprintf(w, `{"ok":true,"url":"ws://%s/link/?ticket=t"}`, r.Host)
		case "/conversations.replies":
			fmt.Fprintf(w, `{"ok":true,"messages":[{"type":"message","user":"U0TESTBOT","bot_id":"B0TESTBOT","ts":%q,"thread_ts":%q}],"has_more":false}`, wPost, wPost)
		case "/reactions.get":
			io.WriteString(w, `{"ok":true,"type":"message","message":{"reactions":[{"name":"+1","users":["`+wHuman+`"]}]}}`)
		default:
			io.WriteString(w, `{"ok":false,"error":"unknown_method"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return slackapi.Options{BaseURL: srv.URL + "/"}, acks
}

// A fake los supervisor runs the watch: the stimuli come in the contract's
// form, only contract lines reach stdout, and closing stdin ends the watch.
func TestWatchUnderAFakeSupervisor(t *testing.T) {
	env := withProfile(t)
	stateDir := filepath.Join(t.TempDir(), "state")
	api, acks := fakeWorkspace(t)

	inR, inW, _ := os.Pipe()
	outR, outW := io.Pipe()
	var errb strings.Builder
	var errMu sync.Mutex
	errWriter := writerFunc(func(b []byte) (int, error) { errMu.Lock(); defer errMu.Unlock(); return errb.Write(b) })
	done := make(chan error, 1)
	go func() {
		done <- watchWith(context.Background(), []string{"--format", "los", "--means", "slack-ops"},
			streams{in: inR, out: outW, err: errWriter}, env, watchSetup{
				api: api, stateDir: stateDir,
				socket: socketmode.Options{AllowURL: func(u *url.URL) bool { return u.Scheme == "ws" }},
			})
		outW.Close()
	}()
	lines := make(chan map[string]any, 16)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Errorf("stdout holds a line that is not the contract's: %q", sc.Text())
				continue
			}
			lines <- m
		}
		close(lines)
	}()
	next := func() map[string]any {
		t.Helper()
		select {
		case m := <-lines:
			return m
		case <-time.After(5 * time.Second):
			t.Fatal("no stimulus")
		}
		return nil
	}

	fmt.Fprintf(inW, `{"type":"watch","outputs":[{"work":"w1","target":%q,"external_id":%q}]}`+"\n", wChan, wPost)
	got := map[string]map[string]any{}
	for range 2 {
		m := next()
		if m["type"] != "stimulus" {
			t.Fatalf("%v", m)
		}
		got[m["kind"].(string)] = m
		fmt.Fprintf(inW, `{"type":"ack","seq":%v}`+"\n", m["seq"])
	}
	reply, reaction := got["slack-ops.reply"], got["slack-ops.reaction"]
	if reply == nil || reply["text"] != "live" || reply["fields"].(map[string]any)["in_reply_to"] != wPost {
		t.Errorf("reply %v", reply)
	}
	if reaction == nil || reaction["fields"].(map[string]any)["name"] != "thumbsup" {
		t.Errorf("reaction %v", reaction)
	}
	select {
	case a := <-acks:
		if a != `{"envelope_id":"env1"}` {
			t.Errorf("ack %s", a)
		}
	case <-time.After(5 * time.Second):
		t.Error("the event was not acknowledged to Slack")
	}

	inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watch did not end when stdin closed")
	}
	for _, f := range []string{"state.lock", "queue.jsonl", "seq.json", "watched.json", "coverage.json"} {
		st, err := os.Stat(filepath.Join(stateDir, f))
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %o", f, st.Mode().Perm())
		}
	}
	errMu.Lock()
	defer errMu.Unlock()
	if strings.Contains(errb.String(), "xoxb-") || strings.Contains(errb.String(), "xapp-") || strings.Contains(errb.String(), "ticket") {
		t.Errorf("stderr holds a secret: %s", errb.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }
