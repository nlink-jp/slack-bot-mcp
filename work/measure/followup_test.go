//go:build measure

package measure

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/writer"
)

// TestFollowup measures what the first pass left open: an unknown argument
// with a real channel and user, and where a reply to a thread that does not
// exist goes.
func TestFollowup(t *testing.T) {
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := slackapi.NewReader(tok.Bot, slackapi.Options{})
	w := writer.New(tok.Bot, slackapi.Options{})

	resp, err := r.Call(ctx, slackapi.AuthTest, nil)
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		UserID string `json:"user_id"`
	}
	resp.Decode(&me)
	fmt.Println("users.info unknown arg (real user):", answer(r.Call(ctx, slackapi.UsersInfo, slackapi.Args{"user": me.UserID, "bogus_arg": "1"})))

	resp, err = r.Call(ctx, slackapi.UsersConversations, slackapi.Args{"types": "private_channel", "limit": 20})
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

	var made []string
	defer func() {
		for _, ts := range made {
			w.Call(ctx, writer.ChatDelete, slackapi.Args{"channel": ch, "ts": ts})
		}
	}()
	post := func(args slackapi.Args) (string, string) {
		resp, err := w.Call(ctx, writer.ChatPostMessage, args)
		if err != nil {
			return "", err.Error()
		}
		var p struct {
			TS      string `json:"ts"`
			Message struct {
				ThreadTS string `json:"thread_ts"`
			} `json:"message"`
		}
		json.Unmarshal(resp.Body, &p)
		made = append([]string{p.TS}, made...)
		return p.TS, p.Message.ThreadTS
	}
	_, e := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: unknown arg", "bogus_arg": "1"})
	fmt.Printf("chat.postMessage unknown arg (real channel): error %q\n", e)

	const absent = "1000000000.000001"
	ts, threadTS := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: reply to nothing", "thread_ts": absent})
	fmt.Println("reply to an absent thread: answer's message.thread_ts is the absent ts:", threadTS == absent, "| empty:", threadTS == "")
	time.Sleep(2 * time.Second)

	resp, err = r.Call(ctx, slackapi.ConversationsHistory, slackapi.Args{"channel": ch, "limit": 10})
	if err == nil {
		var h struct {
			Messages []struct {
				TS       string `json:"ts"`
				ThreadTS string `json:"thread_ts"`
			} `json:"messages"`
		}
		resp.Decode(&h)
		found := false
		for _, m := range h.Messages {
			if m.TS == ts {
				found = true
				fmt.Println("  in conversations.history: yes; thread_ts there is the absent ts:", m.ThreadTS == absent)
			}
		}
		if !found {
			fmt.Println("  in conversations.history: no")
		}
	}
	parent, _ := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: parent"})
	reply, _ := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: reply", "thread_ts": parent})
	_, under := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: reply to a reply", "thread_ts": reply})
	fmt.Println("reply with thread_ts = a reply's ts: answer's thread_ts is the parent:", under == parent, "| the reply:", under == reply, "| empty:", under == "")
	lone, _ := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: lone"})
	_, first := post(slackapi.Args{"channel": ch, "text": "slack-bot-mcp measurement: first reply to a lone post", "thread_ts": lone})
	fmt.Println("first reply to a post with no replies: answer's thread_ts is that post:", first == lone)
	fmt.Println("  conversations.replies ts=absent:", answer(r.Call(ctx, slackapi.ConversationsReplies, slackapi.Args{"channel": ch, "ts": absent})))
	fmt.Println("  conversations.replies ts=the post:", answer(r.Call(ctx, slackapi.ConversationsReplies, slackapi.Args{"channel": ch, "ts": ts})))
}

// TestLeftovers counts the measurement's posts still in the channel.
func TestLeftovers(t *testing.T) {
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := slackapi.NewReader(tok.Bot, slackapi.Options{})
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
	resp, err = r.Call(ctx, slackapi.ConversationsHistory, slackapi.Args{"channel": convs.Channels[0].ID, "limit": 100})
	if err != nil {
		t.Fatal(err)
	}
	var h struct {
		Messages []struct {
			Text       string `json:"text"`
			ReplyCount int    `json:"reply_count"`
			BotID      string `json:"bot_id"`
			Subtype    string `json:"subtype"`
		} `json:"messages"`
	}
	resp.Decode(&h)
	left := 0
	for _, m := range h.Messages {
		if strings.HasPrefix(m.Text, "slack-bot-mcp ") || m.Text == "x" {
			left++
			fmt.Printf("  left: bot=%v subtype=%q replies=%d starts %q\n", m.BotID != "", m.Subtype, m.ReplyCount, m.Text[:min(len(m.Text), 40)])
		}
	}
	fmt.Println("measurement posts left in the last 100:", left)
}
