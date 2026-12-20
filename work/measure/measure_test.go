//go:build measure

// Package measure is Phase 2a's measurement (development plan): each method
// the output core uses, given an invalid value, an unknown argument and a
// channel that does not exist, against real Slack, plus how
// conversations.replies answers the calls read_thread makes. It prints Slack's
// answers by name only: no IDs, no text. It posts to and deletes from the
// first private channel the bot is in.
//
//	go test -tags measure -count=1 -v ./work/measure -args -profile dev
package measure

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/writer"
)

var profile = flag.String("profile", "dev", "the profile to use")

type result struct {
	OK       bool     `json:"ok"`
	Error    string   `json:"error,omitempty"`
	Warning  string   `json:"warning,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

func answer(resp *slackapi.Response, err error) result {
	if err != nil {
		if se, ok := err.(*slackapi.Error); ok {
			return result{Error: se.Kind + "/" + se.Slack}
		}
		return result{Error: "transport"}
	}
	var r struct {
		Warning string `json:"warning"`
		Meta    struct {
			Warnings []string `json:"warnings"`
		} `json:"response_metadata"`
	}
	json.Unmarshal(resp.Body, &r)
	return result{OK: true, Warning: r.Warning, Warnings: r.Meta.Warnings}
}

func TestMeasure(t *testing.T) {
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := slackapi.NewReader(tok.Bot, slackapi.Options{})
	w := writer.New(tok.Bot, slackapi.Options{})
	show := func(method, kase string, res result) {
		b, _ := json.Marshal(res)
		fmt.Printf("%-24s %-16s %s\n", method, kase, b)
	}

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
	const missing = "C0000000000"
	post := func(args slackapi.Args) string {
		resp, err := w.Call(ctx, writer.ChatPostMessage, args)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		var p struct{ TS string }
		resp.Decode(&p)
		return p.TS
	}
	parent := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: parent"})
	reply := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: reply", "thread_ts": parent})
	lone := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: lone"})
	victim := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: to delete"})
	made := []string{reply, parent, lone, victim}
	defer func() {
		for _, ts := range made {
			w.Call(ctx, writer.ChatDelete, slackapi.Args{"channel": ch, "ts": ts})
		}
	}()
	time.Sleep(2 * time.Second)

	type kase struct {
		name string
		args slackapi.Args
	}
	reads := []struct {
		m     slackapi.Method
		cases []kase
	}{
		{slackapi.ConversationsHistory, []kase{
			{"invalid limit", slackapi.Args{"channel": ch, "limit": "abc"}},
			{"limit 1000", slackapi.Args{"channel": ch, "limit": 1000}},
			{"invalid oldest", slackapi.Args{"channel": ch, "oldest": "yesterday"}},
			{"unknown arg", slackapi.Args{"channel": ch, "limit": 1, "bogus_arg": "1"}},
			{"missing channel", slackapi.Args{"channel": missing}},
			{"invalid channel", slackapi.Args{"channel": "not-a-channel"}},
		}},
		{slackapi.ConversationsReplies, []kase{
			{"invalid ts", slackapi.Args{"channel": ch, "ts": "nonsense"}},
			{"unknown arg", slackapi.Args{"channel": ch, "ts": parent, "bogus_arg": "1"}},
			{"missing channel", slackapi.Args{"channel": missing, "ts": parent}},
			{"absent ts", slackapi.Args{"channel": ch, "ts": "1000000000.000001"}},
		}},
		{slackapi.UsersConversations, []kase{
			{"invalid types", slackapi.Args{"types": "nonsense"}},
			{"invalid limit", slackapi.Args{"limit": "abc"}},
			{"unknown arg", slackapi.Args{"bogus_arg": "1", "limit": 1}},
		}},
		{slackapi.UsersInfo, []kase{
			{"invalid user", slackapi.Args{"user": "nonsense"}},
			{"missing user", slackapi.Args{"user": "U0000000000"}},
			{"unknown arg", slackapi.Args{"user": "U0000000000", "bogus_arg": "1"}},
		}},
	}
	for _, m := range reads {
		for _, c := range m.cases {
			show(m.m.Name(), c.name, answer(r.Call(ctx, m.m, c.args)))
		}
	}
	writes := []struct {
		m     writer.Method
		cases []kase
	}{
		{writer.ChatPostMessage, []kase{
			{"invalid thread_ts", slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: x", "thread_ts": "nonsense"}},
			{"absent thread_ts", slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: y", "thread_ts": "1000000000.000001"}},
			{"invalid blocks", slackapi.Args{"channel": ch, "text": "x", "blocks": json.RawMessage(`[{"type":"nonsense"}]`)}},
			{"unknown arg", slackapi.Args{"channel": missing, "text": "x", "bogus_arg": "1"}},
			{"missing channel", slackapi.Args{"channel": missing, "text": "x"}},
		}},
		{writer.ChatUpdate, []kase{
			{"invalid ts", slackapi.Args{"channel": ch, "ts": "nonsense", "text": "x"}},
			{"absent ts", slackapi.Args{"channel": ch, "ts": "1000000000.000001", "text": "x"}},
			{"missing channel", slackapi.Args{"channel": missing, "ts": parent, "text": "x"}},
		}},
		{writer.ChatDelete, []kase{
			{"invalid ts", slackapi.Args{"channel": ch, "ts": "nonsense"}},
			{"absent ts", slackapi.Args{"channel": ch, "ts": "1000000000.000001"}},
			{"missing channel", slackapi.Args{"channel": missing, "ts": victim}},
			{"unknown arg", slackapi.Args{"channel": ch, "ts": victim, "bogus_arg": "1"}},
			{"twice", slackapi.Args{"channel": ch, "ts": victim}},
		}},
		{writer.ReactionsAdd, []kase{
			{"invalid name", slackapi.Args{"channel": ch, "timestamp": lone, "name": "no such emoji"}},
			{"unknown emoji", slackapi.Args{"channel": ch, "timestamp": lone, "name": "zz_no_such_emoji_zz"}},
			{"ok +1", slackapi.Args{"channel": ch, "timestamp": lone, "name": "+1"}},
			{"again thumbsup", slackapi.Args{"channel": ch, "timestamp": lone, "name": "thumbsup"}},
			{"skin tone", slackapi.Args{"channel": ch, "timestamp": lone, "name": "wave::skin-tone-3"}},
			{"absent ts", slackapi.Args{"channel": ch, "timestamp": "1000000000.000001", "name": "eyes"}},
			{"missing channel", slackapi.Args{"channel": missing, "timestamp": lone, "name": "eyes"}},
			{"unknown arg", slackapi.Args{"channel": ch, "timestamp": lone, "name": "eyes", "bogus_arg": "1"}},
		}},
	}
	for _, m := range writes {
		for _, c := range m.cases {
			resp, err := w.Call(ctx, m.m, c.args)
			if err == nil && m.m == writer.ChatPostMessage {
				var p struct{ TS string }
				resp.Decode(&p)
				made = append([]string{p.TS}, made...)
			}
			show(m.m.Name(), c.name, answer(resp, err))
		}
	}

	// What read_thread's message_ts call returns.
	which := func(args slackapi.Args) string {
		resp, err := r.Call(ctx, slackapi.ConversationsReplies, args)
		if err != nil {
			return "error " + err.Error()
		}
		var h struct {
			Messages []struct{ TS string } `json:"messages"`
			HasMore  bool                  `json:"has_more"`
		}
		resp.Decode(&h)
		var names []string
		for _, m := range h.Messages {
			switch m.TS {
			case parent:
				names = append(names, "parent")
			case reply:
				names = append(names, "reply")
			case lone:
				names = append(names, "lone")
			default:
				names = append(names, "other")
			}
		}
		return fmt.Sprintf("%v has_more=%v", names, h.HasMore)
	}
	fmt.Println("replies ts=parent oldest=latest=reply inclusive limit=2:", which(slackapi.Args{"channel": ch, "ts": parent, "oldest": reply, "latest": reply, "inclusive": true, "limit": 2}))
	fmt.Println("replies ts=parent oldest=latest=parent inclusive limit=2:", which(slackapi.Args{"channel": ch, "ts": parent, "oldest": parent, "latest": parent, "inclusive": true, "limit": 2}))
	fmt.Println("replies ts=parent (whole thread):", which(slackapi.Args{"channel": ch, "ts": parent}))
	fmt.Println("replies ts=lone (not a thread):", which(slackapi.Args{"channel": ch, "ts": lone}))
	fmt.Println("replies ts=reply (a reply's own ts):", which(slackapi.Args{"channel": ch, "ts": reply}))
	fmt.Println("replies ts=lone oldest=latest=lone inclusive limit=2:", which(slackapi.Args{"channel": ch, "ts": lone, "oldest": lone, "latest": lone, "inclusive": true, "limit": 2}))
}
