// Package slackapi calls the Slack Web API methods that do not write (design
// §2). The methods that write are in slackapi/writer. The watch imports this
// package only; the calls themselves live in slackapi/internal/core, which
// nothing outside slackapi can import (architecture §5.1).
package slackapi

import (
	"context"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/internal/core"
)

// The types every caller uses.
type (
	Args     = core.Args
	Response = core.Response
	Options  = core.Options
	Error    = core.Error
)

// The kinds of failure (design §2.3).
const (
	KindAuth               = core.KindAuth
	KindMissingScope       = core.KindMissingScope
	KindNotInChannel       = core.KindNotInChannel
	KindRateLimited        = core.KindRateLimited
	KindInvalidActionToken = core.KindInvalidActionToken
	KindSlackError         = core.KindSlackError
	KindBadResponse        = core.KindBadResponse
	KindUnreachable        = core.KindUnreachable
	KindMaybeDone          = core.KindMaybeDone
)

// Method is a method that does not write. Its field is unexported, so the
// list below is the whole list.
type Method struct{ m core.Method }

// Name is the method's name.
func (m Method) Name() string { return m.m.Name }

// The methods that do not write (design §2.4).
var (
	AuthTest               = Method{core.Method{Name: "auth.test"}}
	ConversationsHistory   = Method{core.Method{Name: "conversations.history"}}
	ConversationsReplies   = Method{core.Method{Name: "conversations.replies"}}
	ReactionsGet           = Method{core.Method{Name: "reactions.get"}}
	UsersConversations     = Method{core.Method{Name: "users.conversations"}}
	ConversationsMembers   = Method{core.Method{Name: "conversations.members"}}
	UsersInfo              = Method{core.Method{Name: "users.info"}}
	AssistantSearchContext = Method{core.Method{Name: "assistant.search.context"}}
	// AppsConnectionsOpen takes the connection token (xapp), not the bot's.
	AppsConnectionsOpen = Method{core.Method{Name: "apps.connections.open"}}
)

// Reader calls the methods that do not write.
type Reader struct{ c *core.Client }

// NewReader returns a Reader with a token: the bot token, or the connection
// token for AppsConnectionsOpen.
func NewReader(token string, o Options) *Reader { return &Reader{core.New(token, o)} }

// Call calls m.
func (r *Reader) Call(ctx context.Context, m Method, args Args) (*Response, error) {
	return r.c.Call(ctx, m.m, args)
}
