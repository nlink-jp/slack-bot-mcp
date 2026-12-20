package tools

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// search_joined's bounds (design §3.4).
const (
	MaxQueryJoined    = 200
	MaxSearchChannels = 20
	MaxSearchCalls    = 40
	MaxSearchMessages = 5000
	searchPage        = 200
)

type joinedArgs struct {
	Query    string   `json:"query"`
	Channels []string `json:"channels"`
	Days     *int     `json:"days"`
	Limit    *int     `json:"limit"`
}

type foundMessage struct {
	Channel string `json:"channel"`
	message
}

type incomplete struct {
	Reason         string   `json:"reason"`
	ChannelsUnread []string `json:"channels_unread"`
}

type scanned struct {
	Channels int `json:"channels"`
	Messages int `json:"messages"`
}

type joinedResult struct {
	Messages        []foundMessage `json:"messages"`
	Scanned         scanned        `json:"scanned"`
	Incomplete      *incomplete    `json:"incomplete,omitempty"`
	Omitted         int            `json:"omitted,omitempty"`
	Note            string         `json:"note,omitempty"`
	TruncatedFields []string       `json:"truncated_fields,omitempty"`
}

// errCap stops a search at one of its bounds.
type errCap struct{ reason string }

func (e errCap) Error() string { return e.reason }

// searchJoined reads the history of the bot's channels for a text (design
// §3.4): at most 40 calls and 5,000 messages, and what it could not read is
// named.
func (h *handlers) searchJoined(ctx context.Context, a joinedArgs) (any, error) {
	if n := utf8.RuneCountInString(a.Query); n < 1 || n > MaxQueryJoined {
		return nil, invalid("query", "query is 1 to %d characters", MaxQueryJoined)
	}
	if len(a.Channels) > MaxSearchChannels {
		return nil, invalid("channels", "channels names at most %d", MaxSearchChannels)
	}
	for _, c := range a.Channels {
		if err := checkChannel("channels", c); err != nil {
			return nil, err
		}
	}
	days, err := checkRange("days", a.Days, 1, 30, 7)
	if err != nil {
		return nil, err
	}
	limit, err := checkRange("limit", a.Limit, 1, 100, 20)
	if err != nil {
		return nil, err
	}
	calls, read := 0, 0
	call := func(m slackapi.Method, args slackapi.Args) (*slackapi.Response, error) {
		if calls >= MaxSearchCalls {
			return nil, errCap{"call_cap"}
		}
		calls++
		resp, err := h.slack.Read.Call(ctx, m, args)
		var se *slackapi.Error
		if errors.As(err, &se) && se.Kind == slackapi.KindRateLimited {
			return nil, errCap{"rate_limited"}
		}
		return resp, err
	}

	named := len(a.Channels) > 0
	channels := a.Channels
	var stop *errCap
	var unlisted []string
	if !named {
		var err error
		channels, unlisted, err = h.joinedChannels(call)
		var ec errCap
		if errors.As(err, &ec) {
			return joinedResult{Messages: []foundMessage{}, Incomplete: &incomplete{Reason: ec.reason, ChannelsUnread: []string{}}, Note: unlistedNote(unlisted)}, nil
		}
		if err != nil {
			return nil, toolerr.FromSlack(err)
		}
	}
	oldest := fmt.Sprintf("%d.000000", time.Now().Add(-time.Duration(days)*24*time.Hour).Unix())
	want := strings.ToLower(a.Query)
	t := truncations{}
	out := joinedResult{Messages: []foundMessage{}}
	var unread []string
	for i, ch := range channels {
		if stop != nil {
			unread = append(unread, channels[i:]...)
			break
		}
		found, done := 0, false
		cursor := ""
		for !done && found < limit {
			if read >= MaxSearchMessages {
				stop = &errCap{"message_cap"}
				break
			}
			args := slackapi.Args{"channel": ch, "limit": min(searchPage, MaxSearchMessages-read), "oldest": oldest}
			setIf(args, "cursor", cursor)
			resp, err := call(slackapi.ConversationsHistory, args)
			var ec errCap
			if errors.As(err, &ec) {
				stop = &ec
				break
			}
			if err != nil {
				var se *slackapi.Error
				if !named && errors.As(err, &se) && (se.Kind == slackapi.KindNotInChannel || se.Kind == slackapi.KindMissingScope) {
					done = true // a channel listed a moment ago and gone, or a kind not readable
					continue
				}
				return nil, toolerr.FromSlack(err)
			}
			var hist history
			if err := resp.Decode(&hist); err != nil {
				return nil, toolerr.FromSlack(err)
			}
			for _, m := range hist.Messages {
				read++
				if found < limit && strings.Contains(strings.ToLower(m.Text), want) {
					out.Messages = append(out.Messages, foundMessage{Channel: ch, message: toMessage(m, t)})
					found++
				}
			}
			cursor = hist.Meta.NextCursor
			done = cursor == ""
		}
		if stop != nil && !done && found < limit {
			// Stopped inside this channel: it was not read to the end.
			unread = append(unread, ch)
		} else {
			out.Scanned.Channels++
		}
	}
	out.Scanned.Messages = read
	if stop != nil {
		if unread == nil {
			unread = []string{}
		}
		out.Incomplete = &incomplete{Reason: stop.reason, ChannelsUnread: unread}
	}
	sort.SliceStable(out.Messages, func(i, j int) bool { return out.Messages[i].TS > out.Messages[j].TS })
	if len(out.Messages) > limit {
		out.Messages = out.Messages[:limit]
	}
	truncated := false
	for _, m := range out.Messages {
		truncated = truncated || m.TextTruncated
	}
	var notes []string
	if n := unlistedNote(unlisted); n != "" {
		notes = append(notes, n)
	}
	if truncated {
		notes = append(notes, truncatedNote)
	}
	out.Note = strings.Join(notes, "; ")
	out.TruncatedFields = t.list()
	if tooLarge(out) {
		notes = append(notes, "the result was too large, so the oldest matches were left out: search again with a lower limit")
		out.Note = strings.Join(notes, "; ")
		dropped, err := fitList(&out, &out.Messages)
		if err != nil {
			return nil, mcptool.NewError(toolerr.CodeResponseTooLarge, "even one message does not fit in a result; read it with read_thread's message_ts")
		}
		out.Omitted = dropped
	}
	return out, nil
}

// joinedChannels lists the channels and DMs the bot is in, of the kinds it
// may both list and read, leaving out archived ones. unlisted names the
// kinds it may read but not list.
func (h *handlers) joinedChannels(call func(slackapi.Method, slackapi.Args) (*slackapi.Response, error)) (ids, unlisted []string, err error) {
	var kinds []string
	for _, k := range []struct{ kind, read, history string }{
		{"public_channel", "channels:read", "channels:history"},
		{"private_channel", "groups:read", "groups:history"},
		{"im", "im:read", "im:history"},
	} {
		switch {
		case h.scopes[k.read] && h.scopes[k.history]:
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
