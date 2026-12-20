package tools

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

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
