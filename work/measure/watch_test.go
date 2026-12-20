//go:build measure

package measure

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/writer"
)

// TestWatchMethods measures, before Phase 2b builds on them, the methods the
// watch adds: reactions.get and apps.connections.open given a wrong value, an
// unknown argument and a missing channel, the shape of reactions.get, and
// whether conversations.replies with oldest still returns the parent.
func TestWatchMethods(t *testing.T) {
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile, NeedApp: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := slackapi.NewReader(tok.Bot, slackapi.Options{})
	app := slackapi.NewReader(tok.App, slackapi.Options{})
	w := writer.New(tok.Bot, slackapi.Options{})

	resp, err := r.Call(ctx, slackapi.UsersConversations, slackapi.Args{"types": "private_channel", "limit": 20})
	if err != nil {
		t.Fatal(err)
	}
	var convs struct {
		Channels []struct{ ID string } `json:"channels"`
	}
	resp.Decode(&convs)
	if len(convs.Channels) == 0 {
		t.Fatal("the bot is in no private channel; invite it to the test channel")
	}
	ch := convs.Channels[0].ID
	const missing, absent = "C0000000000", "1000000000.000001"

	var made []string
	defer func() {
		for _, ts := range made {
			w.Call(ctx, writer.ChatDelete, slackapi.Args{"channel": ch, "ts": ts})
		}
	}()
	post := func(args slackapi.Args) string {
		resp, err := w.Call(ctx, writer.ChatPostMessage, args)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		var p struct{ TS string }
		resp.Decode(&p)
		made = append([]string{p.TS}, made...)
		return p.TS
	}
	parent := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: parent"})
	time.Sleep(1500 * time.Millisecond)
	cut := fmt.Sprintf("%d.000000", time.Now().Unix())
	time.Sleep(1500 * time.Millisecond)
	var replies []string
	for i := range 3 {
		replies = append(replies, post(slackapi.Args{"channel": ch, "text": fmt.Sprintf("slack-bot-mcp measurement: reply %d", i), "thread_ts": parent}))
	}
	bare := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: no reactions"})
	w.Call(ctx, writer.ReactionsAdd, slackapi.Args{"channel": ch, "timestamp": parent, "name": "eyes"})
	w.Call(ctx, writer.ReactionsAdd, slackapi.Args{"channel": ch, "timestamp": parent, "name": "+1"})
	time.Sleep(2 * time.Second)

	show := func(what string) func(*slackapi.Response, error) *slackapi.Response {
		return func(resp *slackapi.Response, err error) *slackapi.Response {
			fmt.Printf("%-58s %v\n", what, answer(resp, err))
			return resp
		}
	}
	show("reactions.get invalid ts")(r.Call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": ch, "timestamp": "nonsense"}))
	show("reactions.get absent ts")(r.Call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": ch, "timestamp": absent}))
	show("reactions.get missing channel")(r.Call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": missing, "timestamp": parent}))
	show("reactions.get unknown arg")(r.Call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": ch, "timestamp": parent, "bogus_arg": "1"}))

	shape := func(what string, resp *slackapi.Response) {
		if resp == nil {
			return
		}
		var g struct {
			Type    string `json:"type"`
			Message struct {
				TS        string `json:"ts"`
				Reactions []struct {
					Name  string   `json:"name"`
					Count int      `json:"count"`
					Users []string `json:"users"`
				} `json:"reactions"`
			} `json:"message"`
		}
		json.Unmarshal(resp.Body, &g)
		var parts []string
		for _, x := range g.Message.Reactions {
			parts = append(parts, fmt.Sprintf("%s count=%d users=%d", x.Name, x.Count, len(x.Users)))
		}
		var top map[string]json.RawMessage
		json.Unmarshal(resp.Body, &top)
		var keys []string
		for k := range top {
			keys = append(keys, k)
		}
		fmt.Printf("  %s: type=%q ts matches=%v reactions=%v top keys=%v\n", what, g.Type, g.Message.TS == parent || g.Message.TS == bare, parts, keys)
	}
	shape("full=true", show("reactions.get full=true")(r.Call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": ch, "timestamp": parent, "full": true})))
	shape("no full", show("reactions.get without full")(r.Call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": ch, "timestamp": parent})))
	shape("no reactions", show("reactions.get on a message with none")(r.Call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": ch, "timestamp": bare, "full": true})))
	shape("a reply", show("reactions.get on a reply (no reactions)")(r.Call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": ch, "timestamp": replies[0], "full": true})))

	// conversations.replies with oldest after the parent, and its pages.
	names := func(resp *slackapi.Response) string {
		if resp == nil {
			return "-"
		}
		var h struct {
			Messages []struct{ TS string } `json:"messages"`
			HasMore  bool                  `json:"has_more"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		json.Unmarshal(resp.Body, &h)
		var n []string
		for _, m := range h.Messages {
			switch m.TS {
			case parent:
				n = append(n, "parent")
			default:
				for i, x := range replies {
					if x == m.TS {
						n = append(n, fmt.Sprintf("reply%d", i))
					}
				}
			}
		}
		return fmt.Sprintf("%v has_more=%v cursor=%v", n, h.HasMore, h.Meta.NextCursor != "")
	}
	resp, err = r.Call(ctx, slackapi.ConversationsReplies, slackapi.Args{"channel": ch, "ts": parent, "oldest": cut})
	fmt.Println("replies oldest=between parent and replies:", names(resp), err)
	resp, err = r.Call(ctx, slackapi.ConversationsReplies, slackapi.Args{"channel": ch, "ts": parent, "oldest": replies[1]})
	fmt.Println("replies oldest=reply1 (not inclusive):", names(resp), err)
	resp, err = r.Call(ctx, slackapi.ConversationsReplies, slackapi.Args{"channel": ch, "ts": parent, "limit": 2})
	fmt.Println("replies limit=2 page 1:", names(resp), err)
	if err == nil {
		var h struct {
			Meta struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		json.Unmarshal(resp.Body, &h)
		if h.Meta.NextCursor != "" {
			resp, err = r.Call(ctx, slackapi.ConversationsReplies, slackapi.Args{"channel": ch, "ts": parent, "limit": 2, "cursor": h.Meta.NextCursor})
			fmt.Println("replies limit=2 page 2:", names(resp), err)
		}
	}
	resp, err = r.Call(ctx, slackapi.ConversationsReplies, slackapi.Args{"channel": ch, "ts": parent, "oldest": cut, "limit": 2})
	fmt.Println("replies oldest=cut limit=2 page 1:", names(resp), err)

	// apps.connections.open.
	resp, err = app.Call(ctx, slackapi.AppsConnectionsOpen, nil)
	if err != nil {
		fmt.Println("apps.connections.open:", answer(resp, err))
	} else {
		var o struct {
			URL string `json:"url"`
		}
		json.Unmarshal(resp.Body, &o)
		u, perr := url.Parse(o.URL)
		var qk []string
		if perr == nil {
			for k := range u.Query() {
				qk = append(qk, k)
			}
		}
		fmt.Printf("apps.connections.open: scheme=%s host-ends-slack.com=%v query keys=%v scopes header=%v\n", u.Scheme, strings.HasSuffix(u.Hostname(), ".slack.com"), qk, resp.Scopes)
	}
	show("apps.connections.open unknown arg")(app.Call(ctx, slackapi.AppsConnectionsOpen, slackapi.Args{"bogus_arg": "1"}))
	show("apps.connections.open with the bot token")(r.Call(ctx, slackapi.AppsConnectionsOpen, nil))
}
