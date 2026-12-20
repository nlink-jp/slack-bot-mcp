//go:build measure

package measure

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

// TestConversationsReadable lists the bot's conversations as the catchup
// does and reads one message of each, printing what kind each unreadable one
// is (no IDs): the catchup skipped one with channel_not_found (Phase 3
// check, 2026-12-20).
func TestConversationsReadable(t *testing.T) {
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := slackapi.NewReader(tok.Bot, slackapi.Options{})
	resp, err := r.Call(ctx, slackapi.AuthTest, nil)
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		UserID string `json:"user_id"`
	}
	resp.Decode(&me)
	resp, err = r.Call(ctx, slackapi.UsersConversations, slackapi.Args{"types": "public_channel,private_channel,im", "limit": 200, "exclude_archived": true})
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Channels []map[string]any `json:"channels"`
	}
	resp.Decode(&list)
	for i, c := range list.Channels {
		id, _ := c["id"].(string)
		_, err := r.Call(ctx, slackapi.ConversationsHistory, slackapi.Args{"channel": id, "limit": 1})
		res := "readable"
		if se, ok := err.(*slackapi.Error); ok {
			res = se.Kind + "/" + se.Slack
		} else if err != nil {
			res = "transport"
		}
		kind := map[string]any{}
		for _, k := range []string{"is_channel", "is_group", "is_im", "is_mpim", "is_private", "is_archived", "is_ext_shared", "is_org_shared", "is_shared", "is_user_deleted", "is_general"} {
			if v, ok := c[k]; ok && v != false {
				kind[k] = v
			}
		}
		if u, ok := c["user"].(string); ok {
			kind["user_is_the_bot"] = u == me.UserID
			kind["user_prefix"] = u[:1]
			kind["user_is_slackbot"] = u == "USLACKBOT"
		}
		b, _ := json.Marshal(kind)
		fmt.Printf("%2d %-40s %s\n", i+1, res, b)
	}
}
