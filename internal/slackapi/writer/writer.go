// Package writer calls the Slack Web API methods that write (design §2.4).
// Only the MCP tools import it; the watch must not (a test checks that).
package writer

import (
	"context"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/internal/core"
)

// Method is a method that writes. Its fields are unexported, so the list below
// is the whole list.
type Method struct {
	m core.Method
	// preparesOnly: repeating it shows nothing in Slack, so a failure is
	// never KindMaybeDone (design §2.4). Left out, a method counts as one
	// that writes, so a forgotten mark errs on that side.
	preparesOnly bool
}

// Name is the method's name.
func (m Method) Name() string { return m.m.Name }

// The methods that write (design §2.4).
var (
	ChatPostMessage             = Method{m: core.Method{Name: "chat.postMessage", AsJSON: true}}
	ChatUpdate                  = Method{m: core.Method{Name: "chat.update", AsJSON: true}}
	ChatDelete                  = Method{m: core.Method{Name: "chat.delete"}}
	ReactionsAdd                = Method{m: core.Method{Name: "reactions.add"}}
	FilesGetUploadURLExternal   = Method{m: core.Method{Name: "files.getUploadURLExternal"}, preparesOnly: true}
	FilesCompleteUploadExternal = Method{m: core.Method{Name: "files.completeUploadExternal"}}
)

// Writer calls the methods that write.
type Writer struct{ c *core.Client }

// New returns a Writer with the bot token.
func New(token string, o slackapi.Options) *Writer { return &Writer{core.New(token, o)} }

// Call calls m.
func (w *Writer) Call(ctx context.Context, m Method, args slackapi.Args) (*slackapi.Response, error) {
	cm := m.m
	cm.Writes = !m.preparesOnly
	return w.c.Call(ctx, cm, args)
}
