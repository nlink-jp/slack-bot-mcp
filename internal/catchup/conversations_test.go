package catchup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

// convSlack answers users.conversations, conversations.history and
// conversations.replies from messages kept in memory, a page of two at a
// time, newest first in the history as Slack returns it.
type convSlack struct {
	mu    sync.Mutex
	convs []map[string]any
	msgs  map[string][]map[string]any // channel → messages (parents and replies)
	errs  map[string]string           // channel → Slack error
	calls []string
}

func (f *convSlack) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	q, _ := url.ParseQuery(string(body))
	method := strings.TrimPrefix(r.URL.Path, "/")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method+" "+q.Get("channel")+" "+q.Get("ts")+" "+q.Get("types"))
	w.Header().Set("Content-Type", "application/json")
	if e := f.errs[q.Get("channel")]; e != "" {
		fmt.Fprintf(w, `{"ok":false,"error":%q}`, e)
		return
	}
	page := func(list []map[string]any, head map[string]any) {
		start := 0
		if c := q.Get("cursor"); c != "" {
			fmt.Sscanf(c, "c%d", &start)
		}
		end := min(start+2, len(list))
		msgs := list[start:end]
		if head != nil {
			msgs = append([]map[string]any{head}, msgs...)
		}
		out := map[string]any{"ok": true, "messages": msgs, "has_more": end < len(list)}
		if end < len(list) {
			out["response_metadata"] = map[string]string{"next_cursor": fmt.Sprintf("c%d", end)}
		}
		json.NewEncoder(w).Encode(out)
	}
	switch method {
	case "users.conversations":
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "channels": f.convs})
	case "conversations.history":
		var list []map[string]any
		for _, m := range f.msgs[q.Get("channel")] {
			th, _ := m["thread_ts"].(string)
			if th != "" && th != m["ts"] {
				continue // history returns no replies
			}
			if m["ts"].(string) > q.Get("oldest") {
				list = append(list, m)
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i]["ts"].(string) > list[j]["ts"].(string) })
		page(list, nil)
	case "conversations.replies":
		var head map[string]any
		var list []map[string]any
		for _, m := range f.msgs[q.Get("channel")] {
			switch {
			case m["ts"] == q.Get("ts"):
				head = m
			case m["thread_ts"] == q.Get("ts") && m["ts"].(string) > q.Get("oldest"):
				list = append(list, m)
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i]["ts"].(string) < list[j]["ts"].(string) })
		page(list, head)
	default:
		fmt.Fprint(w, `{"ok":false,"error":"unknown_method"}`)
	}
}

func msg(user, ts, thread, text string) map[string]any {
	m := map[string]any{"type": "message", "user": user, "ts": ts, "text": text}
	if thread != "" {
		m["thread_ts"] = thread
	}
	if user == botU {
		m["bot_id"] = botB
	}
	return m
}

func parentWith(user, ts, text, latest string) map[string]any {
	m := msg(user, ts, ts, text)
	m["latest_reply"] = latest
	return m
}

const dm = "D0TESTDM"

// Design §4.5 step 2: mentions and DMs since the start; threads with new
// replies; watched threads skipped; the bot's own posts given to own.
func TestConversations(t *testing.T) {
	mention := "<@" + botU + "> look"
	f := &convSlack{
		convs: []map[string]any{{"id": ch, "is_im": false}, {"id": dm, "is_im": true}},
		msgs: map[string][]map[string]any{
			ch: {
				msg(human, "1797700000.000001", "", mention),                            // before the start
				msg(human, "1797790001.000001", "", mention),                            // a mention
				msg(human, "1797790002.000001", "", "no mention"),                       // nothing
				msg(botU, "1797790003.000001", "", "the bot's own"),                     // own
				parentWith(human, "1797790004.000001", "a thread", "1797790006.000001"), // a thread with new replies
				msg(human, "1797790005.000001", "1797790004.000001", mention),           // a mention in it
				msg(human, "1797790006.000001", "1797790004.000001", "plain"),           // not a mention
				parentWith(botU, "1797790007.000001", "watched", "1797790008.000001"),   // a watched thread
				msg(human, "1797790008.000001", "1797790007.000001", mention),           // read in step 1, not here
				parentWith(human, "1797790009.000001", "old replies", "1797700000.000002"),
			},
			dm: {
				msg(human, "1797790010.000001", "", "a dm"),
				msg(botU, "1797790011.000001", "", "the bot's answer"),
				msg(human, "1797790012.000001", "", "another dm"),
			},
		},
	}
	x := newConvRun(t, f)
	var own []events.Post
	watched := events.Post{Channel: ch, TS: "1797790007.000001"}
	start := time.Unix(1797790000, 0)
	err := x.r.Conversations(context.Background(), start, "public_channel,private_channel,im",
		func(p events.Post) bool { return p == watched }, func(p events.Post) { own = append(own, p) })
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range x.got {
		got = append(got, string(n.Kind)+" "+n.Channel+" "+n.TS+" "+n.ThreadTS)
	}
	sort.Strings(got)
	want := []string{
		"dm " + dm + " 1797790010.000001 ",
		"dm " + dm + " 1797790012.000001 ",
		"mention " + ch + " 1797790001.000001 ",
		"mention " + ch + " 1797790005.000001 1797790004.000001",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	sort.Slice(own, func(i, j int) bool { return own[i].TS < own[j].TS })
	if fmt.Sprint(own) != fmt.Sprint([]events.Post{{Channel: ch, TS: "1797790003.000001"}, {Channel: ch, TS: "1797790007.000001"}, {Channel: dm, TS: "1797790011.000001"}}) {
		t.Errorf("own %v", own)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "conversations.replies "+ch+" 1797790007") || strings.HasPrefix(c, "conversations.replies "+ch+" 1797790009") {
			t.Errorf("a thread read that should not be: %s", c)
		}
	}
	if !strings.HasPrefix(f.calls[0], "users.conversations") || !strings.HasSuffix(f.calls[0], "public_channel,private_channel,im") {
		t.Errorf("first call %s", f.calls[0])
	}
}

func TestConversationsSkipsUnreadable(t *testing.T) {
	f := &convSlack{
		convs: []map[string]any{{"id": "C0GONE"}, {"id": dm, "is_im": true}, {"id": "D0SLACKBOT", "is_im": true, "user": "USLACKBOT"}},
		msgs:  map[string][]map[string]any{dm: {msg(human, "1797790010.000001", "", "a dm")}},
		errs:  map[string]string{"C0GONE": "channel_not_found", "D0SLACKBOT": "channel_not_found"},
	}
	x := newConvRun(t, f)
	if err := x.r.Conversations(context.Background(), time.Unix(1797790000, 0), "im", func(events.Post) bool { return false }, nil); err != nil {
		t.Fatal(err)
	}
	if len(x.got) != 1 || x.got[0].Kind != events.DM {
		t.Errorf("%+v", x.got)
	}
	if !x.logged("cannot be read") {
		t.Error("the skipped channel was not logged")
	}
	// The DM with Slackbot is not even asked for (Phase 3 check).
	for _, c := range f.calls {
		if strings.Contains(c, "D0SLACKBOT") {
			t.Errorf("read the DM with Slackbot: %s", c)
		}
	}
}

func TestConversationsStopsOnOtherErrors(t *testing.T) {
	f := &convSlack{convs: []map[string]any{{"id": ch}}, errs: map[string]string{ch: "ratelimited"}}
	x := newConvRun(t, f)
	if err := x.r.Conversations(context.Background(), time.Unix(1797790000, 0), "public_channel", func(events.Post) bool { return false }, nil); err == nil {
		t.Fatal("no error")
	}
}

func TestConversationsNoTypes(t *testing.T) {
	f := &convSlack{}
	x := newConvRun(t, f)
	if err := x.r.Conversations(context.Background(), time.Unix(1797790000, 0), "", func(events.Post) bool { return false }, nil); err != nil || len(f.calls) != 0 {
		t.Errorf("err %v calls %v", err, f.calls)
	}
}

func TestTypes(t *testing.T) {
	for _, c := range []struct {
		scopes []string
		want   string
	}{
		{[]string{"channels:read", "channels:history", "groups:read", "groups:history", "im:read", "im:history"}, "public_channel,private_channel,im"},
		{[]string{"channels:read", "groups:history", "im:read", "im:history"}, "im"},
		{nil, ""},
	} {
		if got := Types(c.scopes); got != c.want {
			t.Errorf("%v: %q", c.scopes, got)
		}
	}
}

type convRun struct {
	r    *Reader
	got  []events.Notice
	logs []string
}

func (x *convRun) logged(sub string) bool {
	for _, l := range x.logs {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func newConvRun(t *testing.T, f *convSlack) *convRun {
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	x := &convRun{}
	clock := time.Unix(1797800000, 0)
	x.r = New(Options{
		Slack:    slackapi.NewReader("xoxb-test-token-0000", slackapi.Options{BaseURL: srv.URL + "/"}),
		Bot:      events.Bot{User: botU, ID: botB},
		Reported: NewReported(),
		Emit:     func(_ context.Context, n events.Notice) error { x.got = append(x.got, n); return nil },
		Now:      func() time.Time { return clock },
		Sleep:    func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil },
		Log:      func(s string) { x.logs = append(x.logs, s) },
	})
	return x
}
