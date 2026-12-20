package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/mcp/client"
	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/slack-bot-mcp/internal/ratewin"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/writer"
	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

func historyOf(texts map[string][]string) func(map[string]any) string {
	return func(a map[string]any) string {
		var b strings.Builder
		b.WriteString(`{"ok":true,"messages":[`)
		for i, text := range texts[a["channel"].(string)] {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"ts":"17123456%02d.000100","user":"U0TEST01","text":%q}`, 90-i, text)
		}
		b.WriteString(`],"response_metadata":{"next_cursor":""}}`)
		return b.String()
	}
}

// world is a fake workspace for search_joined: channel histories and thread
// replies, newest first, served in pages as Slack does (the parent first on
// every page of replies).
type world struct {
	mu      sync.Mutex
	history map[string][]string // channel → messages
	replies map[string][]string // channel/ts → replies
	parents map[string]string   // channel/ts → the parent message
	endless map[string]bool     // this channel's history never ends
	fail    map[string]string   // "history:C" or "replies:C/ts" → Slack's error, or "ratelimited"
}

func newWorld() *world {
	return &world{history: map[string][]string{}, replies: map[string][]string{}, parents: map[string]string{},
		endless: map[string]bool{}, fail: map[string]string{}}
}

// msg is a message; extra is more JSON fields, such as `"subtype":"x"`.
func msg(ts, user, text string, extra ...string) string {
	fields := []string{fmt.Sprintf(`"ts":%q`, ts), fmt.Sprintf(`"text":%q`, text)}
	if user != "" {
		fields = append(fields, fmt.Sprintf(`"user":%q`, user))
	}
	return "{" + strings.Join(append(fields, extra...), ",") + "}"
}

// thread adds a parent to ch's history with replies, newest first; the
// parent's latest_reply is the newest reply.
func (w *world) thread(ch, ts, text string, replies ...string) {
	latest := ""
	var out []string
	for _, r := range replies {
		rts := strings.SplitN(r, "|", 2)
		if latest == "" {
			latest = rts[0]
		}
		out = append(out, msg(rts[0], "U0TEST02", rts[1], fmt.Sprintf(`"thread_ts":%q`, ts)))
	}
	p := msg(ts, "U0TEST01", text, fmt.Sprintf(`"thread_ts":%q`, ts), fmt.Sprintf(`"latest_reply":%q`, latest), fmt.Sprintf(`"reply_count":%d`, len(replies)))
	w.history[ch] = append(w.history[ch], p)
	w.parents[ch+"/"+ts] = p
	w.replies[ch+"/"+ts] = out
}

func pageArgs(a map[string]any) (limit, offset int) {
	limit, _ = strconv.Atoi(fmt.Sprint(a["limit"]))
	if c, ok := a["cursor"].(string); ok {
		offset, _ = strconv.Atoi(strings.TrimPrefix(c, "o:"))
	}
	return
}

func page(list []string, limit, offset int, first string) string {
	end := min(len(list), offset+limit)
	if offset > len(list) {
		offset = end
	}
	items := list[offset:end]
	if first != "" {
		items = append([]string{first}, items...)
	}
	next := ""
	if end < len(list) {
		next = fmt.Sprintf("o:%d", end)
	}
	return `{"ok":true,"messages":[` + strings.Join(items, ",") + `],"response_metadata":{"next_cursor":"` + next + `"}}`
}

func (w *world) answers() map[string]func(map[string]any) string {
	return map[string]func(map[string]any) string{
		"conversations.history": func(a map[string]any) string {
			w.mu.Lock()
			defer w.mu.Unlock()
			ch := a["channel"].(string)
			if e := w.fail["history:"+ch]; e != "" {
				return failure(e)
			}
			limit, offset := pageArgs(a)
			if w.endless[ch] {
				var items []string
				for i := range limit {
					items = append(items, msg(fmt.Sprintf("1712300000.%06d", 999999-offset-i), "U0TEST09", "filler"))
				}
				return `{"ok":true,"messages":[` + strings.Join(items, ",") + fmt.Sprintf(`],"response_metadata":{"next_cursor":"o:%d"}}`, offset+limit)
			}
			return page(w.history[ch], limit, offset, "")
		},
		"conversations.replies": func(a map[string]any) string {
			w.mu.Lock()
			defer w.mu.Unlock()
			key := a["channel"].(string) + "/" + a["ts"].(string)
			if e := w.fail["replies:"+key]; e != "" {
				return failure(e)
			}
			limit, offset := pageArgs(a)
			return page(w.replies[key], limit, offset, w.parents[key])
		},
	}
}

func failure(e string) string {
	if e == "ratelimited" {
		return e
	}
	return fmt.Sprintf(`{"ok":false,"error":%q}`, e)
}

func (w *world) fake() *fakeSlack {
	return &fakeSlack{answers: w.answers(), status: map[string]int{"ratelimited": http.StatusTooManyRequests}}
}

// openGate opens a server whose reads go through gate.
func openGate(t *testing.T, f *fakeSlack, scopes []string, gate func(context.Context, string) error) *client.Client {
	srv := f.serve(t)
	opts := slackapi.Options{BaseURL: srv.URL, Sleep: func(context.Context, time.Duration) error { return nil }, Gate: gate}
	return tooltest.Open(t, func(t testing.TB) *mcptool.Server {
		s, err := mcptool.New(mcptool.Info{Name: "slack-bot-mcp", Version: "test", Instructions: Instructions}, mcptool.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := Register(s, Slack{Read: slackapi.NewReader(token, opts), Write: writer.New(token, opts)}, scopes); err != nil {
			t.Fatal(err)
		}
		return s
	})
}

func searchOK(t *testing.T, c *client.Client, args string) joinedResult {
	t.Helper()
	var out joinedResult
	result(t, tooltest.Call(t, c, "search_joined", args), &out)
	return out
}

func tsList(ms []foundMessage) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Channel+":"+m.TS)
	}
	return strings.Join(out, ",")
}

// ts gives the n-th newest timestamp within the last days (tests use
// strictly ordered strings).
func ts(n int) string { return fmt.Sprintf("%d.%06d", tsBase-int64(n), 0) }

var tsBase = time.Now().Unix()

// search_joined matches case-insensitively, newest first across channels,
// and reads only the kinds it may both list and read (design §3.4).
func TestSearchJoined(t *testing.T) {
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"users.conversations": func(map[string]any) string {
			return `{"ok":true,"channels":[{"id":"C0TEST01"},{"id":"D0TEST02","is_im":true,"user":"U0TEST01"},{"id":"bad id"},{"id":"D0SLACKBOT","is_im":true,"user":"USLACKBOT"}],"response_metadata":{"next_cursor":""}}`
		},
		"conversations.history": historyOf(map[string][]string{
			"C0TEST01": {"nothing here", "ÄRGER im Büro"},
			"D0TEST02": {"ärger again", "other"},
		}),
	}}
	c := open(t, f, all)
	out := searchOK(t, c, `{"query":"äRGER"}`)
	if len(out.Messages) != 2 || out.Messages[0].Channel != "D0TEST02" || out.Messages[1].Channel != "C0TEST01" {
		t.Fatalf("found %+v", out.Messages)
	}
	if out.Scanned.Channels != 2 || out.Scanned.Messages != 4 || out.Incomplete != nil {
		t.Errorf("scanned %+v incomplete %+v", out.Scanned, out.Incomplete)
	}
	for _, c := range f.calls {
		if c.args["channel"] == "D0SLACKBOT" {
			t.Error("read the DM with Slackbot, which a bot token cannot read")
		}
	}
	if a := f.last(t, "users.conversations"); a["types"] != "public_channel,private_channel,im" {
		t.Errorf("listed %v", a["types"])
	}
	// oldest is days (7 by default) back from now.
	if a := f.last(t, "conversations.history"); a["oldest"] == nil {
		t.Errorf("history without oldest: %v", a)
	} else if o, _ := strconv.ParseFloat(a["oldest"].(string), 64); time.Since(time.Unix(int64(o), 0)) < 7*24*time.Hour-time.Minute || time.Since(time.Unix(int64(o), 0)) > 7*24*time.Hour+time.Minute {
		t.Errorf("oldest %v is not 7 days back", a["oldest"])
	}

	// Named channels skip the listing; limit cuts the matches.
	before := f.count("users.conversations")
	out = searchOK(t, c, `{"query":"ärger","channels":["C0TEST01","D0TEST02"],"limit":1,"days":30}`)
	if f.count("users.conversations") != before || len(out.Messages) != 1 {
		t.Errorf("listed again, or %d messages", len(out.Messages))
	}

	// Only the kinds whose read and history permissions are both there.
	c = open(t, f, []string{"channels:read", "channels:history", "im:history"})
	searchOK(t, c, `{"query":"x"}`)
	if a := f.last(t, "users.conversations"); a["types"] != "public_channel" {
		t.Errorf("listed %v", a["types"])
	}

	for _, args := range []string{
		`{}`,
		`{"query":""}`,
		`{"query":"` + strings.Repeat("a", MaxQueryJoined+1) + `"}`,
		`{"user":"nobody"}`,
		`{"query":"a","days":31}`,
		`{"query":"a","limit":101}`,
		`{"query":"a","max_seconds":9}`,
		`{"query":"a","max_seconds":601}`,
		`{"query":"a","channels":["nope"]}`,
		`{"query":"a","channels":[` + strings.Repeat(`"C0TEST01",`, MaxSearchChannels) + `"C0TEST01"]}`,
	} {
		toolError(t, tooltest.Call(t, c, "search_joined", args), toolerr.CodeInvalidArguments)
	}
}

// Thread replies are found; replies are read newest first, without oldest;
// a parent is a message with thread_ts == ts and a latest_reply; the parent
// on each page of replies is neither matched nor counted; a reply sent also
// to the channel is counted once; equal ts are ordered by channel (§3.4).
func TestSearchJoinedThreads(t *testing.T) {
	w := newWorld()
	w.thread("C0TEST01", ts(100), "parent words", ts(10)+"|the reply has words", ts(20)+"|nothing")
	// A message with thread_ts == ts but no latest_reply is not a parent.
	w.history["C0TEST01"] = append(w.history["C0TEST01"], msg(ts(110), "U0TEST01", "no replies", fmt.Sprintf(`"thread_ts":%q`, ts(110))))
	// A reply sent also to the channel: in the history and in the thread.
	bc := msg(ts(5), "U0TEST02", "broadcast words", fmt.Sprintf(`"thread_ts":%q`, ts(200)), `"subtype":"thread_broadcast"`)
	w.thread("C0TEST02", ts(200), "other parent", ts(5)+"|broadcast words")
	w.replies["C0TEST02/"+ts(200)] = []string{bc}
	w.history["C0TEST02"] = append([]string{bc}, w.history["C0TEST02"]...)
	// The same ts in two channels.
	w.history["C0TEST03"] = []string{msg(ts(10), "U0TEST01", "same time words")}
	f := w.fake()
	c := open(t, f, all)
	out := searchOK(t, c, `{"query":"words","channels":["C0TEST01","C0TEST02","C0TEST03"]}`)
	want := strings.Join([]string{"C0TEST02:" + ts(5), "C0TEST01:" + ts(10), "C0TEST03:" + ts(10), "C0TEST01:" + ts(100)}, ",")
	if got := tsList(out.Messages); got != want {
		t.Fatalf("found %s\nwant  %s", got, want)
	}
	if out.Messages[1].ThreadTS == out.Messages[1].TS {
		t.Error("a reply is told by thread_ts != ts")
	}
	if out.Incomplete != nil || out.Note != "" {
		t.Errorf("incomplete %+v note %q", out.Incomplete, out.Note)
	}
	if out.Scanned != (scanned{Channels: 3, Threads: 2, Messages: 5 + 3}) {
		t.Errorf("scanned %+v", out.Scanned)
	}
	for _, cl := range f.calls {
		if cl.method != "conversations.replies" {
			continue
		}
		if _, ok := cl.args["oldest"]; ok {
			t.Errorf("replies read with oldest: %v", cl.args)
		}
		if cl.args["ts"] == ts(110) {
			t.Error("read the thread of a message without latest_reply")
		}
	}
	// Threads are read newest latest_reply first.
	var order []string
	for _, cl := range f.calls {
		if cl.method == "conversations.replies" {
			order = append(order, cl.args["channel"].(string))
		}
	}
	if strings.Join(order, ",") != "C0TEST02,C0TEST01" {
		t.Errorf("threads read in order %v", order)
	}
}

// A channel is read to the end of the range even when limit matches are
// already found: an older parent may hold newer replies (§3.4 step 1).
func TestSearchJoinedNoStopAtLimitInAChannel(t *testing.T) {
	w := newWorld()
	for i := range 250 {
		w.history["C0TEST01"] = append(w.history["C0TEST01"], msg(ts(100+i), "U0TEST01", "words"))
	}
	w.thread("C0TEST01", ts(1000), "old parent", ts(1)+"|newest words")
	f := w.fake()
	out := searchOK(t, open(t, f, all), `{"query":"words","channels":["C0TEST01"],"limit":1}`)
	if tsList(out.Messages) != "C0TEST01:"+ts(1) {
		t.Fatalf("found %s", tsList(out.Messages))
	}
	if f.count("conversations.history") != 2 {
		t.Errorf("%d history pages", f.count("conversations.history"))
	}
}

// The early end: when the limit-th match is newer than the next thread's
// latest reply, the rest are not read, and the result is complete; it comes
// before the call bound even when both apply at once (§3.4 step 3).
func TestSearchJoinedEarlyEnd(t *testing.T) {
	w := newWorld()
	for i := range 30 {
		w.thread("C0TEST01", ts(1000+i), "parent", ts(10+i)+"|words")
	}
	f := w.fake()
	// The default max_seconds allows 30 calls: 1 history page and 29 threads.
	out := searchOK(t, open(t, f, all), `{"query":"words","channels":["C0TEST01"],"limit":29}`)
	if out.Incomplete != nil {
		t.Fatalf("incomplete %+v", out.Incomplete)
	}
	if n := f.count("conversations.replies"); n != 29 {
		t.Fatalf("%d threads read, want 29", n)
	}
	if len(out.Messages) != 29 || out.Messages[28].TS != ts(38) {
		t.Fatalf("found %d, last %s", len(out.Messages), out.Messages[len(out.Messages)-1].TS)
	}
	// With limit 1, the first thread is enough.
	f.calls = nil
	out = searchOK(t, open(t, f, all), `{"query":"words","channels":["C0TEST01"],"limit":1}`)
	if f.count("conversations.replies") != 1 || out.Incomplete != nil {
		t.Fatalf("%d threads read, incomplete %+v", f.count("conversations.replies"), out.Incomplete)
	}
}

// user keeps that person's posts, leaving out notices and posts with only
// bot_id; with query, both must match (§3.4).
func TestSearchJoinedUser(t *testing.T) {
	w := newWorld()
	w.history["C0TEST01"] = []string{
		msg(ts(1), "U0TEST05", "hello words"),
		msg(ts(2), "U0TEST05", "joined", `"subtype":"channel_join"`),
		msg(ts(3), "U0TEST05", "set the topic", `"subtype":"channel_topic"`),
		msg(ts(4), "U0TEST05", "pinned", `"subtype":"pinned_item"`),
		msg(ts(5), "U0TEST05", "a file", `"subtype":"file_share"`),
		msg(ts(6), "", "from a webhook", `"bot_id":"B0TEST01"`),
		msg(ts(7), "U0TEST06", "someone else words"),
		msg(ts(8), "U0TEST05", "other text"),
	}
	c := open(t, w.fake(), all)
	out := searchOK(t, c, `{"user":"U0TEST05","channels":["C0TEST01"]}`)
	want := "C0TEST01:" + ts(1) + ",C0TEST01:" + ts(5) + ",C0TEST01:" + ts(8)
	if got := tsList(out.Messages); got != want {
		t.Fatalf("user only: %s, want %s", got, want)
	}
	out = searchOK(t, c, `{"user":"U0TEST05","query":"words","channels":["C0TEST01"]}`)
	if got := tsList(out.Messages); got != "C0TEST01:"+ts(1) {
		t.Fatalf("user and query: %s", got)
	}
}

// The channel stage moves on at half the call bound; incomplete stays even
// when the thread stage then finishes (§3.4).
func TestSearchJoinedChannelStageHalf(t *testing.T) {
	w := newWorld()
	w.thread("C0TEST01", ts(100), "parent", ts(1)+"|words")
	w.endless["C0TEST02"] = true
	f := w.fake()
	out := searchOK(t, open(t, f, all), `{"query":"words","channels":["C0TEST01","C0TEST02","C0TEST03"]}`)
	inc := out.Incomplete
	if inc == nil || inc.Reason != "call_cap" || strings.Join(inc.ChannelsUnread, ",") != "C0TEST02,C0TEST03" || inc.ChannelsUnreadTotal != 2 || len(inc.ThreadsUnread) != 0 {
		t.Fatalf("incomplete %+v", inc)
	}
	if h := f.count("conversations.history"); h != searchCallCap(50)/2 {
		t.Errorf("%d history calls, want %d", h, searchCallCap(50)/2)
	}
	if tsList(out.Messages) != "C0TEST01:"+ts(1) || out.Scanned.Threads != 1 {
		t.Errorf("found %s, scanned %+v", tsList(out.Messages), out.Scanned)
	}
	// An early end does not take incomplete away.
	w.thread("C0TEST01", ts(200), "older", ts(150)+"|words")
	out = searchOK(t, open(t, f, all), `{"query":"words","channels":["C0TEST01","C0TEST02"],"limit":1}`)
	if out.Incomplete == nil || out.Incomplete.Reason != "call_cap" {
		t.Fatalf("incomplete %+v after an early end", out.Incomplete)
	}
}

// The thread stage reaches the call bound: the threads not read are listed
// newest latest_reply first, up to 50, with their total (§3.4).
func TestSearchJoinedThreadStageBound(t *testing.T) {
	w := newWorld()
	for i := range 100 {
		w.thread("C0TEST01", ts(1000+i), "parent", ts(10+i)+"|nothing")
	}
	f := w.fake()
	out := searchOK(t, open(t, f, all), `{"query":"words","channels":["C0TEST01"]}`)
	inc := out.Incomplete
	if inc == nil || inc.Reason != "call_cap" || inc.ThreadsUnreadTotal != 71 || len(inc.ThreadsUnread) != MaxUnreadListed {
		t.Fatalf("incomplete %+v", inc)
	}
	if inc.ThreadsUnread[0].ThreadTS != ts(1029) || inc.ThreadsUnread[1].ThreadTS != ts(1030) || len(inc.ChannelsUnread) != 0 {
		t.Errorf("unread %v… channels %v", inc.ThreadsUnread[:2], inc.ChannelsUnread)
	}
	if out.Scanned.Threads != 29 || f.count("conversations.replies") != 29 {
		t.Errorf("scanned %+v", out.Scanned)
	}

	// A longer max_seconds raises the call bound.
	f.calls = nil
	out = searchOK(t, open(t, f, all), `{"query":"words","channels":["C0TEST01"],"max_seconds":300}`)
	if out.Incomplete != nil || f.count("conversations.replies") != 100 {
		t.Fatalf("incomplete %+v, %d threads", out.Incomplete, f.count("conversations.replies"))
	}
}

// The message bound: the channel stage stops at half of it.
func TestSearchJoinedMessageBound(t *testing.T) {
	w := newWorld()
	w.endless["C0TEST01"] = true
	out := searchOK(t, open(t, w.fake(), all), `{"query":"words","channels":["C0TEST01"],"max_seconds":600}`)
	if out.Incomplete == nil || out.Incomplete.Reason != "message_cap" || out.Scanned.Messages != MaxSearchMessages/2 {
		t.Fatalf("incomplete %+v scanned %+v", out.Incomplete, out.Scanned)
	}
}

// channels_unread lists at most 50, with the total.
func TestSearchJoinedChannelsUnreadBound(t *testing.T) {
	w := newWorld()
	w.endless["C0TEST00"] = true
	var list []string
	for i := range 60 {
		list = append(list, fmt.Sprintf(`{"id":"C0TEST%02d"}`, i))
	}
	f := w.fake()
	f.answers["users.conversations"] = func(map[string]any) string {
		return `{"ok":true,"channels":[` + strings.Join(list, ",") + `],"response_metadata":{"next_cursor":""}}`
	}
	out := searchOK(t, open(t, f, all), `{"query":"words"}`)
	if out.Incomplete == nil || out.Incomplete.ChannelsUnreadTotal != 60 || len(out.Incomplete.ChannelsUnread) != MaxUnreadListed {
		t.Fatalf("incomplete %+v", out.Incomplete)
	}
}

// A rate limit ends the call in either stage, with the matches so far.
func TestSearchJoinedRateLimit(t *testing.T) {
	w := newWorld()
	w.thread("C0TEST01", ts(100), "parent words", ts(1)+"|reply words")
	w.fail["history:C0TEST02"] = "ratelimited"
	f := w.fake()
	c := open(t, f, all)
	out := searchOK(t, c, `{"query":"words","channels":["C0TEST01","C0TEST02"]}`)
	inc := out.Incomplete
	if inc == nil || inc.Reason != "rate_limited" || strings.Join(inc.ChannelsUnread, ",") != "C0TEST02" || len(inc.ThreadsUnread) != 1 || f.count("conversations.replies") != 0 {
		t.Fatalf("channel stage: incomplete %+v, %d threads read", inc, f.count("conversations.replies"))
	}
	if tsList(out.Messages) != "C0TEST01:"+ts(100) {
		t.Errorf("found %s", tsList(out.Messages))
	}
	delete(w.fail, "history:C0TEST02")
	w.fail["replies:C0TEST01/"+ts(100)] = "ratelimited"
	out = searchOK(t, c, `{"query":"words","channels":["C0TEST01","C0TEST02"]}`)
	if out.Incomplete == nil || out.Incomplete.Reason != "rate_limited" || len(out.Incomplete.ThreadsUnread) != 1 {
		t.Fatalf("thread stage: incomplete %+v", out.Incomplete)
	}
}

// Only thread_not_found, channel_not_found and not_in_channel skip a thread;
// any other error is an error (§3.4).
func TestSearchJoinedSkippedThreads(t *testing.T) {
	w := newWorld()
	w.thread("C0TEST01", ts(100), "a", ts(1)+"|words")
	w.thread("C0TEST01", ts(200), "b", ts(2)+"|words")
	w.thread("C0TEST01", ts(300), "c", ts(3)+"|words")
	w.fail["replies:C0TEST01/"+ts(100)] = "thread_not_found"
	w.fail["replies:C0TEST01/"+ts(200)] = "not_in_channel"
	w.thread("C0TEST01", ts(400), "d", ts(4)+"|words")
	w.fail["replies:C0TEST01/"+ts(400)] = "channel_not_found"
	c := open(t, w.fake(), all)
	out := searchOK(t, c, `{"query":"words","channels":["C0TEST01"]}`)
	if tsList(out.Messages) != "C0TEST01:"+ts(3) || out.Incomplete != nil || !strings.Contains(out.Note, "3 threads") {
		t.Fatalf("found %s incomplete %+v note %q", tsList(out.Messages), out.Incomplete, out.Note)
	}
	w.fail["replies:C0TEST01/"+ts(300)] = "fatal_error"
	toolError(t, tooltest.Call(t, c, "search_joined", `{"query":"words","channels":["C0TEST01"]}`), toolerr.CodeSlackError)
}

// The tool's own deadline, met in a window or 429 wait it does not make,
// stops with time_cap and the matches so far (§3.4).
func TestSearchJoinedTimeCap(t *testing.T) {
	w := newWorld()
	w.thread("C0TEST01", ts(100), "parent words", ts(1)+"|reply words")
	var mu sync.Mutex
	n := 0
	gate := func(ctx context.Context, method string) error {
		mu.Lock()
		defer mu.Unlock()
		n++
		if method == "conversations.replies" {
			return ratewin.ErrDeadline
		}
		return nil
	}
	out := searchOK(t, openGate(t, w.fake(), all, gate), `{"query":"words","channels":["C0TEST01"]}`)
	if out.Incomplete == nil || out.Incomplete.Reason != "time_cap" || len(out.Incomplete.ThreadsUnread) != 1 || tsList(out.Messages) != "C0TEST01:"+ts(100) {
		t.Fatalf("incomplete %+v found %s", out.Incomplete, tsList(out.Messages))
	}
}

// When the caller's ctx ends, the search returns an error, not a result.
func TestSearchJoinedCallerGone(t *testing.T) {
	w := newWorld()
	w.history["C0TEST01"] = []string{msg(ts(1), "U0TEST01", "words")}
	srv := w.fake().serve(t)
	h := &handlers{slack: Slack{Read: slackapi.NewReader(token, slackapi.Options{BaseURL: srv.URL})}, scopes: scopeSet(all)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	q := "words"
	if _, err := h.searchJoined(ctx, joinedArgs{Query: &q, Channels: []string{"C0TEST01"}}); err == nil {
		t.Fatal("no error after the caller's ctx ended")
	}
}

// search_joined's calls are of the Search class, so they wait once 30 are in
// the window while the other tools still pass (§2.2).
func TestSearchJoinedWindowClass(t *testing.T) {
	clock := &recordingClock{now: time.Now()}
	gate := ratewin.NewGate(clock.clock())
	search := ratewin.WithClass(context.Background(), ratewin.Search)
	for range ratewin.SearchLimit {
		if err := gate.Wait(search, "conversations.history"); err != nil {
			t.Fatal(err)
		}
	}
	w := newWorld()
	w.history["C0TEST01"] = []string{msg(ts(1), "U0TEST01", "words")}
	c := openGate(t, w.fake(), all, gate.Wait)
	var page messageList
	result(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01"}`), &page)
	if clock.count() != 0 {
		t.Fatalf("read_channel waited: %v", clock.waits)
	}
	searchOK(t, c, `{"query":"words","channels":["C0TEST01"],"max_seconds":120}`)
	if clock.count() != 1 {
		t.Fatalf("search_joined waited %d times, want 1", clock.count())
	}
}

type recordingClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func (c *recordingClock) clock() ratewin.Clock {
	return ratewin.Clock{
		Now: func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now },
		Sleep: func(_ context.Context, d time.Duration) error {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.waits = append(c.waits, d)
			return nil
		},
	}
}

func (c *recordingClock) count() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.waits) }

// The other tools use the same window: their reads go through the gate, and
// a wait past the deadline is rate_limited (§2.2).
func TestOtherToolsUseTheWindow(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	refuse := false
	gate := func(_ context.Context, method string) error {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, method)
		if refuse {
			return ratewin.ErrDeadline
		}
		return nil
	}
	w := newWorld()
	w.thread("C0TEST01", ts(100), "parent", ts(1)+"|reply")
	f := w.fake()
	f.answers["chat.postMessage"] = func(map[string]any) string { return `{"ok":true,"channel":"C0TEST01","ts":"1712345678.000300"}` }
	c := openGate(t, f, all, gate)
	tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01"}`)
	tooltest.Call(t, c, "read_thread", `{"channel":"C0TEST01","thread_ts":"`+ts(100)+`"}`)
	tooltest.Call(t, c, "post_message", `{"channel":"C0TEST01","text":"hi","thread_ts":"`+ts(100)+`"}`)
	mu.Lock()
	got := strings.Join(seen, ",")
	refuse = true
	mu.Unlock()
	if got != "conversations.history,conversations.replies,conversations.replies,chat.postMessage" {
		t.Fatalf("gated %s", got)
	}
	toolError(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01"}`), toolerr.CodeRateLimited)
}

// A channel named twice is read once and counted once.
func TestSearchJoinedDuplicateChannels(t *testing.T) {
	w := newWorld()
	w.thread("C0TEST01", ts(100), "parent", ts(1)+"|words")
	f := w.fake()
	out := searchOK(t, open(t, f, all), `{"query":"words","channels":["C0TEST01","C0TEST01"]}`)
	if f.count("conversations.history") != 1 || f.count("conversations.replies") != 1 || out.Scanned != (scanned{Channels: 1, Threads: 1, Messages: 2}) {
		t.Fatalf("%d history, %d replies, scanned %+v", f.count("conversations.history"), f.count("conversations.replies"), out.Scanned)
	}
}

// The caller giving up during a call to Slack is an error, though the
// tool's own contexts end with it (§3.4).
func TestSearchJoinedCallerGoneDuringACall(t *testing.T) {
	w := newWorld()
	w.history["C0TEST01"] = []string{msg(ts(1), "U0TEST01", "words")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := w.fake()
	hist := f.answers["conversations.history"]
	f.answers["conversations.history"] = func(a map[string]any) string {
		cancel()
		time.Sleep(50 * time.Millisecond) // the client sees its ctx end
		return hist(a)
	}
	srv := f.serve(t)
	h := &handlers{slack: Slack{Read: slackapi.NewReader(token, slackapi.Options{BaseURL: srv.URL})}, scopes: scopeSet(all)}
	q := "words"
	out, err := h.searchJoined(ctx, joinedArgs{Query: &q, Channels: []string{"C0TEST01"}})
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("err %v, result %+v", err, out)
	}
}

// blockUntilDone is a gate's wait for its ctx to end, failing the test
// rather than hanging when no bound ends it.
func blockUntilDone(t *testing.T, ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Second):
		t.Error("no bound ended the wait")
		return context.DeadlineExceeded
	}
}

// The tool's own time: the channel stage moves on at half of max_seconds,
// and the thread stage stops at all of it, with time_cap (§3.4). The
// deadlines are read from the calls' contexts, not from the clock.
func TestSearchJoinedOwnTime(t *testing.T) {
	old := searchSecond
	searchSecond = 100 * time.Millisecond // max_seconds 10: 0.5 s, then 1 s
	t.Cleanup(func() { searchSecond = old })
	w := newWorld()
	w.thread("C0TEST01", ts(100), "parent", ts(1)+"|reply words")
	w.history["C0TEST02"] = []string{msg(ts(2), "U0TEST01", "words")}
	var mu sync.Mutex
	n := 0
	var historyDL, repliesDL time.Time
	blockReplies := false
	gate := func(ctx context.Context, method string) error {
		mu.Lock()
		dl, _ := ctx.Deadline()
		block := false
		switch method {
		case "conversations.history":
			n++
			if n == 2 { // C0TEST02's
				historyDL, block = dl, true
			}
		case "conversations.replies":
			repliesDL, block = dl, blockReplies
		}
		mu.Unlock()
		if block {
			return blockUntilDone(t, ctx)
		}
		return nil
	}
	f := w.fake()
	out := searchOK(t, openGate(t, f, all, gate), `{"query":"words","channels":["C0TEST01","C0TEST02"],"max_seconds":10}`)
	if out.Incomplete == nil || out.Incomplete.Reason != "time_cap" || strings.Join(out.Incomplete.ChannelsUnread, ",") != "C0TEST02" || len(out.Incomplete.ThreadsUnread) != 0 {
		t.Fatalf("half: incomplete %+v", out.Incomplete)
	}
	if tsList(out.Messages) != "C0TEST01:"+ts(1) {
		t.Errorf("the thread stage did not run after half the time: found %s", tsList(out.Messages))
	}
	if d := repliesDL.Sub(historyDL); d < 450*time.Millisecond || d > 550*time.Millisecond {
		t.Errorf("the thread stage's deadline is %v after the channel stage's, want half of max_seconds", d)
	}

	// The thread stage stops at all of max_seconds.
	mu.Lock()
	n, blockReplies = 0, true
	mu.Unlock()
	out = searchOK(t, openGate(t, f, all, gate), `{"query":"words","channels":["C0TEST01"],"max_seconds":10}`)
	if out.Incomplete == nil || out.Incomplete.Reason != "time_cap" || len(out.Incomplete.ThreadsUnread) != 1 {
		t.Fatalf("all: incomplete %+v", out.Incomplete)
	}
}

// Between two pages of the channel list, the caller gone is an error, not
// time_cap (the half deadline ends with the caller's ctx).
func TestListPageCallerGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &joinedSearch{caller: ctx, callCap: 30}
	_, err := s.listPage(ctx)(slackapi.ConversationsHistory, nil)
	var ec errCap
	if err == nil || errors.As(err, &ec) {
		t.Fatalf("err %v", err)
	}
}

// The caller giving up while the channels are listed is an error too.
func TestSearchJoinedCallerGoneWhileListing(t *testing.T) {
	w := newWorld()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := w.fake()
	f.answers["users.conversations"] = func(map[string]any) string {
		cancel()
		return `{"ok":true,"channels":[{"id":"C0TEST01"}],"response_metadata":{"next_cursor":"bmV4dA=="}}`
	}
	srv := f.serve(t)
	h := &handlers{slack: Slack{Read: slackapi.NewReader(token, slackapi.Options{BaseURL: srv.URL})}, scopes: scopeSet(all)}
	q := "words"
	out, err := h.searchJoined(ctx, joinedArgs{Query: &q})
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("err %v, result %+v", err, out)
	}
}

// A wait refused at the caller's deadline, earlier than the tool's own, is
// the caller's: an error, not time_cap (§2.2).
func TestSearchJoinedCallersDeadline(t *testing.T) {
	w := newWorld()
	w.history["C0TEST01"] = []string{msg(ts(1), "U0TEST01", "words")}
	srv := w.fake().serve(t)
	gate := func(context.Context, string) error { return ratewin.ErrDeadline }
	h := &handlers{slack: Slack{Read: slackapi.NewReader(token, slackapi.Options{BaseURL: srv.URL, Gate: gate})}, scopes: scopeSet(all)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	q := "words"
	if out, err := h.searchJoined(ctx, joinedArgs{Query: &q, Channels: []string{"C0TEST01"}}); err == nil {
		t.Fatalf("a result: %+v", out)
	}
	// With no deadline from the caller (as MCP calls come), it is time_cap.
	out, err := h.searchJoined(context.Background(), joinedArgs{Query: &q, Channels: []string{"C0TEST01"}})
	if err != nil || out.(joinedResult).Incomplete == nil || out.(joinedResult).Incomplete.Reason != "time_cap" {
		t.Fatalf("no deadline: err %v out %+v", err, out)
	}
	// With the caller's deadline after the tool's own, it is time_cap.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel2()
	out, err = h.searchJoined(ctx2, joinedArgs{Query: &q, Channels: []string{"C0TEST01"}})
	if err != nil || out.(joinedResult).Incomplete == nil || out.(joinedResult).Incomplete.Reason != "time_cap" {
		t.Fatalf("err %v out %+v", err, out)
	}
}

// A listed channel that cannot be read is skipped with a note, and not
// counted as scanned; a bound met while listing says no channel was
// searched.
func TestSearchJoinedChannelsSkippedAndListCut(t *testing.T) {
	w := newWorld()
	w.history["C0TEST01"] = []string{msg(ts(1), "U0TEST01", "words")}
	w.fail["history:C0TEST02"] = "not_in_channel"
	f := w.fake()
	f.answers["users.conversations"] = func(map[string]any) string {
		return `{"ok":true,"channels":[{"id":"C0TEST01"},{"id":"C0TEST02"}],"response_metadata":{"next_cursor":""}}`
	}
	out := searchOK(t, open(t, f, all), `{"query":"words"}`)
	if out.Scanned.Channels != 1 || out.Incomplete != nil || !strings.Contains(out.Note, "1 channels could not be read") {
		t.Fatalf("scanned %+v incomplete %+v note %q", out.Scanned, out.Incomplete, out.Note)
	}
	f.answers["users.conversations"] = func(map[string]any) string { return "ratelimited" }
	out = searchOK(t, open(t, f, all), `{"query":"words"}`)
	if out.Incomplete == nil || out.Incomplete.Reason != "rate_limited" || !strings.Contains(out.Note, "no channel was searched") {
		t.Fatalf("list cut: incomplete %+v note %q", out.Incomplete, out.Note)
	}
}
