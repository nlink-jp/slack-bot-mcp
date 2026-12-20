package tools

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// joinedChannels lists the channels and DMs the bot is in, of the kinds it
// may list (and, with needHistory, also read), leaving out archived ones.
// unlisted names the kinds it may read but not list.
func (h *handlers) joinedChannels(call func(slackapi.Method, slackapi.Args) (*slackapi.Response, error), needHistory bool) (ids, unlisted []string, err error) {
	var kinds []string
	for _, k := range []struct{ kind, read, history string }{
		{"public_channel", "channels:read", "channels:history"},
		{"private_channel", "groups:read", "groups:history"},
		{"im", "im:read", "im:history"},
	} {
		switch {
		case h.scopes[k.read] && (h.scopes[k.history] || !needHistory):
			kinds = append(kinds, k.kind)
		case h.scopes[k.history]:
			unlisted = append(unlisted, map[string]string{"public_channel": "public channels", "private_channel": "private channels", "im": "DMs"}[k.kind])
		}
	}
	if len(kinds) == 0 {
		return nil, unlisted, nil
	}
	cursor := ""
	for {
		args := slackapi.Args{"types": strings.Join(kinds, ","), "limit": 200, "exclude_archived": true}
		setIf(args, "cursor", cursor)
		resp, err := call(slackapi.UsersConversations, args)
		if err != nil {
			return nil, unlisted, err
		}
		var raw struct {
			Channels []channel `json:"channels"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := resp.Decode(&raw); err != nil {
			return nil, unlisted, err
		}
		for _, c := range raw.Channels {
			// The DM with Slackbot is listed but cannot be read with a bot
			// token: skipping it saves a call of the 40.
			if channelID.MatchString(c.ID) && !(c.IsIM && c.User == events.Slackbot) {
				ids = append(ids, c.ID)
			}
		}
		if raw.Meta.NextCursor == "" || raw.Meta.NextCursor == cursor {
			return ids, unlisted, nil
		}
		cursor = raw.Meta.NextCursor
	}
}

// unlistedNote names the kinds search_joined may read but not list.
func unlistedNote(kinds []string) string {
	if len(kinds) == 0 {
		return ""
	}
	return "not searched: " + strings.Join(kinds, ", ") + " (the bot may read them but lacks the permission to list them; name them in channels)"
}

// search_slack's bounds (design §3.4).
const MaxQuerySlack = 500

var actionToken = regexp.MustCompile(`^[A-Za-z0-9.]{1,256}$`)

type slackSearchArgs struct {
	ActionToken string  `json:"action_token"`
	Query       string  `json:"query"`
	Limit       *int    `json:"limit"`
	Cursor      *string `json:"cursor"`
}

type slackHit struct {
	Channel       string `json:"channel"`
	TS            string `json:"ts"`
	User          string `json:"user,omitempty"`
	Text          string `json:"text"`
	TextTruncated bool   `json:"text_truncated,omitempty"`
	TextLength    int    `json:"text_length,omitempty"`
	Permalink     string `json:"permalink,omitempty"`
}

type slackSearchResult struct {
	Messages        []slackHit `json:"messages"`
	NextCursor      string     `json:"next_cursor,omitempty"`
	Omitted         int        `json:"omitted,omitempty"`
	Note            string     `json:"note,omitempty"`
	TruncatedFields []string   `json:"truncated_fields,omitempty"`
}

const tokenGone = "the action_token is no longer valid: it stops working about 20 to 30 minutes after the mention or DM that carried it. A newer mention or DM is needed"

// searchSlack searches the workspace with Slack's own search, on behalf of
// the person whose mention or DM carried the action_token (design §3.4).
func (h *handlers) searchSlack(ctx context.Context, a slackSearchArgs) (any, error) {
	if !actionToken.MatchString(a.ActionToken) {
		return nil, invalid("action_token", "action_token is the action_token of a mention or a DM: 1 to 256 letters, digits and dots")
	}
	if n := utf8.RuneCountInString(a.Query); n < 1 || n > MaxQuerySlack {
		return nil, invalid("query", "query is 1 to %d characters", MaxQuerySlack)
	}
	// limit and cursor take effect (measurement M6): a cursor given to
	// another query silently finds nothing, so it is tied to its query. The
	// action_token is left out of the tie: a newer one continues the same
	// search.
	query := map[string]string{"query": a.Query}
	cursor, err := decodeCursor("search_slack", query, deref(a.Cursor))
	if err != nil {
		return nil, err
	}
	args := slackapi.Args{"action_token": a.ActionToken, "query": a.Query}
	if a.Limit != nil {
		limit, err := checkRange("limit", a.Limit, 1, 20, 20)
		if err != nil {
			return nil, err
		}
		args["limit"] = limit
	}
	setIf(args, "cursor", cursor)
	resp, err := h.slack.Read.Call(ctx, slackapi.AssistantSearchContext, args)
	var se *slackapi.Error
	if errors.As(err, &se) && se.Kind == slackapi.KindInvalidActionToken {
		return nil, mcptool.NewError(toolerr.CodeActionTokenGone, tokenGone)
	}
	if err != nil {
		return nil, toolerr.FromSlack(err)
	}
	var raw struct {
		PageLimitReached bool `json:"page_limit_reached"`
		Meta             struct {
			NextCursor string `json:"next_cursor"`
		} `json:"response_metadata"`
		Results struct {
			Messages []struct {
				ChannelID    string `json:"channel_id"`
				MessageTS    string `json:"message_ts"`
				AuthorUserID string `json:"author_user_id"`
				Content      string `json:"content"`
				Permalink    string `json:"permalink"`
			} `json:"messages"`
		} `json:"results"`
	}
	if err := resp.Decode(&raw); err != nil {
		return nil, toolerr.FromSlack(err)
	}
	t := truncations{}
	out := slackSearchResult{Messages: []slackHit{}}
	truncated := false
	for _, m := range raw.Results.Messages {
		if !channelID.MatchString(m.ChannelID) || !tsShape.MatchString(m.MessageTS) {
			continue
		}
		hit := slackHit{Channel: m.ChannelID, TS: m.MessageTS, Text: m.Content, Permalink: m.Permalink}
		if userID.MatchString(m.AuthorUserID) {
			hit.User = m.AuthorUserID
		}
		if n := utf8.RuneCountInString(hit.Text); n > MaxText {
			hit.Text, hit.TextTruncated, hit.TextLength = cutRunes(hit.Text, MaxText), true, n
			truncated = true
		}
		t.clip(&hit.Permalink, "messages.permalink")
		out.Messages = append(out.Messages, hit)
	}
	if truncated {
		out.Note = truncatedNote
	}
	if raw.PageLimitReached {
		const last = "Slack returns no more pages for this search"
		if out.Note != "" {
			out.Note += "; " + last
		} else {
			out.Note = last
		}
	} else {
		out.NextCursor = encodeCursor("search_slack", query, raw.Meta.NextCursor)
	}
	out.TruncatedFields = t.list()
	if tooLarge(out) {
		out.NextCursor = ""
		out.Note = "the result was too large, so the last messages were left out and there is no next_cursor: search again with a lower limit"
		dropped, err := fitList(&out, &out.Messages)
		if err != nil {
			return nil, mcptool.NewError(toolerr.CodeResponseTooLarge, "even one message does not fit in a result; read it with read_thread's message_ts")
		}
		out.Omitted = dropped
	}
	return out, nil
}
