//go:build e2e

// Package e2e is the test against real Slack (design §8.2): `make e2e`.
//
// It needs, in the environment, and fails rather than skips without them:
//
//	SLACK_BOT_MCP_E2E_CHANNEL     a private channel kept for this test, with the bot and the person in it
//	SLACK_BOT_MCP_E2E_USER_TOKEN  the person's user token (xoxp; chat:write, reactions:write, im:write),
//	                              used only to reply, react, mention and DM
//	SLACK_BOT_MCP_E2E_PROFILE     the profile with the bot and connection tokens, or else
//	SLACK_BOT_MCP_E2E_BOT_TOKEN and SLACK_BOT_MCP_E2E_APP_TOKEN
//
// It runs dist/slack-bot-mcp (mcp and watch --format jsonl), prints outcomes
// only (no IDs, timestamps, texts or tokens), and deletes what it posted.
// It takes about 12 minutes: the gap test stops the watch for 8.
package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nlink-jp/mcp"
	"github.com/nlink-jp/mcp/client"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
)

const (
	envChannel = "SLACK_BOT_MCP_E2E_CHANNEL"
	envUser    = "SLACK_BOT_MCP_E2E_USER_TOKEN"
	envProfile = "SLACK_BOT_MCP_E2E_PROFILE"
	envBot     = "SLACK_BOT_MCP_E2E_BOT_TOKEN"
	envApp     = "SLACK_BOT_MCP_E2E_APP_TOKEN"
	gap        = 8 * time.Minute // longer than Slack's last resend, about 6 minutes (measurement M2c)
)

func say(format string, args ...any) {
	fmt.Printf("%s %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

// slackCall calls a Web API method with a token, outside the product (the
// person's side, and cleaning up). Errors never quote the token.
func slackCall(t *testing.T, token, method string, args url.Values) map[string]any {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, "https://slack.com/api/"+method, strings.NewReader(args.Encode()))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s: cannot reach Slack", method)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		t.Fatalf("%s: HTTP %d without a Web API result", method, resp.StatusCode)
	}
	return out
}

func ok(m map[string]any) bool { b, _ := m["ok"].(bool); return b }

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

// setup reads the environment and returns the flags the binaries take.
type setup struct {
	channel, user string // the channel, the person's token
	flags         []string
	botToken      string // for cleaning up and the pinned search call
	botUser       string // the bot's user ID
	person        string // the person's user ID
}

func newSetup(t *testing.T) setup {
	var s setup
	var missing []string
	need := func(k string) string {
		v := os.Getenv(k)
		if v == "" {
			missing = append(missing, k)
		}
		return v
	}
	s.channel, s.user = need(envChannel), need(envUser)
	req := config.Request{NeedApp: true}
	if p := os.Getenv(envProfile); p != "" {
		s.flags, req.Profile = []string{"--profile", p}, p
	} else {
		need(envBot)
		need(envApp)
		s.flags, req.BotEnv, req.AppEnv = []string{"--bot-token-env", envBot, "--app-token-env", envApp}, envBot, envApp
	}
	if len(missing) > 0 {
		t.Fatalf("make e2e needs %s (see e2e/e2e_test.go)", strings.Join(missing, ", "))
	}
	tok, err := config.Resolve(config.OSEnv(), req)
	if err != nil {
		t.Fatal(err)
	}
	s.botToken = tok.Bot
	bot := slackCall(t, s.botToken, "auth.test", nil)
	if !ok(bot) {
		t.Fatalf("Slack refused the bot token: %s", str(bot, "error"))
	}
	s.botUser = str(bot, "user_id")
	if !strings.HasPrefix(s.user, "xoxp-") {
		t.Fatalf("%s is not a user token (xoxp-)", envUser)
	}
	me := slackCall(t, s.user, "auth.test", nil)
	if !ok(me) {
		t.Fatalf("Slack refused the person's token: %s", str(me, "error"))
	}
	s.person = str(me, "user_id")
	return s
}

// server is `slack-bot-mcp mcp` with a client.
type server struct {
	t *testing.T
	c *client.Client
}

func startMCP(t *testing.T, ctx context.Context, bin string, s setup) *server {
	cmd := exec.CommandContext(ctx, bin, append([]string{"mcp"}, s.flags...)...)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close(); cmd.Wait() })
	conn, err := client.NewLineConn(out, in, func() { cmd.Process.Kill() }, client.LineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Open(ctx, conn, client.Options{Client: mcp.Implementation{Name: "e2e", Version: "0"}})
	if err != nil {
		t.Fatal(err)
	}
	return &server{t, c}
}

// call calls a tool and returns its result, failing on a tool error.
func (s *server) call(name string, args map[string]any) map[string]any {
	s.t.Helper()
	out, errText := s.try(name, args)
	if errText != "" {
		s.t.Fatalf("%s: %s", name, errText)
	}
	return out
}

func (s *server) try(name string, args map[string]any) (map[string]any, string) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	r, err := s.c.CallTool(ctx, name, args, nil)
	if err != nil {
		s.t.Fatalf("%s: %v", name, err)
	}
	var b struct{ Text string }
	json.Unmarshal(r.Content[0], &b)
	if r.IsError {
		var e struct{ Code string }
		json.Unmarshal([]byte(b.Text), &e)
		return nil, "error " + e.Code
	}
	var out map[string]any
	json.Unmarshal([]byte(b.Text), &out)
	return out, ""
}

// watch is `slack-bot-mcp watch --format jsonl` with its lines.
type watch struct {
	cmd   *exec.Cmd
	mu    sync.Mutex
	lines []map[string]any
	done  chan struct{}
}

func startWatch(t *testing.T, bin, stateDir string, s setup) *watch {
	cmd := exec.Command(bin, append([]string{"watch", "--format", "jsonl", "--state-dir", stateDir}, s.flags...)...)
	out, _ := cmd.StdoutPipe()
	errs, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w := &watch{cmd: cmd, done: make(chan struct{})}
	go func() {
		sc := bufio.NewScanner(errs)
		for sc.Scan() {
			// stderr says what happened without tokens; IDs are masked here.
			say("watch: %s", mask(sc.Text()))
		}
	}()
	go func() {
		defer close(w.done)
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Errorf("the watch wrote a line that is not JSON")
				continue
			}
			w.mu.Lock()
			w.lines = append(w.lines, m)
			w.mu.Unlock()
		}
	}()
	t.Cleanup(func() { w.stop(t) })
	return w
}

func (w *watch) stop(t *testing.T) {
	if w.cmd.ProcessState != nil {
		return
	}
	w.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-w.done:
	case <-time.After(30 * time.Second):
		t.Error("the watch did not end on SIGTERM")
		w.cmd.Process.Kill()
	}
	w.cmd.Wait()
}

// expect waits for a line the predicate accepts.
func (w *watch) expect(t *testing.T, what string, within time.Duration, pred func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		for _, l := range w.lines {
			if pred(l) {
				w.mu.Unlock()
				say("arrived: %s", what)
				return l
			}
		}
		w.mu.Unlock()
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("did not arrive within %s: %s", within, what)
	return nil
}

func mask(s string) string {
	var b strings.Builder
	for _, f := range strings.Fields(s) {
		if len(f) >= 9 && strings.IndexAny(f[:1], "CDGUWBT") == 0 && strings.ToUpper(f) == f {
			b.WriteString("<id> ")
			continue
		}
		b.WriteString(f + " ")
	}
	return strings.TrimSpace(b.String())
}

func TestEndToEnd(t *testing.T) {
	s := newSetup(t)
	bin, _ := filepath.Abs("../dist/slack-bot-mcp")
	if _, err := os.Stat(bin); err != nil {
		t.Fatal("dist/slack-bot-mcp is missing: make e2e builds it first")
	}
	ctx := context.Background()
	srv := startMCP(t, ctx, bin, s)
	marker := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	var personPosts [][2]string // channel, ts — deleted at the end
	t.Cleanup(func() {
		for _, p := range personPosts {
			slackCall(t, s.user, "chat.delete", url.Values{"channel": {p[0]}, "ts": {p[1]}})
		}
	})
	personPost := func(channel, text, thread string) string {
		args := url.Values{"channel": {channel}, "text": {text}}
		if thread != "" {
			args.Set("thread_ts", thread)
		}
		r := slackCall(t, s.user, "chat.postMessage", args)
		if !ok(r) {
			t.Fatalf("the person could not post: %s", str(r, "error"))
		}
		personPosts = append(personPosts, [2]string{channel, str(r, "ts")})
		return str(r, "ts")
	}
	react := func(ts, name string) {
		r := slackCall(t, s.user, "reactions.add", url.Values{"channel": {s.channel}, "timestamp": {ts}, "name": {name}})
		if !ok(r) {
			t.Fatalf("the person could not react: %s", str(r, "error"))
		}
	}

	// --- The tools.
	user := srv.call("get_user", map[string]any{"user": s.person})
	say("get_user: is_bot %v", user["is_bot"])
	list := srv.call("list_channels", map[string]any{"limit": 200})
	found := false
	for _, c := range list["channels"].([]any) {
		found = found || c.(map[string]any)["id"] == s.channel
	}
	if !found {
		t.Fatalf("list_channels does not show %s: invite the bot to it", envChannel)
	}
	// The jsonl watch learns the bot's own posts from their events, so it
	// runs before the bot posts.
	state := t.TempDir()
	w := startWatch(t, bin, state, s)
	time.Sleep(5 * time.Second) // connected
	parent := srv.call("post_message", map[string]any{"channel": s.channel, "text": "slack-bot-mcp e2e " + marker})
	parentTS := str(parent, "ts")
	deleted := false
	t.Cleanup(func() {
		if !deleted {
			srv.try("delete_message", map[string]any{"channel": s.channel, "ts": parentTS})
		}
	})
	srv.call("update_message", map[string]any{"channel": s.channel, "ts": parentTS, "text": "slack-bot-mcp e2e (edited) " + marker})
	if r := srv.call("add_reaction", map[string]any{"channel": s.channel, "ts": parentTS, "name": "eyes"}); r["added"] != true {
		t.Errorf("add_reaction: %v", r)
	}
	if _, e := srv.try("post_message", map[string]any{"channel": s.channel, "text": "x", "thread_ts": "1000000000.000001"}); e != "error invalid_arguments" {
		t.Errorf("a thread_ts naming no message: %s", e)
	}
	say("post_message, update_message, add_reaction: ok")

	// --- The watch, live.
	time.Sleep(3 * time.Second) // the bot's own post has been seen
	replyTS := personPost(s.channel, "e2e reply "+marker, parentTS)
	reply := w.expect(t, "a reply to the bot's post", time.Minute, func(l map[string]any) bool {
		return l["type"] == "reply" && l["ts"] == replyTS
	})
	if reply["user"] != s.person {
		t.Errorf("the reply's user is not the person's")
	}
	react(parentTS, "thumbsup")
	r := w.expect(t, "a reaction to the bot's post", time.Minute, func(l map[string]any) bool {
		return l["type"] == "reaction" && l["item_ts"] == parentTS
	})
	// Pinned: thumbsup arrives as +1 (measurement M5).
	switch r["reaction"] {
	case "+1":
	case "thumbsup":
		say("FIXED upstream: thumbsup now arrives as thumbsup; update the record (M5)")
	default:
		t.Errorf("the reaction arrived as %v", r["reaction"])
	}
	mentionTS := personPost(s.channel, fmt.Sprintf("<@%s> e2e mention %s", s.botUser, marker), "")
	m := w.expect(t, "a mention", time.Minute, func(l map[string]any) bool {
		return l["type"] == "mention" && l["ts"] == mentionTS
	})
	open := slackCall(t, s.user, "conversations.open", url.Values{"users": {s.botUser}})
	if !ok(open) {
		t.Fatalf("the person could not open the DM with the bot: %s (the user token needs im:write)", str(open, "error"))
	}
	dm := open["channel"].(map[string]any)["id"].(string)
	dmTS := personPost(dm, "e2e dm "+marker, "")
	d := w.expect(t, "a DM", time.Minute, func(l map[string]any) bool {
		return l["type"] == "dm" && l["ts"] == dmTS
	})
	for _, l := range []map[string]any{m, d} {
		if str(l, "action_token") == "" {
			t.Errorf("a %s without an action_token", l["type"])
		}
	}

	// --- The tools that read and search.
	read := srv.call("read_channel", map[string]any{"channel": s.channel, "limit": 20})
	if !strings.Contains(fmt.Sprint(read["messages"]), marker) {
		t.Error("read_channel does not show the post")
	}
	thread := srv.call("read_thread", map[string]any{"channel": s.channel, "thread_ts": parentTS})
	if n := len(thread["messages"].([]any)); n < 2 {
		t.Errorf("read_thread: %d messages", n)
	}
	joined := srv.call("search_joined", map[string]any{"query": marker, "channels": []string{s.channel}, "days": 1})
	if n := len(joined["messages"].([]any)); n < 2 {
		t.Errorf("search_joined found %d", n)
	}
	// A thread reply is found, and told by thread_ts != ts (design §3.4).
	replyFound := false
	for _, x := range joined["messages"].([]any) {
		mm := x.(map[string]any)
		if mm["ts"] == replyTS {
			replyFound = mm["thread_ts"] == parentTS
		}
	}
	if !replyFound {
		t.Error("search_joined did not find the person's thread reply")
	}
	// user keeps the person's posts only: the reply and the mention, not the
	// bot's own post.
	byUser := srv.call("search_joined", map[string]any{"query": marker, "user": s.person, "channels": []string{s.channel}, "days": 1})
	got := map[any]bool{}
	for _, x := range byUser["messages"].([]any) {
		mm := x.(map[string]any)
		if mm["user"] != s.person {
			t.Error("search_joined with user returned another's post")
		}
		got[mm["ts"]] = true
	}
	if !got[replyTS] || !got[mentionTS] || got[parentTS] {
		t.Errorf("search_joined with user: reply %v mention %v bot's post %v", got[replyTS], got[mentionTS], got[parentTS])
	}
	// list_members returns the person, with names, in the channel and in the
	// DM; the bot itself is left out by default (design §3.4).
	for _, where := range []struct{ name, id string }{{"the test channel", s.channel}, {"the DM", dm}} {
		lm := srv.call("list_members", map[string]any{"channel": where.id})
		person, bot := false, false
		for _, x := range lm["members"].([]any) {
			mm := x.(map[string]any)
			switch mm["id"] {
			case s.person:
				person = str(mm, "name") != "" && mm["unresolved"] == nil
			case s.botUser:
				bot = true
			}
		}
		if !person || bot {
			t.Errorf("list_members in %s: the person with names %v, the bot listed %v", where.name, person, bot)
		}
	}
	say("search_joined (thread reply, user), list_members (channel, DM): ok")
	token := str(m, "action_token")
	if _, e := srv.try("search_slack", map[string]any{"action_token": token, "query": "slack", "limit": 2}); e != "" {
		t.Errorf("search_slack: %s", e)
	}
	// Pinned: channel_types=private_channel is silently ignored, and the
	// bot's search finds nothing in private channels (measurement M3).
	ct := slackCall(t, s.botToken, "assistant.search.context", url.Values{"action_token": {token}, "query": {marker}, "channel_types": {"private_channel"}, "limit": {"20"}})
	switch {
	case !ok(ct) && str(ct, "error") == "invalid_arguments":
		say("FIXED upstream: channel_types is now refused; update the record (M3)")
	case !ok(ct):
		t.Errorf("assistant.search.context with channel_types: %s", str(ct, "error"))
	default:
		res, _ := ct["results"].(map[string]any)
		msgs, _ := res["messages"].([]any)
		for _, m := range msgs {
			if mm, _ := m.(map[string]any); str(mm, "channel_id") == s.channel {
				say("FIXED upstream: the bot's search now finds private channels; update the record (M3)")
				break
			}
		}
	}
	say("read_channel, read_thread, search_joined, search_slack: ok")

	work := t.TempDir()
	os.WriteFile(filepath.Join(work, "e2e.txt"), []byte("slack-bot-mcp e2e "+marker+"\n"), 0o600)
	up := srv.call("upload_file", map[string]any{"work_dir": work, "path": "e2e.txt", "channel": s.channel, "thread_ts": parentTS})
	if f := str(up, "file_id"); f == "" {
		t.Error("upload_file: no file_id")
	} else if r := slackCall(t, s.botToken, "files.delete", url.Values{"file": {f}}); !ok(r) {
		say("upload_file: ok, but the file could not be deleted (%s): delete it in Slack", str(r, "error"))
	} else {
		say("upload_file: ok (deleted)")
	}

	// --- The gap: stop the watch, reply and react, wait 8 minutes, start
	// it again. Slack's resends are over by then (M2c-2): only the read-back
	// can bring them (RFP success criterion 3).
	w.stop(t)
	say("watch stopped; replying and reacting, then waiting %s", gap)
	gapReply := personPost(s.channel, "e2e reply during the gap "+marker, parentTS)
	react(parentTS, "raised_hands")
	time.Sleep(gap)
	w2 := startWatch(t, bin, state, s)
	w2.expect(t, "the reply made during the gap", 3*time.Minute, func(l map[string]any) bool {
		return l["type"] == "reply" && l["ts"] == gapReply
	})
	w2.expect(t, "the reaction made during the gap", 3*time.Minute, func(l map[string]any) bool {
		return l["type"] == "reaction" && l["item_ts"] == parentTS && l["reaction"] == "raised_hands"
	})
	w2.stop(t)

	if _, e := srv.try("delete_message", map[string]any{"channel": s.channel, "ts": parentTS}); e != "" {
		t.Errorf("delete_message: %s", e)
	} else {
		deleted = true
	}
	say("done")
}
