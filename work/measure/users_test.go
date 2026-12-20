//go:build measure

package measure

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
)

// TestUsersList reads users.list with the bot token, as find_user would, and
// prints only counts: which name fields are filled, how the normalized
// forms treat non-Latin names, the marks for deleted people and bots, the
// page size and the bytes per person (design change for find_user,
// 2026-12-20). No ID and no name is printed.
func TestUsersList(t *testing.T) {
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile})
	if err != nil {
		t.Fatal(err)
	}
	nonLatin := func(s string) bool {
		for _, r := range s {
			if r > unicode.MaxLatin1 && !unicode.In(r, unicode.Latin) && unicode.IsLetter(r) {
				return true
			}
		}
		return false
	}
	type member struct {
		Name      string `json:"name"`
		RealName  string `json:"real_name"`
		Deleted   bool   `json:"deleted"`
		IsBot     bool   `json:"is_bot"`
		IsAppUser bool   `json:"is_app_user"`
		ID        string `json:"id"`
		Profile   struct {
			RealName              string `json:"real_name"`
			RealNameNormalized    string `json:"real_name_normalized"`
			DisplayName           string `json:"display_name"`
			DisplayNameNormalized string `json:"display_name_normalized"`
		} `json:"profile"`
	}
	cursor, pages, total, bytes := "", 0, 0, 0
	c := map[string]int{}
	for {
		form := url.Values{"limit": {"200"}}
		if cursor != "" {
			form.Set("cursor", cursor)
		}
		req, _ := http.NewRequest("POST", "https://slack.com/api/users.list", strings.NewReader(form.Encode()))
		req.Header.Set("Authorization", "Bearer "+tok.Bot)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var out struct {
			OK       bool              `json:"ok"`
			Error    string            `json:"error"`
			Members  []json.RawMessage `json:"members"`
			Metadata struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := json.Unmarshal(body, &out); err != nil || !out.OK {
			t.Fatalf("users.list: %v %s (status %d)", err, out.Error, resp.StatusCode)
		}
		pages++
		bytes += len(body)
		for _, raw := range out.Members {
			var m member
			json.Unmarshal(raw, &m)
			total++
			group := "active person"
			switch {
			case m.Deleted:
				group = "deleted"
			case m.IsBot || m.ID == "USLACKBOT":
				group = "bot"
			}
			c["group "+group]++
			add := func(k string, b bool) {
				if b {
					c[group+": "+k]++
				}
			}
			if nonLatin(m.Profile.RealName) && m.Profile.RealNameNormalized != m.Profile.RealName {
				nfkcLike := strings.Map(func(r rune) rune {
					if r >= 0xFF01 && r <= 0xFF5E {
						return r - 0xFEE0
					}
					if r == 0x3000 {
						return ' '
					}
					return r
				}, m.Profile.RealName)
				add("non-Latin real_name: normalized equals it after full-width to ASCII", nfkcLike == m.Profile.RealNameNormalized)
				add("non-Latin real_name: normalized equals it without spaces", strings.ReplaceAll(strings.ReplaceAll(m.Profile.RealName, " ", ""), "\u3000", "") == strings.ReplaceAll(m.Profile.RealNameNormalized, " ", ""))
				add("non-Latin real_name: normalized shorter", len([]rune(m.Profile.RealNameNormalized)) < len([]rune(m.Profile.RealName)))
				add("non-Latin real_name: normalized longer", len([]rune(m.Profile.RealNameNormalized)) > len([]rune(m.Profile.RealName)))
				add("non-Latin real_name: normalized has ASCII letters the raw lacks", strings.IndexFunc(m.Profile.RealNameNormalized, func(r rune) bool { return r < 128 && unicode.IsLetter(r) }) >= 0 && strings.IndexFunc(m.Profile.RealName, func(r rune) bool { return r < 128 && unicode.IsLetter(r) }) < 0)
			}
			if nonLatin(m.Profile.RealName) && m.Profile.RealNameNormalized != m.Profile.RealName {
				raw, norm := []rune(m.Profile.RealName), []rune(m.Profile.RealNameNormalized)
				for i := range min(len(raw), len(norm)) {
					if raw[i] != norm[i] {
						c[group+": differing rune, raw "+script(raw[i])+" → normalized "+script(norm[i])]++
					}
				}
			}
			add("profile.real_name filled", m.Profile.RealName != "")
			add("deleted", m.Deleted)
			add("is_bot", m.IsBot)
			add("is_app_user", m.IsAppUser)
			add("slackbot", m.ID == "USLACKBOT")
			add("name filled", m.Name != "")
			add("real_name filled", m.RealName != "")
			add("real_name equals profile.real_name", m.RealName == m.Profile.RealName)
			add("profile.display_name filled", m.Profile.DisplayName != "")
			add("real_name_normalized filled", m.Profile.RealNameNormalized != "")
			add("display_name_normalized filled", m.Profile.DisplayNameNormalized != "")
			add("real_name has non-Latin letters", nonLatin(m.Profile.RealName))
			add("display_name has non-Latin letters", nonLatin(m.Profile.DisplayName))
			add("non-Latin real_name: normalized equals it", nonLatin(m.Profile.RealName) && m.Profile.RealNameNormalized == m.Profile.RealName)
			add("non-Latin real_name: normalized has non-Latin", nonLatin(m.Profile.RealName) && nonLatin(m.Profile.RealNameNormalized))
			add("non-Latin display_name: normalized equals it", nonLatin(m.Profile.DisplayName) && m.Profile.DisplayNameNormalized == m.Profile.DisplayName)
		}
		if cursor = out.Metadata.NextCursor; cursor == "" {
			break
		}
	}
	t.Logf("pages %d, people %d, bytes %d (%d per person)", pages, total, bytes, bytes/max(total, 1))
	for k, v := range c {
		t.Logf("%s: %d", k, v)
	}
}

// script names the kind of a rune without showing it.
func script(r rune) string {
	for _, n := range []string{"Han", "Hiragana", "Katakana", "Latin", "Common"} {
		if unicode.Is(unicode.Scripts[n], r) {
			if n == "Common" {
				if unicode.IsSpace(r) {
					return "Common space"
				}
				return fmt.Sprintf("Common %s", map[bool]string{true: "punct", false: "other"}[unicode.IsPunct(r)])
			}
			if r >= 0xFF00 && r <= 0xFFEF {
				return n + " (half/full-width form)"
			}
			return n
		}
	}
	return "other"
}
