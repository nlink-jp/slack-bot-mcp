package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/slack-bot-mcp/internal/ratewin"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// people is a fake users.info: an ID's answer, or an error name.
func people(list map[string]string) func(map[string]any) string {
	return func(a map[string]any) string {
		id := a["user"].(string)
		v, ok := list[id]
		if !ok {
			return `{"ok":false,"error":"user_not_found"}`
		}
		if v == "ratelimited" || strings.HasPrefix(v, "{\"ok\":false") {
			return v
		}
		return `{"ok":true,"user":` + v + `}`
	}
}

func person(id, name string, extra ...string) string {
	return "{" + strings.Join(append([]string{fmt.Sprintf(`"id":%q,"name":%q,"profile":{"real_name":"%s Real","display_name":"%s"}`, id, name, name, name)}, extra...), ",") + "}"
}

func membersWorld(members []string, next string) *fakeSlack {
	ids, _ := json.Marshal(members)
	return &fakeSlack{
		answers: map[string]func(map[string]any) string{
			"users.conversations": func(map[string]any) string {
				return `{"ok":true,"channels":[{"id":"C0TEST01"},{"id":"G0TEST02","is_private":true},{"id":"D0TEST03","is_im":true,"user":"U0TEST01"}],"response_metadata":{"next_cursor":""}}`
			},
			"conversations.members": func(map[string]any) string {
				return `{"ok":true,"members":` + string(ids) + `,"response_metadata":{"next_cursor":"` + next + `"}}`
			},
			"users.info": people(map[string]string{
				"U0TEST01":  person("U0TEST01", "pat"),
				"U0TEST02":  person("U0TEST02", "sam"),
				"U0GONE":    person("U0GONE", "gone", `"deleted":true`, `"real_name":""`),
				"U0BOT":     person("U0BOT", "a bot", `"is_bot":true`),
				"USLACKBOT": person("USLACKBOT", "slackbot"),
			}),
		},
		status: map[string]int{"ratelimited": http.StatusTooManyRequests},
	}
}

// get_user reads names from profile, carries deleted, and marks Slackbot as
// a bot (measurement M8).
func TestGetUserNames(t *testing.T) {
	f := &fakeSlack{answers: map[string]func(map[string]any) string{
		"users.info": people(map[string]string{
			"U0TEST01":  person("U0TEST01", "pat", `"real_name":"Top Level"`),
			"U0GONE":    person("U0GONE", "gone", `"deleted":true`, `"real_name":""`),
			"USLACKBOT": person("USLACKBOT", "slackbot"),
		}),
	}}
	c := open(t, f, all)
	var u user
	result(t, tooltest.Call(t, c, "get_user", `{"user":"U0TEST01"}`), &u)
	if u.RealName != "pat Real" || u.DisplayName != "pat" || u.Name != "pat" || u.Deleted || u.IsBot {
		t.Errorf("user %+v", u)
	}
	result(t, tooltest.Call(t, c, "get_user", `{"user":"U0GONE"}`), &u)
	if !u.Deleted || u.RealName != "gone Real" {
		t.Errorf("deleted user %+v", u)
	}
	result(t, tooltest.Call(t, c, "get_user", `{"user":"USLACKBOT"}`), &u)
	if !u.IsBot {
		t.Errorf("Slackbot %+v", u)
	}
}

func listMembers(t *testing.T, f *fakeSlack, scopes []string, args string) membersResult {
	t.Helper()
	var out membersResult
	result(t, tooltest.Call(t, open(t, f, scopes), "list_members", args), &out)
	return out
}

func memberIDs(ms []any) string {
	var out []string
	for _, m := range ms {
		switch v := m.(type) {
		case string:
			out = append(out, v)
		case map[string]any:
			id := v["id"].(string)
			if v["unresolved"] == true {
				id += "?"
			}
			out = append(out, id)
		}
	}
	return strings.Join(out, ",")
}

// Deleted people are left out, bots too unless include_bots, malformed IDs
// always; omitted counts them. ids_only leaves out only malformed IDs (§3.4).
func TestListMembers(t *testing.T) {
	f := membersWorld([]string{"U0TEST01", "U0GONE", "U0BOT", "USLACKBOT", "not an id", "U0TEST02"}, "")
	out := listMembers(t, f, all, `{"channel":"G0TEST02"}`)
	if got := memberIDs(out.Members); got != "U0TEST01,U0TEST02" {
		t.Fatalf("members %s", got)
	}
	if out.Omitted == nil || *out.Omitted != (membersOmitted{Deleted: 1, Bots: 2, Malformed: 1}) || out.NextCursor != "" || out.Note != "" {
		t.Errorf("omitted %+v next %q note %q", out.Omitted, out.NextCursor, out.Note)
	}
	if m := out.Members[0].(map[string]any); m["real_name"] != "pat Real" || m["display_name"] != "pat" {
		t.Errorf("not in get_user's shape: %v", m)
	}
	if a := f.last(t, "conversations.members"); a["limit"] != "30" || a["channel"] != "G0TEST02" {
		t.Errorf("sent %v", a)
	}
	out = listMembers(t, f, all, `{"channel":"D0TEST03","include_bots":true}`)
	if got := memberIDs(out.Members); got != "U0TEST01,U0BOT,USLACKBOT,U0TEST02" {
		t.Fatalf("with bots: %s", got)
	}
	before := f.count("users.info")
	out = listMembers(t, f, all, `{"channel":"C0TEST01","ids_only":true,"limit":5}`)
	if got := memberIDs(out.Members); got != "U0TEST01,U0GONE,U0BOT,USLACKBOT,U0TEST02" || f.count("users.info") != before {
		t.Fatalf("ids_only: %s, %d lookups", got, f.count("users.info")-before)
	}
	if out.Omitted == nil || *out.Omitted != (membersOmitted{Malformed: 1}) {
		t.Errorf("ids_only omitted %+v", out.Omitted)
	}
	if a := f.last(t, "conversations.members"); a["limit"] != "5" {
		t.Errorf("sent %v", a)
	}
	for _, args := range []string{`{"channel":"nope"}`, `{"channel":"C0TEST01","limit":31}`, `{"channel":"C0TEST01","limit":0}`} {
		toolError(t, tooltest.Call(t, open(t, f, all), "list_members", args), toolerr.CodeInvalidArguments)
	}
}

// A conversation the bot is not in is refused before its members are read,
// and so is one of a kind the bot may not list (measurement M10).
func TestListMembersNotIn(t *testing.T) {
	f := membersWorld([]string{"U0TEST01"}, "")
	toolError(t, tooltest.Call(t, open(t, f, all), "list_members", `{"channel":"C0OTHER"}`), toolerr.CodeNotInChannel)
	// Without groups:read, private channels are not listed and cannot be
	// checked.
	f.answers["users.conversations"] = func(a map[string]any) string {
		if a["types"] != "public_channel" {
			t.Errorf("listed %v", a["types"])
		}
		return `{"ok":true,"channels":[{"id":"C0TEST01"}],"response_metadata":{"next_cursor":""}}`
	}
	toolError(t, tooltest.Call(t, open(t, f, []string{"channels:read", "users:read"}), "list_members", `{"channel":"G0TEST02"}`), toolerr.CodeNotInChannel)
	if f.count("conversations.members") != 0 {
		t.Error("members were read for a conversation the bot is not in")
	}
}

// One failed lookup is unresolved and the rest go on; a rate limit or the
// deadline leaves the rest unresolved with a note; unresolved people are not
// left out (§3.4).
func TestListMembersUnresolved(t *testing.T) {
	f := membersWorld([]string{"U0TEST01", "U0MISSING", "U0TEST02"}, "")
	out := listMembers(t, f, all, `{"channel":"C0TEST01"}`)
	if got := memberIDs(out.Members); got != "U0TEST01,U0MISSING?,U0TEST02" || out.Note != "" {
		t.Fatalf("members %s note %q", got, out.Note)
	}

	f = membersWorld([]string{"U0TEST01", "U0LIMIT", "U0TEST02", "U0BOT"}, "")
	f.answers["users.info"] = people(map[string]string{"U0TEST01": person("U0TEST01", "pat"), "U0LIMIT": "ratelimited", "U0TEST02": person("U0TEST02", "sam")})
	before := f.count("users.info")
	out = listMembers(t, f, all, `{"channel":"C0TEST01"}`)
	if got := memberIDs(out.Members); got != "U0TEST01,U0LIMIT?,U0TEST02?,U0BOT?" || !strings.Contains(out.Note, "unresolved") {
		t.Fatalf("rate limited: %s note %q", got, out.Note)
	}
	if n := f.count("users.info") - before; n != 1+1+3 { // one, then the limited one with its 3 retries
		t.Errorf("%d lookups", n)
	}

	// The deadline, met in the window for users.info.
	var mu sync.Mutex
	n := 0
	gate := func(_ context.Context, method string) error {
		mu.Lock()
		defer mu.Unlock()
		if method == "users.info" {
			n++
			if n > 1 {
				return ratewin.ErrDeadline
			}
		}
		return nil
	}
	f = membersWorld([]string{"U0TEST01", "U0TEST02"}, "")
	var res membersResult
	result(t, tooltest.Call(t, openGate(t, f, all, gate), "list_members", `{"channel":"C0TEST01"}`), &res)
	if got := memberIDs(res.Members); got != "U0TEST01,U0TEST02?" || res.Note == "" {
		t.Fatalf("deadline: %s note %q", got, res.Note)
	}

	// An auth failure is an error, not a list of unresolved people.
	f = membersWorld([]string{"U0TEST01"}, "")
	f.answers["users.info"] = func(map[string]any) string { return `{"ok":false,"error":"invalid_auth"}` }
	toolError(t, tooltest.Call(t, open(t, f, all), "list_members", `{"channel":"C0TEST01"}`), toolerr.CodeAuth)
}

// A page empty after leaving people out says there is more; the cursor
// belongs to its channel and reaches Slack unchanged (measurement M9).
func TestListMembersPages(t *testing.T) {
	f := membersWorld([]string{"U0GONE", "U0BOT"}, "bmV4dA==")
	out := listMembers(t, f, all, `{"channel":"C0TEST01"}`)
	if len(out.Members) != 0 || out.NextCursor == "" || out.Note != emptyPageNote {
		t.Fatalf("members %v next %q note %q", out.Members, out.NextCursor, out.Note)
	}
	c := open(t, f, all)
	var next membersResult
	result(t, tooltest.Call(t, c, "list_members", `{"channel":"C0TEST01","cursor":"`+out.NextCursor+`"}`), &next)
	if a := f.last(t, "conversations.members"); a["cursor"] != "bmV4dA==" {
		t.Errorf("cursor sent %v", a["cursor"])
	}
	toolError(t, tooltest.Call(t, c, "list_members", `{"channel":"G0TEST02","cursor":"`+out.NextCursor+`"}`), toolerr.CodeInvalidArguments)
}

// get_user and list_members look people up through users.info's window.
func TestUsersShareTheWindow(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	gate := func(_ context.Context, method string) error {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, method)
		return nil
	}
	f := membersWorld([]string{"U0TEST01"}, "")
	c := openGate(t, f, all, gate)
	tooltest.Call(t, c, "get_user", `{"user":"U0TEST01"}`)
	tooltest.Call(t, c, "list_members", `{"channel":"C0TEST01"}`)
	mu.Lock()
	defer mu.Unlock()
	if strings.Count(strings.Join(seen, ","), "users.info") != 2 {
		t.Fatalf("gated %v", seen)
	}
}

// list_members' bound covers the whole call: lookups cut by it leave the
// rest unresolved with a note, and a check of membership cut by it ends the
// call inside the bound.
func TestListMembersOwnTime(t *testing.T) {
	old := membersBound
	membersBound = time.Second
	t.Cleanup(func() { membersBound = old })
	var mu sync.Mutex
	blocked := "users.info"
	gate := func(ctx context.Context, method string) error {
		mu.Lock()
		b := method == blocked
		mu.Unlock()
		if b {
			return blockUntilDone(t, ctx)
		}
		return nil
	}
	f := membersWorld([]string{"U0TEST01", "U0TEST02"}, "")
	var out membersResult
	result(t, tooltest.Call(t, openGate(t, f, all, gate), "list_members", `{"channel":"C0TEST01"}`), &out)
	if got := memberIDs(out.Members); got != "U0TEST01?,U0TEST02?" || out.Note == "" {
		t.Fatalf("members %s note %q", got, out.Note)
	}
	mu.Lock()
	blocked = "users.conversations"
	mu.Unlock()
	start := time.Now()
	r := tooltest.Call(t, openGate(t, f, all, gate), "list_members", `{"channel":"C0TEST01"}`)
	if !r.IsError || time.Since(start) > 5*time.Second || !strings.Contains(fmt.Sprint(r.Content), "bound of") {
		t.Fatalf("a cut check of membership: %v after %v", r.Content, time.Since(start))
	}

	// The caller giving up during the check is the cancelled error.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.answers["users.conversations"] = func(map[string]any) string {
		cancel()
		time.Sleep(50 * time.Millisecond)
		return `{"ok":true,"channels":[{"id":"C0TEST01"}],"response_metadata":{"next_cursor":""}}`
	}
	srv := f.serve(t)
	h := &handlers{slack: Slack{Read: slackapi.NewReader(token, slackapi.Options{BaseURL: srv.URL})}, scopes: scopeSet(all)}
	if _, err := h.listMembers(ctx, membersArgs{Channel: "C0TEST01"}); err == nil || !strings.Contains(err.Error(), "the call was cancelled") {
		t.Fatalf("err %v", err)
	}
}

// The descriptions and get_usage say what design §3.4 says they must.
func TestDescriptionsSayTheRules(t *testing.T) {
	c := open(t, &fakeSlack{}, all)
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	desc := map[string]string{}
	for _, tl := range tools.Tools {
		desc[tl.Name] = tl.Description
	}
	for name, wants := range map[string][]string{
		"search_joined": {"Thread replies", "whose parent is within the range", "bot_id", "max_seconds"},
		"list_members":  {"next_cursor", "by user ID", "include_bots"},
		"get_user":      {"by user ID", "deleted"},
	} {
		for _, w := range wants {
			if !strings.Contains(desc[name], w) {
				t.Errorf("%s's description lacks %q", name, w)
			}
		}
	}
	r := tooltest.Call(t, c, "get_usage", `{}`)
	var b struct{ Text string }
	json.Unmarshal(r.Content[0], &b)
	for _, w := range []string{"40 a minute", "rate_limited", "time_cap", "decide who someone is by ID", "An empty page with next_cursor is not the end"} {
		if !strings.Contains(b.Text, w) {
			t.Errorf("get_usage lacks %q", w)
		}
	}
}
