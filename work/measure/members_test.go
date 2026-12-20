//go:build measure

package measure

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
)

// TestConversationsMembers calls conversations.members with the bot token on
// one conversation of each kind the bot is in, and users.info on the
// members of one, printing only kinds, counts, error names and times
// (design change for list_members, 2026-12-20). No ID is printed.
func TestConversationsMembers(t *testing.T) {
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method string, form url.Values, v any) string {
		req, _ := http.NewRequest("POST", "https://slack.com/api/"+method, strings.NewReader(form.Encode()))
		req.Header.Set("Authorization", "Bearer "+tok.Bot)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var head struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		json.Unmarshal(body, &head)
		if !head.OK {
			return head.Error
		}
		json.Unmarshal(body, v)
		return ""
	}
	var me struct {
		UserID string `json:"user_id"`
	}
	call("auth.test", url.Values{}, &me)
	var convs struct {
		Channels []struct {
			ID        string `json:"id"`
			IsPrivate bool   `json:"is_private"`
			IsIM      bool   `json:"is_im"`
			IsMPIM    bool   `json:"is_mpim"`
		} `json:"channels"`
	}
	if e := call("users.conversations", url.Values{"types": {"public_channel,private_channel,im"}, "limit": {"200"}, "exclude_archived": {"true"}}, &convs); e != "" {
		t.Fatal(e)
	}
	seen := map[string]int{}
	for _, c := range convs.Channels {
		kind := "public"
		switch {
		case c.IsIM:
			kind = "im"
		case c.IsMPIM:
			kind = "mpim"
		case c.IsPrivate:
			kind = "private"
		}
		if seen[kind] >= 2 {
			continue
		}
		seen[kind]++
		var mem struct {
			Members  []string `json:"members"`
			Metadata struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		e := call("conversations.members", url.Values{"channel": {c.ID}, "limit": {"2"}}, &mem)
		if e != "" {
			t.Logf("%s: error %s", kind, e)
			continue
		}
		self := false
		for _, m := range mem.Members {
			self = self || m == me.UserID
		}
		t.Logf("%s: limit=2 gave %d members, next_cursor %v, the bot among them %v", kind, len(mem.Members), mem.Metadata.NextCursor != "", self)
		var all struct {
			Members []string `json:"members"`
		}
		call("conversations.members", url.Values{"channel": {c.ID}, "limit": {"200"}}, &all)
		start := time.Now()
		deleted, bots, failed := 0, 0, 0
		for _, m := range all.Members {
			var u struct {
				User struct {
					Deleted bool `json:"deleted"`
					IsBot   bool `json:"is_bot"`
				} `json:"user"`
			}
			if e := call("users.info", url.Values{"user": {m}}, &u); e != "" {
				failed++
				continue
			}
			if u.User.Deleted {
				deleted++
			}
			if u.User.IsBot {
				bots++
			}
		}
		t.Logf("%s: %d members in all; users.info on each: %d deleted, %d bots, %d failed, %v", kind, len(all.Members), deleted, bots, failed, time.Since(start).Round(time.Millisecond))
	}
}
