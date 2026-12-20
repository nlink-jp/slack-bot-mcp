package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// list_members' bounds (design §3.4).
const (
	MaxMembers     = 30
	MembersSeconds = 50
)

// membersBound is MembersSeconds; a test shortens it.
var membersBound = MembersSeconds * time.Second

type membersArgs struct {
	Channel     string  `json:"channel"`
	Limit       *int    `json:"limit"`
	Cursor      *string `json:"cursor"`
	IDsOnly     *bool   `json:"ids_only"`
	IncludeBots *bool   `json:"include_bots"`
}

type unresolved struct {
	ID         string `json:"id"`
	Unresolved bool   `json:"unresolved"`
}

type membersOmitted struct {
	Deleted   int `json:"deleted"`
	Bots      int `json:"bots"`
	Malformed int `json:"malformed"`
}

type membersResult struct {
	Members    []any           `json:"members"`
	Omitted    *membersOmitted `json:"omitted,omitempty"`
	NextCursor string          `json:"next_cursor,omitempty"`
	Note       string          `json:"note,omitempty"`
}

const emptyPageNote = "this page is empty after leaving people out, but there is more: go on with next_cursor"

// listMembers returns the members of a conversation the bot is in (design
// §3.4).
func (h *handlers) listMembers(ctx context.Context, a membersArgs) (any, error) {
	// The bound covers the whole call, the check of membership and the
	// read of members included, so that the answer comes inside an agent
	// runtime's minute.
	own, cancel := context.WithTimeout(ctx, membersBound)
	defer cancel()
	if err := checkChannel("channel", a.Channel); err != nil {
		return nil, err
	}
	limit, err := checkRange("limit", a.Limit, 1, MaxMembers, MaxMembers)
	if err != nil {
		return nil, err
	}
	query := map[string]string{"channel": a.Channel}
	cursor, err := decodeCursor("list_members", query, deref(a.Cursor))
	if err != nil {
		return nil, err
	}
	idsOnly := a.IDsOnly != nil && *a.IDsOnly
	includeBots := a.IncludeBots != nil && *a.IncludeBots

	// conversations.members answers even for a public channel the bot is
	// not in (measurement M10): refuse any conversation it is not in.
	joined, _, err := h.joinedChannels(func(m slackapi.Method, args slackapi.Args) (*slackapi.Response, error) {
		return h.slack.Read.Call(own, m, args)
	}, false)
	if err != nil {
		return nil, membersErr(ctx, own, err)
	}
	if !slices.Contains(joined, a.Channel) {
		return nil, mcptool.NewError(toolerr.CodeNotInChannel, "the bot is not in that conversation, or it is of a kind the bot may not list; list_members reads only conversations the bot is in").With("argument", "channel")
	}

	args := slackapi.Args{"channel": a.Channel, "limit": limit}
	setIf(args, "cursor", cursor)
	resp, err := h.slack.Read.Call(own, slackapi.ConversationsMembers, args)
	if err != nil {
		return nil, membersErr(ctx, own, err)
	}
	var raw struct {
		Members []string `json:"members"`
		Meta    struct {
			NextCursor string `json:"next_cursor"`
		} `json:"response_metadata"`
	}
	if err := resp.Decode(&raw); err != nil {
		return nil, toolerr.FromSlack(err)
	}
	out := membersResult{Members: []any{}, NextCursor: encodeCursor("list_members", query, raw.Meta.NextCursor)}
	omitted := membersOmitted{}
	var ids []string
	for _, id := range raw.Members {
		if userID.MatchString(id) {
			ids = append(ids, id)
		} else {
			omitted.Malformed++
		}
	}
	if idsOnly {
		for _, id := range ids {
			out.Members = append(out.Members, id)
		}
	} else {
		cut := false
		for _, id := range ids {
			if cut {
				out.Members = append(out.Members, unresolved{id, true})
				continue
			}
			u, err := h.lookUp(own, id)
			if err != nil {
				if ctx.Err() != nil {
					return nil, errCancelled()
				}
				var se *slackapi.Error
				if errors.As(err, &se) && (se.Kind == slackapi.KindAuth || se.Kind == slackapi.KindMissingScope) {
					return nil, toolerr.FromSlack(err)
				}
				if errors.As(err, &se) && se.Deadline && callersDeadlineFirst(ctx, own) {
					// The wait not made is the caller's (§2.2).
					return nil, toolerr.FromSlack(err)
				}
				if (errors.As(err, &se) && se.Kind == slackapi.KindRateLimited) || own.Err() != nil {
					cut = true
				}
				// An unresolved person is not left out: whether they would
				// be is not known.
				out.Members = append(out.Members, unresolved{id, true})
				continue
			}
			switch {
			case u.Deleted:
				omitted.Deleted++
			case u.IsBot && !includeBots:
				omitted.Bots++
			default:
				out.Members = append(out.Members, u)
			}
		}
		if cut {
			out.Note = "the time bound or Slack's rate limit was reached: the people marked unresolved were not looked up; look them up with get_user, or call again later"
		}
	}
	if omitted != (membersOmitted{}) {
		out.Omitted = &omitted
	}
	if len(out.Members) == 0 && out.NextCursor != "" {
		if out.Note != "" {
			out.Note += "; "
		}
		out.Note += emptyPageNote
	}
	return out, nil
}

func errCancelled() error {
	return mcptool.NewError(toolerr.CodeUnreachable, "the call was cancelled")
}

// membersErr names what cut the check of membership or the read of
// members: the caller, list_members' own bound, or Slack.
func membersErr(ctx, own context.Context, err error) error {
	if ctx.Err() != nil {
		return errCancelled()
	}
	var se *slackapi.Error
	if errors.As(err, &se) && se.Deadline && callersDeadlineFirst(ctx, own) {
		return toolerr.FromSlack(err)
	}
	if own.Err() != nil || (errors.As(err, &se) && se.Deadline) {
		return mcptool.NewError(toolerr.CodeUnreachable, fmt.Sprintf("list_members' bound of %d seconds was reached before the members were read; call again later", MembersSeconds))
	}
	return toolerr.FromSlack(err)
}

// callersDeadlineFirst reports whether the caller's deadline is not after
// the tool's own: a wait refused then is the caller's (design §2.2).
func callersDeadlineFirst(caller, own context.Context) bool {
	cd, ok := caller.Deadline()
	if !ok {
		return false
	}
	od, ok := own.Deadline()
	return ok && !cd.After(od)
}
