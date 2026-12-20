package catchup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

const (
	ch    = "G0TESTCHAN"
	botU  = "U0TESTBOT"
	botB  = "B0TESTBOT"
	human = "U0TESTHUMAN"
	other = "U0TESTOTHER"
	post  = "1797742515.905879"
)

// fakeSlack answers conversations.replies and reactions.get from a thread
// kept in memory, paging replies two at a time.
type fakeSlack struct {
	mu        sync.Mutex
	replies   map[string][]string // post ts → reply ts (by people), oldest first
	own       map[string]bool     // reply ts written by the bot
	reactions map[string]map[string][]string
	errs      map[string]string // post ts → Slack error
	calls     []string
}

func (f *fakeSlack) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	q, _ := url.ParseQuery(string(body))
	method := strings.TrimPrefix(r.URL.Path, "/")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method)
	w.Header().Set("Content-Type", "application/json")
	ts := q.Get("ts")
	if method == "reactions.get" {
		ts = q.Get("timestamp")
	}
	if e := f.errs[ts]; e != "" {
		fmt.Fprintf(w, `{"ok":false,"error":%q}`, e)
		return
	}
	switch method {
	case "conversations.replies":
		oldest := q.Get("oldest")
		var after []string
		for _, rts := range f.replies[ts] {
			if rts > oldest {
				after = append(after, rts)
			}
		}
		start := 0
		if c := q.Get("cursor"); c != "" {
			fmt.Sscanf(c, "c%d", &start)
		}
		end := min(start+2, len(after))
		msgs := []map[string]any{{"type": "message", "user": botU, "bot_id": botB, "ts": ts, "thread_ts": ts, "text": "parent"}}
		for _, rts := range after[start:end] {
			m := map[string]any{"type": "message", "user": human, "ts": rts, "thread_ts": ts, "text": "reply " + rts}
			if f.own[rts] {
				m["user"], m["bot_id"] = botU, botB
			}
			msgs = append(msgs, m)
		}
		out := map[string]any{"ok": true, "messages": msgs, "has_more": end < len(after)}
		if end < len(after) {
			out["response_metadata"] = map[string]string{"next_cursor": fmt.Sprintf("c%d", end)}
		}
		json.NewEncoder(w).Encode(out)
	case "reactions.get":
		var rs []map[string]any
		for name, users := range f.reactions[ts] {
			rs = append(rs, map[string]any{"name": name, "users": users, "count": len(users)})
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "message", "message": map[string]any{"ts": ts, "reactions": rs}})
	default:
		fmt.Fprint(w, `{"ok":false,"error":"unknown_method"}`)
	}
}

type run struct {
	slack *fakeSlack
	r     *Reader
	got   []events.Notice
	rep   *Reported
	slept []time.Duration
}

func newRun(t *testing.T, f *fakeSlack) *run {
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	x := &run{slack: f, rep: NewReported()}
	clock := time.Unix(1797800000, 0)
	x.r = New(Options{
		Slack:    slackapi.NewReader("xoxb-test-token-0000", slackapi.Options{BaseURL: srv.URL + "/"}),
		Bot:      events.Bot{User: botU, ID: botB},
		Reported: x.rep,
		Emit:     func(_ context.Context, n events.Notice) error { x.got = append(x.got, n); return nil },
		Now:      func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error {
			x.slept = append(x.slept, d)
			clock = clock.Add(d)
			return nil
		},
	})
	return x
}

func ts(sec int) string { return fmt.Sprintf("%d.000100", 1797742515+sec) }

func at(s string) time.Time { t, _ := events.TSTime(s); return t }

func TestRepliesFromStartAcrossPages(t *testing.T) {
	f := &fakeSlack{
		replies: map[string][]string{post: {ts(10), ts(20), ts(30), ts(40), ts(50)}},
		own:     map[string]bool{ts(40): true},
	}
	x := newRun(t, f)
	var own []events.Post
	if err := x.r.Post(context.Background(), events.Post{Channel: ch, TS: post}, at(ts(15)), func(p events.Post) { own = append(own, p) }); err != nil {
		t.Fatal(err)
	}
	// The jsonl form records the bot's own reply in the thread (design §4.5 step 1).
	if len(own) != 1 || own[0] != (events.Post{Channel: ch, TS: ts(40)}) {
		t.Errorf("own posts %v", own)
	}
	var got []string
	for _, n := range x.got {
		if n.Kind != events.Reply || n.ThreadTS != post || n.Channel != ch || n.User != human {
			t.Errorf("%+v", n)
		}
		got = append(got, n.TS)
	}
	if want := []string{ts(20), ts(30), ts(50)}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("replies %v, want %v (the bot's own and the ones before the start left out)", got, want)
	}
	// Four replies after the start: two pages, then one reactions.get.
	if len(f.calls) != 3 || f.calls[1] != "conversations.replies" || f.calls[2] != "reactions.get" {
		t.Errorf("calls %v", f.calls)
	}
}

func TestReactionsDiffAgainstTheReportedSet(t *testing.T) {
	f := &fakeSlack{reactions: map[string]map[string][]string{post: {"+1": {human, botU}, "eyes": {human, other}}}}
	x := newRun(t, f)
	p := events.Post{Channel: ch, TS: post}
	x.rep.Add(p, "eyes", human) // reported live before
	if err := x.r.Post(context.Background(), p, at(post), nil); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, n := range x.got {
		keys[n.Key()] = true
		if n.EventTS != "" {
			t.Errorf("a catchup reaction with event_ts: %+v", n)
		}
	}
	want := []string{"reaction:" + ch + ":" + post + ":" + human + ":+1", "reaction:" + ch + ":" + post + ":" + other + ":eyes"}
	if len(keys) != 2 || !keys[want[0]] || !keys[want[1]] {
		t.Errorf("got %v", keys)
	}
	// A second run finds nothing new.
	x.got = nil
	x.r.Post(context.Background(), p, at(post), nil)
	if len(x.got) != 0 {
		t.Errorf("reported again: %v", x.got)
	}
}

func TestAFailedEmitLeavesThePairOut(t *testing.T) {
	f := &fakeSlack{reactions: map[string]map[string][]string{post: {"eyes": {human}}}}
	x := newRun(t, f)
	stop := errors.New("stopped")
	x.r.o.Emit = func(context.Context, events.Notice) error { return stop }
	p := events.Post{Channel: ch, TS: post}
	if err := x.r.Post(context.Background(), p, at(post), nil); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if x.rep.Has(p, "eyes", human) {
		t.Error("a pair that was not queued was added to the set")
	}
}

func TestGonePostsAreSkippedOtherErrorsStop(t *testing.T) {
	f := &fakeSlack{
		replies: map[string][]string{ts(1000): {ts(1001)}},
		errs:    map[string]string{post: "thread_not_found"},
	}
	x := newRun(t, f)
	posts := []events.Post{{Channel: ch, TS: post}, {Channel: ch, TS: ts(1000)}}
	if err := x.r.Posts(context.Background(), posts, at(post), nil); err != nil {
		t.Fatal(err)
	}
	if len(x.got) != 1 || x.got[0].TS != ts(1001) {
		t.Errorf("%v", x.got)
	}
	f.errs[post] = "fatal_error"
	if err := x.r.Posts(context.Background(), posts, at(post), nil); err == nil {
		t.Error("a Slack error did not stop the run")
	}
}

func TestNewestFirstAndForty(t *testing.T) {
	f := &fakeSlack{}
	x := newRun(t, f)
	var posts []events.Post
	for i := range 30 {
		posts = append(posts, events.Post{Channel: ch, TS: ts(i * 10)})
	}
	var order []string
	x.r.o.Slack = recordTS{x.r.o.Slack, &order}
	x.r.Posts(context.Background(), posts, at(post), nil)
	if order[0] != ts(290) || order[len(order)-2] != ts(0) {
		t.Errorf("order %v…", order[:4])
	}
	// 60 calls at most 40 a minute: 59 waits of 1.5 s.
	if len(f.calls) != 60 || len(x.slept) != 59 {
		t.Fatalf("%d calls, %d waits", len(f.calls), len(x.slept))
	}
	for _, d := range x.slept {
		if d != 1500*time.Millisecond {
			t.Fatalf("waited %v", d)
		}
	}
}

type recordTS struct {
	Caller
	order *[]string
}

func (r recordTS) Call(ctx context.Context, m slackapi.Method, a slackapi.Args) (*slackapi.Response, error) {
	if v, ok := a["ts"].(string); ok {
		*r.order = append(*r.order, v)
	}
	if v, ok := a["timestamp"].(string); ok {
		*r.order = append(*r.order, v)
	}
	return r.Caller.Call(ctx, m, a)
}

func TestReportedBounds(t *testing.T) {
	s := NewReported()
	p, q := events.Post{Channel: ch, TS: post}, events.Post{Channel: ch, TS: ts(1)}
	for i := range MaxPairsPerPost + 1 {
		s.Add(p, "e", fmt.Sprintf("U%07d", i))
	}
	if s.Has(p, "e", "U0000000") || !s.Has(p, "e", fmt.Sprintf("U%07d", MaxPairsPerPost)) || len(s.Pairs[postKey(p)]) != MaxPairsPerPost {
		t.Error("the oldest pair past the bound was kept")
	}
	s.Add(q, "e", human)
	s.Keep([]events.Post{q})
	if s.Has(p, "e", fmt.Sprintf("U%07d", 5)) || !s.Has(q, "e", human) {
		t.Error("Keep")
	}
	// Round trip through what is written to disk.
	b, _ := json.Marshal(s.Snapshot())
	var back map[string][]string
	json.Unmarshal(b, &back)
	t2 := NewReported()
	t2.Load(back)
	if !t2.Has(q, "e", human) {
		t.Error("Load")
	}
}
