package tools

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool/tooltest"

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
	var out joinedResult
	result(t, tooltest.Call(t, c, "search_joined", `{"query":"äRGER"}`), &out)
	if len(out.Messages) != 2 || out.Messages[0].Channel != "D0TEST02" || out.Messages[1].Channel != "C0TEST01" {
		t.Fatalf("found %+v", out.Messages)
	}
	if out.Messages[0].TS <= out.Messages[1].TS {
		t.Errorf("not newest first: %s %s", out.Messages[0].TS, out.Messages[1].TS)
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
	if a := f.last(t, "conversations.history"); a["oldest"] == nil || a["oldest"] == "" {
		t.Errorf("history without oldest: %v", a)
	}

	// Named channels skip the listing; limit cuts the matches.
	before := f.count("users.conversations")
	result(t, tooltest.Call(t, c, "search_joined", `{"query":"ärger","channels":["C0TEST01","D0TEST02"],"limit":1,"days":30}`), &out)
	if f.count("users.conversations") != before || len(out.Messages) != 1 {
		t.Errorf("listed again, or %d messages", len(out.Messages))
	}

	// Only the kinds whose read and history permissions are both there.
	c = open(t, f, []string{"channels:read", "channels:history", "im:history"})
	result(t, tooltest.Call(t, c, "search_joined", `{"query":"x"}`), &out)
	if a := f.last(t, "users.conversations"); a["types"] != "public_channel" {
		t.Errorf("listed %v", a["types"])
	}

	for _, args := range []string{
		`{"query":""}`,
		`{"query":"` + strings.Repeat("a", MaxQueryJoined+1) + `"}`,
		`{"query":"a","days":31}`,
		`{"query":"a","limit":101}`,
		`{"query":"a","channels":["nope"]}`,
		`{"query":"a","channels":[` + strings.Repeat(`"C0TEST01",`, MaxSearchChannels) + `"C0TEST01"]}`,
	} {
		toolError(t, tooltest.Call(t, c, "search_joined", args), toolerr.CodeInvalidArguments)
	}
}

// The bounds: 40 calls, 5,000 messages, and a rate limit stop the search and
// name what was not read (design §3.4).
func TestSearchJoinedBounds(t *testing.T) {
	page := func(n int) string {
		var b strings.Builder
		b.WriteString(`{"ok":true,"messages":[`)
		for i := range n {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"ts":"1712345678.%06d","text":"x"}`, i)
		}
		b.WriteString(`],"response_metadata":{"next_cursor":"bW9yZQ=="}}`)
		return b.String()
	}
	n := 1
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"conversations.history": func(map[string]any) string { return page(n) },
	}}
	c := open(t, f, all)
	var out joinedResult
	result(t, tooltest.Call(t, c, "search_joined", `{"query":"nothing","channels":["C0TEST01","C0TEST02"]}`), &out)
	if out.Incomplete == nil || out.Incomplete.Reason != "call_cap" || strings.Join(out.Incomplete.ChannelsUnread, ",") != "C0TEST01,C0TEST02" {
		t.Fatalf("incomplete %+v", out.Incomplete)
	}
	if got := f.count("conversations.history"); got != MaxSearchCalls {
		t.Errorf("%d calls", got)
	}

	n = 200
	f.calls = nil
	result(t, tooltest.Call(t, c, "search_joined", `{"query":"nothing","channels":["C0TEST01"]}`), &out)
	if out.Incomplete == nil || out.Incomplete.Reason != "message_cap" || out.Scanned.Messages != MaxSearchMessages {
		t.Fatalf("incomplete %+v scanned %+v", out.Incomplete, out.Scanned)
	}

	// A rate limit after the first channel names only the second.
	f.answers["conversations.history"] = func(a map[string]any) string {
		if a["channel"] == "C0TEST02" {
			return "ratelimited"
		}
		return historyOf(map[string][]string{"C0TEST01": {"nothing"}})(a)
	}
	f.status = map[string]int{"ratelimited": http.StatusTooManyRequests}
	result(t, tooltest.Call(t, c, "search_joined", `{"query":"nothing","channels":["C0TEST01","C0TEST02"]}`), &out)
	if out.Incomplete == nil || out.Incomplete.Reason != "rate_limited" || strings.Join(out.Incomplete.ChannelsUnread, ",") != "C0TEST02" || len(out.Messages) != 1 {
		t.Fatalf("incomplete %+v messages %d", out.Incomplete, len(out.Messages))
	}
}

// search_slack passes the action_token and query, keeps well-shaped results
// in read_channel's bounds, and names an expired token (design §3.4).
func TestSearchSlack(t *testing.T) {
	long := strings.Repeat("字", MaxText+5)
	answer := fmt.Sprintf(`{"ok":true,"results":{"messages":[
		{"channel_id":"C0TEST01","message_ts":"1712345678.000100","author_user_id":"U0TEST01","content":"found it","permalink":"https://example.slack.com/archives/C0TEST01/p1712345678000100"},
		{"channel_id":"C0TEST02","message_ts":"1712345678.000200","author_user_id":"not a user","content":%q},
		{"channel_id":"nope","message_ts":"1712345678.000300","content":"dropped"}]}}`, long)
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"assistant.search.context": func(map[string]any) string { return answer },
	}}
	c := open(t, f, all)
	var out slackSearchResult
	result(t, tooltest.Call(t, c, "search_slack", `{"action_token":"abc.DEF.123","query":"in:#general report"}`), &out)
	if len(out.Messages) != 2 {
		t.Fatalf("messages %+v", out.Messages)
	}
	m := out.Messages[0]
	if m.Channel != "C0TEST01" || m.TS != "1712345678.000100" || m.User != "U0TEST01" || m.Text != "found it" || !strings.HasPrefix(m.Permalink, "https://") {
		t.Errorf("first %+v", m)
	}
	if m := out.Messages[1]; m.User != "" || !m.TextTruncated || m.TextLength != MaxText+5 || out.Note == "" {
		t.Errorf("second %+v note %q", m, out.Note)
	}
	if a := f.last(t, "assistant.search.context"); a["action_token"] != "abc.DEF.123" || a["query"] != "in:#general report" || len(a) != 2 {
		t.Errorf("sent %v", a)
	}

	answer = `{"ok":false,"error":"invalid_action_token"}`
	e := toolError(t, tooltest.Call(t, c, "search_slack", `{"action_token":"abc","query":"x"}`), toolerr.CodeActionTokenGone)
	if !strings.Contains(e.Message, "20 to 30 minutes") {
		t.Errorf("%+v", e)
	}
	for _, args := range []string{
		`{"action_token":"","query":"x"}`,
		`{"action_token":"a b","query":"x"}`,
		`{"action_token":"` + strings.Repeat("a", 257) + `","query":"x"}`,
		`{"action_token":"abc","query":""}`,
		`{"action_token":"abc","query":"` + strings.Repeat("q", MaxQuerySlack+1) + `"}`,
		`{"action_token":"abc","query":"x","channel_types":"im"}`,
	} {
		toolError(t, tooltest.Call(t, c, "search_slack", args), toolerr.CodeInvalidArguments)
	}
}

// limit and cursor (measurement M6): the cursor is tied to its query, a
// limit outside 1-20 is refused, and page_limit_reached ends the pages.
func TestSearchSlackPages(t *testing.T) {
	answer := `{"ok":true,"results":{"messages":[{"channel_id":"C0TEST01","message_ts":"1712345678.000100","content":"a"}]},"response_metadata":{"next_cursor":"c2xhY2stY3Vyc29y"}}`
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"assistant.search.context": func(map[string]any) string { return answer },
	}}
	c := open(t, f, all)
	var out slackSearchResult
	result(t, tooltest.Call(t, c, "search_slack", `{"action_token":"abc","query":"report","limit":2}`), &out)
	if out.NextCursor == "" || out.NextCursor == "c2xhY2stY3Vyc29y" {
		t.Fatalf("cursor %q", out.NextCursor)
	}
	if a := f.last(t, "assistant.search.context"); a["limit"] != "2" || a["cursor"] != nil {
		t.Errorf("sent %v", a)
	}
	// A newer action_token continues the same search.
	result(t, tooltest.Call(t, c, "search_slack", `{"action_token":"newer","query":"report","cursor":"`+out.NextCursor+`"}`), &out)
	if a := f.last(t, "assistant.search.context"); a["cursor"] != "c2xhY2stY3Vyc29y" || a["limit"] != nil {
		t.Errorf("sent %v", a)
	}
	toolError(t, tooltest.Call(t, c, "search_slack", `{"action_token":"abc","query":"other","cursor":"`+out.NextCursor+`"}`), toolerr.CodeInvalidArguments)
	toolError(t, tooltest.Call(t, c, "read_channel", `{"channel":"C0TEST01","cursor":"`+out.NextCursor+`"}`), toolerr.CodeInvalidArguments)
	for _, l := range []string{"0", "21"} {
		toolError(t, tooltest.Call(t, c, "search_slack", `{"action_token":"abc","query":"x","limit":`+l+`}`), toolerr.CodeInvalidArguments)
	}

	answer = `{"ok":true,"page_limit_reached":true,"results":{"messages":[]},"response_metadata":{"next_cursor":"bW9yZQ=="}}`
	out = slackSearchResult{}
	result(t, tooltest.Call(t, c, "search_slack", `{"action_token":"abc","query":"report"}`), &out)
	if out.NextCursor != "" || !strings.Contains(out.Note, "no more pages") {
		t.Errorf("%+v", out)
	}
}

// A kind the bot may read but not list is not searched by default, and the
// result says so (design §3.4).
func TestSearchJoinedUnlisted(t *testing.T) {
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"users.conversations": func(map[string]any) string {
			return `{"ok":true,"channels":[{"id":"G0TEST01"}],"response_metadata":{"next_cursor":""}}`
		},
		"conversations.history": historyOf(map[string][]string{"G0TEST01": {"x"}}),
	}}
	c := open(t, f, []string{"groups:history", "groups:read", "channels:history"})
	var out joinedResult
	result(t, tooltest.Call(t, c, "search_joined", `{"query":"x"}`), &out)
	if !strings.Contains(out.Note, "not searched: public channels") {
		t.Errorf("note %q", out.Note)
	}
	if a := f.last(t, "users.conversations"); a["types"] != "private_channel" {
		t.Errorf("listed %v", a["types"])
	}
}
