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
			return `{"ok":true,"channels":[{"id":"C0TEST01"},{"id":"D0TEST02"},{"id":"bad id"}],"response_metadata":{"next_cursor":""}}`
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
