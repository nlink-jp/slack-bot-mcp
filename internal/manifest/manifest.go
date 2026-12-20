// Package manifest holds the Slack app manifest this product ships (RFP §5)
// and the bot permissions it asks for. doctor compares a token's permissions
// with them (design §1.5).
package manifest

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed slack-app-manifest.json
var raw []byte

// JSON is the manifest as shipped.
func JSON() []byte { return append([]byte(nil), raw...) }

// BotScopes are the bot token's permissions the manifest asks for, in its
// order.
func BotScopes() []string {
	var m struct {
		OAuth struct {
			Scopes struct {
				Bot []string `json:"bot"`
			} `json:"scopes"`
		} `json:"oauth_config"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		panic(fmt.Sprintf("the bundled manifest does not parse: %v", err))
	}
	return m.OAuth.Scopes.Bot
}
