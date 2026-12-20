// Package catchup reads back what the connection may have missed (design
// §4.5): for a watched post, the replies after a time and the reactions not
// yet reported; in the bot's channels and DMs, the mentions of the bot and
// the DMs to it; at no more than 40 Web API calls a minute.
package catchup

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

// Caller is the reading client (slackapi.Reader).
type Caller interface {
	Call(ctx context.Context, m slackapi.Method, args slackapi.Args) (*slackapi.Response, error)
}

// The bounds (design §4.5).
const (
	CallsPerMinute   = 40
	MaxDepth         = 7 * 24 * time.Hour
	MaxPairsPerPost  = 1000
	repliesPageLimit = 200
	historyPageLimit = 200
	convsPageLimit   = 200
)

// Types is the kinds of conversation users.conversations may list and
// conversations.history may read with these permissions (design §4.5 step 2):
// a kind needs both its read and its history permission.
func Types(scopes []string) string {
	has := map[string]bool{}
	for _, s := range scopes {
		has[s] = true
	}
	var out []string
	for _, k := range []struct{ kind, read, history string }{
		{"public_channel", "channels:read", "channels:history"},
		{"private_channel", "groups:read", "groups:history"},
		{"im", "im:read", "im:history"},
	} {
		if has[k.read] && has[k.history] {
			out = append(out, k.kind)
		}
	}
	return strings.Join(out, ",")
}

// Options are a reader's.
type Options struct {
	Slack Caller
	Bot   events.Bot
	// Emit queues a notice, waiting for room; an error stops the run.
	Emit func(ctx context.Context, n events.Notice) error
	// Reported is the set of reaction pairs already reported.
	Reported *Reported
	// Interval is the least time between calls; zero means 60 s / 40.
	Interval time.Duration
	Now      func() time.Time
	Sleep    func(ctx context.Context, d time.Duration) error
	Log      func(string)
}

// Reader reads posts back.
type Reader struct {
	o    Options
	last time.Time
}

// New returns a reader.
func New(o Options) *Reader {
	if o.Interval <= 0 {
		o.Interval = time.Minute / CallsPerMinute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	if o.Log == nil {
		o.Log = func(string) {}
	}
	return &Reader{o: o}
}

func (r *Reader) call(ctx context.Context, m slackapi.Method, args slackapi.Args) (*slackapi.Response, error) {
	if !r.last.IsZero() {
		if wait := r.o.Interval - r.o.Now().Sub(r.last); wait > 0 {
			if err := r.o.Sleep(ctx, wait); err != nil {
				return nil, err
			}
		}
	}
	r.last = r.o.Now()
	return r.o.Slack.Call(ctx, m, args)
}

// gone: the post or its channel cannot be read any more; it is skipped.
func gone(err error) bool {
	var se *slackapi.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Kind {
	case slackapi.KindNotInChannel, slackapi.KindMissingScope:
		return true
	}
	switch se.Slack {
	case "channel_not_found", "thread_not_found", "message_not_found", "not_in_channel", "is_archived":
		return true
	}
	return false
}

// Posts reads each post back from start, newest first (design §4.5 step 1).
// A post that cannot be read any more is skipped and logged; any other error
// stops the run and is returned. own, when not nil, is given the bot's own
// posts found in the threads read (the jsonl form).
func (r *Reader) Posts(ctx context.Context, posts []events.Post, start time.Time, own func(events.Post)) error {
	sorted := append([]events.Post(nil), posts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].TS > sorted[j].TS })
	for _, p := range sorted {
		if err := r.Post(ctx, p, start, own); err != nil {
			return err
		}
	}
	return nil
}

// Post reads one post back: its replies after oldest, then its reactions.
// own is as for Posts.
func (r *Reader) Post(ctx context.Context, p events.Post, oldest time.Time, own func(events.Post)) error {
	err := r.replies(ctx, p, oldest, own)
	if err == nil {
		err = r.reactions(ctx, p)
	}
	if gone(err) {
		r.o.Log(fmt.Sprintf("catchup: a watched post in %s cannot be read (%v); skipped", p.Channel, err))
		return nil
	}
	return err
}

func (r *Reader) replies(ctx context.Context, p events.Post, oldest time.Time, own func(events.Post)) error {
	cursor := ""
	for {
		args := slackapi.Args{"channel": p.Channel, "ts": p.TS, "limit": repliesPageLimit, "oldest": events.TSOf(oldest)}
		if cursor != "" {
			args["cursor"] = cursor
		}
		resp, err := r.call(ctx, slackapi.ConversationsReplies, args)
		if err != nil {
			return err
		}
		var page struct {
			Messages []events.Message `json:"messages"`
			HasMore  bool             `json:"has_more"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := resp.Decode(&page); err != nil {
			return err
		}
		for _, m := range page.Messages {
			if own != nil && m.TS != p.TS && r.o.Bot.Own(m.User, m.BotID) && events.ValidTS(m.TS) {
				if at, _ := events.TSTime(m.TS); at.After(oldest) {
					own(events.Post{Channel: p.Channel, TS: m.TS})
				}
				continue
			}
			// The parent heads every page (measured); ReplyOf drops it.
			n, ok := r.o.Bot.ReplyOf(m, p.Channel, func(q events.Post) bool { return q == p })
			if !ok {
				continue
			}
			if at, _ := events.TSTime(n.TS); !at.After(oldest) {
				continue
			}
			if err := r.o.Emit(ctx, n); err != nil {
				return err
			}
		}
		if !page.HasMore || page.Meta.NextCursor == "" {
			return nil
		}
		if page.Meta.NextCursor == cursor {
			return &slackapi.Error{Kind: slackapi.KindBadResponse, Slack: "repeated_cursor"}
		}
		cursor = page.Meta.NextCursor
	}
}

// Conversations is design §4.5 step 2: in each channel and DM the bot is in
// (of the kinds types names), the posts since start that mention the bot,
// the DMs to it, and the replies since start that do, in threads skip does
// not name (the watched posts' threads were read in step 1). own, when not
// nil, is given the bot's own posts it finds (the jsonl form); the caller
// reads those back. A conversation that cannot be read is skipped and
// logged; any other error stops the run.
func (r *Reader) Conversations(ctx context.Context, start time.Time, types string, skip func(events.Post) bool, own func(events.Post)) error {
	if types == "" {
		return nil
	}
	type conv struct {
		ID   string `json:"id"`
		IsIM bool   `json:"is_im"`
		User string `json:"user"`
	}
	var convs []conv
	cursor := ""
	for {
		args := slackapi.Args{"types": types, "limit": convsPageLimit, "exclude_archived": true}
		if cursor != "" {
			args["cursor"] = cursor
		}
		resp, err := r.call(ctx, slackapi.UsersConversations, args)
		if err != nil {
			return err
		}
		var page struct {
			Channels []conv `json:"channels"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := resp.Decode(&page); err != nil {
			return err
		}
		convs = append(convs, page.Channels...)
		if page.Meta.NextCursor == "" {
			break
		}
		if page.Meta.NextCursor == cursor {
			return &slackapi.Error{Kind: slackapi.KindBadResponse, Slack: "repeated_cursor"}
		}
		cursor = page.Meta.NextCursor
	}
	for _, c := range convs {
		if !events.ValidChannel(c.ID) || (c.IsIM && c.User == events.Slackbot) {
			// The DM with Slackbot is listed but a bot token cannot read it
			// (channel_not_found, Phase 3 check 2026-12-20).
			continue
		}
		err := r.conversation(ctx, c.ID, c.IsIM, start, skip, own)
		if gone(err) {
			r.o.Log(fmt.Sprintf("catchup: %s cannot be read (%v); skipped", c.ID, err))
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func never(events.Post) bool { return false }

// talk reports one message read back: a mention or DM, or the bot's own post.
func (r *Reader) talk(ctx context.Context, m events.Message, channel string, im bool, own func(events.Post)) error {
	if m.Channel == "" {
		m.Channel = channel
	}
	if r.o.Bot.Own(m.User, m.BotID) {
		if own != nil && events.ValidTS(m.TS) {
			own(events.Post{Channel: channel, TS: m.TS})
		}
		return nil
	}
	s := r.o.Bot.Sort(m, channel, im, false, never)
	if !s.Ok {
		return nil
	}
	return r.o.Emit(ctx, s.Notice)
}

func (r *Reader) conversation(ctx context.Context, channel string, im bool, start time.Time, skip func(events.Post) bool, own func(events.Post)) error {
	oldest := events.TSOf(start)
	cursor := ""
	var threads []string
	for {
		args := slackapi.Args{"channel": channel, "limit": historyPageLimit, "oldest": oldest}
		if cursor != "" {
			args["cursor"] = cursor
		}
		resp, err := r.call(ctx, slackapi.ConversationsHistory, args)
		if err != nil {
			return err
		}
		var page struct {
			Messages []events.Message `json:"messages"`
			HasMore  bool             `json:"has_more"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := resp.Decode(&page); err != nil {
			return err
		}
		for _, m := range page.Messages {
			if err := r.talk(ctx, m, channel, im, own); err != nil {
				return err
			}
			if m.ThreadTS == m.TS && events.ValidTS(m.TS) && !skip(events.Post{Channel: channel, TS: m.TS}) {
				if at, ok := events.TSTime(m.LatestReply); ok && at.After(start) {
					threads = append(threads, m.TS)
				}
			}
		}
		if !page.HasMore || page.Meta.NextCursor == "" {
			break
		}
		if page.Meta.NextCursor == cursor {
			return &slackapi.Error{Kind: slackapi.KindBadResponse, Slack: "repeated_cursor"}
		}
		cursor = page.Meta.NextCursor
	}
	// conversations.history returns only parents; replies since start that
	// mention the bot are read from their threads. A thread whose parent is
	// older than start is not listed by history, so a parent older than the
	// range with a new reply is read only when it is watched (step 1).
	for _, ts := range threads {
		if err := r.thread(ctx, channel, ts, im, start, own); err != nil {
			if gone(err) {
				continue
			}
			return err
		}
	}
	return nil
}

func (r *Reader) thread(ctx context.Context, channel, ts string, im bool, start time.Time, own func(events.Post)) error {
	cursor := ""
	for {
		args := slackapi.Args{"channel": channel, "ts": ts, "limit": repliesPageLimit, "oldest": events.TSOf(start)}
		if cursor != "" {
			args["cursor"] = cursor
		}
		resp, err := r.call(ctx, slackapi.ConversationsReplies, args)
		if err != nil {
			return err
		}
		var page struct {
			Messages []events.Message `json:"messages"`
			HasMore  bool             `json:"has_more"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := resp.Decode(&page); err != nil {
			return err
		}
		for _, m := range page.Messages {
			// The parent heads every page and was read with the history.
			if m.TS == ts {
				continue
			}
			if at, _ := events.TSTime(m.TS); !at.After(start) {
				continue
			}
			if err := r.talk(ctx, m, channel, im, own); err != nil {
				return err
			}
		}
		if !page.HasMore || page.Meta.NextCursor == "" {
			return nil
		}
		if page.Meta.NextCursor == cursor {
			return &slackapi.Error{Kind: slackapi.KindBadResponse, Slack: "repeated_cursor"}
		}
		cursor = page.Meta.NextCursor
	}
}

func (r *Reader) reactions(ctx context.Context, p events.Post) error {
	resp, err := r.call(ctx, slackapi.ReactionsGet, slackapi.Args{"channel": p.Channel, "timestamp": p.TS, "full": true})
	if err != nil {
		return err
	}
	var got struct {
		Message struct {
			Reactions []struct {
				Name  string   `json:"name"`
				Users []string `json:"users"`
			} `json:"reactions"`
		} `json:"message"`
	}
	if err := resp.Decode(&got); err != nil {
		return err
	}
	for _, re := range got.Message.Reactions {
		for _, u := range re.Users {
			if !events.ValidUser(u) || u == r.o.Bot.User || re.Name == "" {
				continue
			}
			if r.o.Reported.Has(p, re.Name, u) {
				continue
			}
			n := events.Notice{Kind: events.Reaction, Channel: p.Channel, ItemTS: p.TS, User: u, Reaction: re.Name}
			if err := r.o.Emit(ctx, n); err != nil {
				return err
			}
			// Added only once queued (design §4.5).
			r.o.Reported.Add(p, re.Name, u)
		}
	}
	return nil
}

// Reported is the set of reaction pairs reported, per post (design §4.5):
// 1,000 pairs a post, kept only for watched posts.
type Reported struct {
	mu    sync.Mutex
	Pairs map[string][]string `json:"pairs"` // "channel:ts" → "name\x00user"
	index map[string]map[string]bool
}

// NewReported returns an empty set.
func NewReported() *Reported { return &Reported{Pairs: map[string][]string{}} }

func postKey(p events.Post) string { return p.Channel + ":" + p.TS }

func (s *Reported) build() {
	if s.index != nil {
		return
	}
	if s.Pairs == nil {
		s.Pairs = map[string][]string{}
	}
	s.index = map[string]map[string]bool{}
	for k, list := range s.Pairs {
		m := map[string]bool{}
		for _, pair := range list {
			m[pair] = true
		}
		s.index[k] = m
	}
}

// Has reports whether name by user on p was reported.
func (s *Reported) Has(p events.Post, name, user string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.build()
	return s.index[postKey(p)][name+"\x00"+user]
}

// Add records name by user on p, dropping the post's oldest pair past 1,000.
func (s *Reported) Add(p events.Post, name, user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.build()
	k, pair := postKey(p), name+"\x00"+user
	if s.index[k] == nil {
		s.index[k] = map[string]bool{}
	}
	if s.index[k][pair] {
		return
	}
	s.index[k][pair] = true
	s.Pairs[k] = append(s.Pairs[k], pair)
	if len(s.Pairs[k]) > MaxPairsPerPost {
		delete(s.index[k], s.Pairs[k][0])
		s.Pairs[k] = s.Pairs[k][1:]
	}
}

// Keep drops the sets of posts not in watched.
func (s *Reported) Keep(watched []events.Post) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.build()
	keep := map[string]bool{}
	for _, p := range watched {
		keep[postKey(p)] = true
	}
	for k := range s.Pairs {
		if !keep[k] {
			delete(s.Pairs, k)
			delete(s.index, k)
		}
	}
}

// Snapshot is a copy to write to disk.
func (s *Reported) Snapshot() map[string][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string][]string, len(s.Pairs))
	for k, v := range s.Pairs {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// Load replaces the set with saved pairs.
func (s *Reported) Load(pairs map[string][]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Pairs, s.index = pairs, nil
	s.build()
}
