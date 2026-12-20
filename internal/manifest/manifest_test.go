package manifest

import (
	"encoding/json"
	"slices"
	"testing"
)

// The permissions and notices of RFP §5. A change to the manifest that is not
// a change to the RFP fails here.
func TestManifestMatchesTheRFP(t *testing.T) {
	want := []string{
		"chat:write", "reactions:write", "files:write",
		"channels:history", "groups:history", "im:history", "reactions:read", "app_mentions:read",
		"channels:read", "groups:read", "im:read", "users:read", "search:read.public",
	}
	got := BotScopes()
	if !slices.Equal(got, want) {
		t.Fatalf("bot scopes = %v, want %v", got, want)
	}
	var m struct {
		Features struct {
			AppHome struct {
				Messages bool `json:"messages_tab_enabled"`
				ReadOnly bool `json:"messages_tab_read_only_enabled"`
			} `json:"app_home"`
		} `json:"features"`
		Settings struct {
			Events struct {
				Bot []string `json:"bot_events"`
			} `json:"event_subscriptions"`
			Socket bool `json:"socket_mode_enabled"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(JSON(), &m); err != nil {
		t.Fatal(err)
	}
	events := []string{"message.channels", "message.groups", "message.im", "app_mention", "reaction_added"}
	if !slices.Equal(m.Settings.Events.Bot, events) {
		t.Errorf("bot events = %v, want %v", m.Settings.Events.Bot, events)
	}
	if !m.Settings.Socket {
		t.Error("Socket Mode is not enabled")
	}
	if !m.Features.AppHome.Messages || m.Features.AppHome.ReadOnly {
		t.Error("the Messages tab must be enabled and writable, or people cannot DM the bot")
	}
	// im:write would let the bot open a DM nobody started (design §3.4).
	if slices.Contains(got, "im:write") {
		t.Error("im:write is not requested")
	}
}
