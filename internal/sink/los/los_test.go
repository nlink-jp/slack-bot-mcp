package los

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/state"
)

// supervisor is a fake los supervisor on the other end of the pipes.
type supervisor struct {
	t       *testing.T
	toSink  *io.PipeWriter
	lines   chan map[string]any
	watches chan []events.Post
	logs    []string
	logMu   sync.Mutex
	done    chan error
	cancel  context.CancelFunc
}

func start(t *testing.T, dir *state.Dir, o Options) (*Sink, *supervisor) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	sv := &supervisor{t: t, toSink: inW, lines: make(chan map[string]any, 64), watches: make(chan []events.Post, 8), done: make(chan error, 1)}
	o.In, o.Out, o.Dir = inR, outW, dir
	o.Log = func(s string) { sv.logMu.Lock(); sv.logs = append(sv.logs, s); sv.logMu.Unlock() }
	s := New(o)
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Errorf("a line that is not JSON: %q", sc.Text())
			}
			sv.lines <- m
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	sv.cancel = cancel
	go func() { sv.done <- s.Run(ctx, func(p []events.Post) { sv.watches <- p }) }()
	t.Cleanup(func() { cancel(); inW.Close(); outW.Close() })
	return s, sv
}

func (sv *supervisor) send(line string) {
	sv.t.Helper()
	if _, err := io.WriteString(sv.toSink, line+"\n"); err != nil {
		sv.t.Fatal(err)
	}
}

func (sv *supervisor) next() map[string]any {
	sv.t.Helper()
	select {
	case m := <-sv.lines:
		return m
	case <-time.After(3 * time.Second):
		sv.t.Fatal("no line from the sink")
	}
	return nil
}

func (sv *supervisor) quiet() {
	sv.t.Helper()
	select {
	case m := <-sv.lines:
		sv.t.Fatalf("an unexpected line: %v", m)
	case <-time.After(150 * time.Millisecond):
	}
}

func (sv *supervisor) logged(sub string) bool {
	sv.logMu.Lock()
	defer sv.logMu.Unlock()
	for _, l := range sv.logs {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func openDir(t *testing.T) *state.Dir {
	d, err := state.Open(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

const ch = "G0TESTCHAN"

func reply(ts, text string) events.Notice {
	return events.Notice{Kind: events.Reply, Channel: ch, TS: ts, ThreadTS: "1797742515.905879", User: "U0TESTHUMAN", Text: text}
}

func TestStimulusShapeAndOrder(t *testing.T) {
	dir := openDir(t)
	s, sv := start(t, dir, Options{Means: "slack-ops"})
	if err := s.Offer(reply("1797744425.241149", "hello")); err != nil {
		t.Fatal(err)
	}
	if err := s.Offer(events.Notice{Kind: events.Reaction, Channel: ch, ItemTS: "1797742515.905879", User: "U0TESTHUMAN", Reaction: "+1::skin-tone-3", EventTS: "1797744432.000100"}); err != nil {
		t.Fatal(err)
	}
	m := sv.next()
	want := map[string]any{
		"type": "stimulus", "seq": float64(1), "kind": "slack-ops.reply", "dedup_key": "msg:" + ch + ":1797744425.241149",
		"occurred_at": "2026-12-20T05:27:05Z", "text": "hello",
		"fields": map[string]any{"author": "U0TESTHUMAN", "in_reply_to": "1797742515.905879", "external_id": "1797744425.241149"},
	}
	if b1, b2 := mustJSON(m), mustJSON(want); b1 != b2 {
		t.Errorf("reply\n got %s\nwant %s", b1, b2)
	}
	// One at a time: the reaction waits for the ack.
	sv.quiet()
	sv.send(`{"type":"ack","seq":1}`)
	m = sv.next()
	if m["kind"] != "slack-ops.reaction" || m["seq"] != float64(2) || m["fields"].(map[string]any)["name"] != "thumbsup::skin-tone-3" || m["occurred_at"] != "2026-12-20T05:27:12Z" {
		t.Errorf("reaction %v", m)
	}
	if _, has := m["text"]; has {
		t.Errorf("a reaction with text: %v", m)
	}
	sv.send(`{"type":"reject","seq":2,"reason":"not wanted"}`)
	eventually(t, func() bool { return s.Queued() == 0 })
	if !sv.logged("rejected: not wanted") {
		t.Error("the reject was not logged")
	}
}

func TestQueueSurvivesARestartWithTheSameSeq(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	dir, _ := state.Open(path)
	s, sv := start(t, dir, Options{})
	s.Offer(reply("1797744425.000001", "a"))
	s.Offer(reply("1797744425.000002", "b"))
	if m := sv.next(); m["seq"] != float64(1) {
		t.Fatal(m)
	}
	sv.send(`{"type":"ack","seq":1}`)
	if m := sv.next(); m["seq"] != float64(2) {
		t.Fatal(m)
	}
	// los stops before answering seq 2.
	sv.cancel()
	<-sv.done
	dir.Close()

	dir, _ = state.Open(path)
	t.Cleanup(func() { dir.Close() })
	s, sv = start(t, dir, Options{})
	if m := sv.next(); m["seq"] != float64(2) || m["text"] != "b" {
		t.Fatalf("after restart: %v", m)
	}
	sv.send(`{"type":"ack","seq":2}`)
	s.Offer(reply("1797744425.000003", "c"))
	if m := sv.next(); m["seq"] != float64(3) {
		t.Fatalf("the next seq: %v", m)
	}
	sv.send(`{"type":"ack","seq":3}`)
	eventually(t, func() bool { return s.Queued() == 0 })

	// With the queue empty, the seq still goes on after a restart.
	sv.cancel()
	<-sv.done
	dir.Close()
	dir, _ = state.Open(path)
	s, sv = start(t, dir, Options{})
	s.Offer(reply("1797744425.000004", "d"))
	if m := sv.next(); m["seq"] != float64(4) {
		t.Fatalf("seq after an empty queue: %v", m)
	}
	sv.send(`{"type":"ack","seq":4}`)
	eventually(t, func() bool { return s.Queued() == 0 })

	// seq.json broken, the queue empty: the seq goes on past any given.
	sv.cancel()
	<-sv.done
	dir.Close()
	os.WriteFile(filepath.Join(path, state.SeqFile), []byte("{"), 0o600)
	dir, _ = state.Open(path)
	s, sv = start(t, dir, Options{})
	// It stops before sending anything, and starts once more.
	sv.cancel()
	<-sv.done
	dir.Close()
	dir, _ = state.Open(path)
	s, sv = start(t, dir, Options{})
	s.Offer(reply("1797744425.000005", "e"))
	if m := sv.next(); m["seq"].(float64) <= 4 {
		t.Fatalf("seq after a broken seq.json: %v", m)
	}
}

func TestFullQueue(t *testing.T) {
	dir := openDir(t)
	s, sv := start(t, dir, Options{MaxItems: 2})
	s.Offer(reply("1797744425.000001", "a"))
	s.Offer(reply("1797744425.000002", "b"))
	if err := s.Offer(reply("1797744425.000003", "c")); !errors.Is(err, state.ErrQueueFull) {
		t.Fatalf("a third: %v", err)
	}
	waited := make(chan error, 1)
	go func() {
		for {
			room := s.Room()
			err := s.Offer(reply("1797744425.000004", "d"))
			if !errors.Is(err, state.ErrQueueFull) {
				waited <- err
				return
			}
			<-room
		}
	}()
	select {
	case err := <-waited:
		t.Fatalf("the offer went in at once: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	sv.next()
	sv.send(`{"type":"ack","seq":1}`)
	if err := <-waited; err != nil {
		t.Fatal(err)
	}
	sv.next()
	sv.send(`{"type":"ack","seq":2}`)
	if m := sv.next(); m["text"] != "d" || m["seq"] != float64(3) {
		t.Errorf("%v", m)
	}
}

func TestStdin(t *testing.T) {
	dir := openDir(t)
	s, sv := start(t, dir, Options{MaxLine: 1024})
	s.Offer(reply("1797744425.000001", "a"))
	sv.next()
	sv.send(`{"type":"ack","seq":7}`)                                           // not the one waiting
	sv.send(`{"type":"ack","seq":1,"extra":true}`)                              // unknown field
	sv.send(`{"type":"ack","seq":"1"}`)                                         // wrong type
	sv.send(`{"type":"surprise"}`)                                              // unknown type
	sv.send(`not json`)                                                         //
	sv.send(`{"type":"ack","seq":1,"pad":"` + strings.Repeat("x", 2000) + `"}`) // too long
	sv.send(`{"type":"watch","outputs":[{"work":"w1","target":"` + ch + `","external_id":"1797742515.905879"},{"work":"w2","target":"#general","external_id":"1"}]}`)
	select {
	case p := <-sv.watches:
		if len(p) != 1 || p[0] != (events.Post{Channel: ch, TS: "1797742515.905879"}) {
			t.Errorf("watch %v", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no watch after the bad lines: reading stopped")
	}
	if s.Queued() != 1 {
		t.Error("a bad ack removed the entry")
	}
	for _, l := range []string{"not the one waiting", "ack line of the wrong shape", `type "surprise"`, "not a JSON object", "longer than 1024", "were dropped"} {
		if !sv.logged(l) {
			t.Errorf("not logged: %s", l)
		}
	}
	sv.send(`{"type":"ack","seq":1}`)
	eventually(t, func() bool { return s.Queued() == 0 })
	// stdin closing ends Run.
	sv.toSink.Close()
	select {
	case err := <-sv.done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not end when stdin closed")
	}
}

func TestHealth(t *testing.T) {
	dir := openDir(t)
	s, sv := start(t, dir, Options{})
	s.Fault("socket", ReasonUnreachable, true)
	if m := sv.next(); m["ok"] != false || m["reason"] != "unreachable" {
		t.Fatal(m)
	}
	s.Fault("socket", ReasonUnreachable, true)  // no change
	s.Fault("catchup", ReasonUnreachable, true) // the same reason from elsewhere
	sv.quiet()
	s.Fault("socket", ReasonSplitDelivery, true)
	if m := sv.next(); m["reason"] != "split_delivery" {
		t.Fatal(m)
	}
	s.Fault("socket", ReasonUnreachable, false)
	s.Fault("catchup", ReasonUnreachable, false)
	sv.quiet() // split_delivery is still there
	s.Fault("socket", ReasonSplitDelivery, false)
	if m := sv.next(); m["ok"] != true || len(m) != 2 {
		t.Fatal(m)
	}
}

func TestClip(t *testing.T) {
	short := "あいう"
	if c, o := Clip(short); c != short || o != "" {
		t.Errorf("short: %q %q", c, o)
	}
	long := strings.Repeat("a", MaxText-1) + "あ" + "tail"
	c, o := Clip(long)
	if c != strings.Repeat("a", MaxText-1) {
		t.Errorf("cut at %d bytes", len(c))
	}
	if b, _ := base64.StdEncoding.DecodeString(o); string(b) != long {
		t.Error("original is not the whole text")
	}
}

func TestReactionName(t *testing.T) {
	for in, want := range map[string]string{
		"+1":               "thumbsup",
		"+1::skin-tone-3":  "thumbsup::skin-tone-3",
		"-1":               "-1",
		"white_check_mark": "white_check_mark",
		"a.b":              "a.b",
		"man's":            "man.27s",
		"+1x":              ".2b1x",
		"日":                ".e6.97.a5",
	} {
		if got, ok := ReactionName(in); !ok || got != want {
			t.Errorf("%q → %q %v, want %q", in, got, ok, want)
		}
	}
	if _, ok := ReactionName(strings.Repeat("x", MaxName+1)); ok {
		t.Error("a long name was accepted")
	}
	if _, ok := ReactionName(strings.Repeat("+", 50)); ok {
		t.Error("a name that grows past the bound was accepted")
	}
}

func TestLongReactionIsSkipped(t *testing.T) {
	dir := openDir(t)
	s, sv := start(t, dir, Options{})
	err := s.Offer(events.Notice{Kind: events.Reaction, Channel: ch, ItemTS: "1797742515.905879", User: "U0TESTHUMAN", Reaction: strings.Repeat("x", 200)})
	if !errors.Is(err, ErrSkipped) || s.Queued() != 0 || !sv.logged("longer than 128") {
		t.Errorf("%v %d", err, s.Queued())
	}
}

func TestValidMeans(t *testing.T) {
	for in, want := range map[string]bool{"slack": true, "slack-ops_2": true, "2nd": true, strings.Repeat("a", 64): true, "": false, "Slack": false, "-x": false, "_x": false, "a.b": false, "a b": false, strings.Repeat("a", 65): false} {
		if ValidMeans(in) != want {
			t.Errorf("%q", in)
		}
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("never happened")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// The design's own bound: a line past 8 MiB is read through and dropped.
func TestLinePastEightMiB(t *testing.T) {
	dir := openDir(t)
	_, sv := start(t, dir, Options{})
	sv.send(`{"type":"watch","outputs":[],"pad":"` + strings.Repeat("x", MaxInputLine) + `"}`)
	sv.send(`{"type":"watch","outputs":[]}`)
	select {
	case p := <-sv.watches:
		if len(p) != 0 {
			t.Errorf("%v", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading stopped after the long line")
	}
	if !sv.logged("longer than 8388608") {
		t.Error("not logged")
	}
}

// Mentions and DMs (design §6.1): author, channel, external_id, thread_ts and
// action_token when there are, and the text.
func TestMentionAndDMShape(t *testing.T) {
	dir := openDir(t)
	s, sv := start(t, dir, Options{Means: "slack"})
	const tok = "1234567890.1234567890.abcdef"
	if err := s.Offer(events.Notice{Kind: events.Mention, Channel: ch, TS: "1797744425.241149", User: "U0TESTHUMAN", Text: "<@U0TESTBOT> hi", ActionToken: tok}); err != nil {
		t.Fatal(err)
	}
	if err := s.Offer(events.Notice{Kind: events.DM, Channel: "D0TESTDM", TS: "1797744426.000001", ThreadTS: "1797744000.000001", User: "U0TESTHUMAN", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	m := sv.next()
	want := map[string]any{
		"type": "stimulus", "seq": float64(1), "kind": "slack.mention", "dedup_key": "msg:" + ch + ":1797744425.241149",
		"occurred_at": "2026-12-20T05:27:05Z", "text": "<@U0TESTBOT> hi",
		"fields": map[string]any{"author": "U0TESTHUMAN", "channel": ch, "external_id": "1797744425.241149", "action_token": tok},
	}
	if b1, b2 := mustJSON(m), mustJSON(want); b1 != b2 {
		t.Errorf("mention\n got %s\nwant %s", b1, b2)
	}
	sv.send(`{"type":"ack","seq":1}`)
	m = sv.next()
	want = map[string]any{
		"type": "stimulus", "seq": float64(2), "kind": "slack.dm", "dedup_key": "msg:D0TESTDM:1797744426.000001",
		"occurred_at": "2026-12-20T05:27:06Z", "text": "hello",
		"fields": map[string]any{"author": "U0TESTHUMAN", "channel": "D0TESTDM", "external_id": "1797744426.000001", "thread_ts": "1797744000.000001"},
	}
	if b1, b2 := mustJSON(m), mustJSON(want); b1 != b2 {
		t.Errorf("dm\n got %s\nwant %s", b1, b2)
	}
}
