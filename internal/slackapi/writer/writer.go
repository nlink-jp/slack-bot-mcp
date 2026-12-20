// Package writer calls the Slack Web API methods that write (design §2.4).
// Only the MCP tools import it; the watch must not (a test checks that).
package writer

import (
	"context"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/internal/core"
)

// Method is a method that writes. Its field is unexported, so the list below
// is the whole list.
type Method struct{ m core.Method }

// Name is the method's name.
func (m Method) Name() string { return m.m.Name }

// The methods that write (design §2.4).
var (
	ChatPostMessage             = Method{core.Method{Name: "chat.postMessage", AsJSON: true}}
	ChatUpdate                  = Method{core.Method{Name: "chat.update", AsJSON: true}}
	ChatDelete                  = Method{core.Method{Name: "chat.delete"}}
	ReactionsAdd                = Method{core.Method{Name: "reactions.add"}}
	FilesGetUploadURLExternal   = Method{core.Method{Name: "files.getUploadURLExternal"}}
	FilesCompleteUploadExternal = Method{core.Method{Name: "files.completeUploadExternal"}}
)

// Writer calls the methods that write.
type Writer struct{ c *core.Client }

// New returns a Writer with the bot token.
func New(token string, o slackapi.Options) *Writer { return &Writer{core.New(token, o)} }

// Call calls m.
func (w *Writer) Call(ctx context.Context, m Method, args slackapi.Args) (*slackapi.Response, error) {
	return w.c.Call(ctx, m.m, args)
}
