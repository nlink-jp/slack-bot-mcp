//go:build measure

package measure

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
)

// TestNonMemberChannel asks, with the bot token, whether conversations.members
// answers for a public channel the bot is not in, and what conversations.info
// says in is_member for each kind of conversation (design review of
// list_members, 2026-12-20). Only kinds, counts and error names are printed.
func TestNonMemberChannel(t *testing.T) {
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
	var list struct {
		Channels []struct {
			ID       string `json:"id"`
			IsMember bool   `json:"is_member"`
		} `json:"channels"`
	}
	if e := call("conversations.list", url.Values{"types": {"public_channel"}, "limit": {"200"}, "exclude_archived": {"true"}}, &list); e != "" {
		t.Fatal(e)
	}
	member, non := 0, ""
	for _, c := range list.Channels {
		if c.IsMember {
			member++
		} else if non == "" {
			non = c.ID
		}
	}
	t.Logf("public channels listed: %d (bot in %d)", len(list.Channels), member)
	info := func(kind, id string) {
		var v struct {
			Channel map[string]any `json:"channel"`
		}
		if e := call("conversations.info", url.Values{"channel": {id}}, &v); e != "" {
			t.Logf("conversations.info %s: error %s", kind, e)
			return
		}
		m, ok := v.Channel["is_member"]
		t.Logf("conversations.info %s: is_member present=%v value=%v", kind, ok, m)
	}
	if non != "" {
		var mem struct {
			Members []string `json:"members"`
		}
		if e := call("conversations.members", url.Values{"channel": {non}, "limit": {"5"}}, &mem); e != "" {
			t.Logf("conversations.members on a public channel the bot is not in: error %s", e)
		} else {
			t.Logf("conversations.members on a public channel the bot is not in: ok, %d members on the page", len(mem.Members))
		}
		info("public, not a member", non)
	}
	var convs struct {
		Channels []struct {
			ID        string `json:"id"`
			IsPrivate bool   `json:"is_private"`
			IsIM      bool   `json:"is_im"`
		} `json:"channels"`
	}
	if e := call("users.conversations", url.Values{"types": {"public_channel,private_channel,im"}, "limit": {"200"}, "exclude_archived": {"true"}}, &convs); e != "" {
		t.Fatal(e)
	}
	seen := map[string]bool{}
	ims, imOK, imErr := 0, 0, map[string]int{}
	for _, c := range convs.Channels {
		if c.IsIM {
			ims++
			var v struct {
				Channel map[string]any `json:"channel"`
			}
			if e := call("conversations.info", url.Values{"channel": {c.ID}}, &v); e != "" {
				imErr[e]++
			} else {
				imOK++
				if _, ok := v.Channel["is_member"]; ok {
					imErr["ok, with is_member"]++
				}
			}
			var mem struct {
				Members []string `json:"members"`
			}
			if e := call("conversations.members", url.Values{"channel": {c.ID}, "limit": {"5"}}, &mem); e != "" {
				imErr["members: "+e]++
			} else {
				imErr["members: ok"]++
			}
		}
	}
	t.Logf("im: %d, conversations.info ok %d, other outcomes %v", ims, imOK, imErr)
	for _, c := range convs.Channels {
		kind := "public, member"
		if c.IsIM {
			kind = "im"
		} else if c.IsPrivate {
			kind = "private, member"
		}
		if !seen[kind] {
			seen[kind] = true
			info(kind, c.ID)
		}
	}
}
