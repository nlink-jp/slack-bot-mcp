// Package catchup reads back what the connection may have missed (design
// §4.5): for a watched post, the replies after a time and the reactions not
// yet reported, at no more than 40 Web API calls a minute.
package catchup

import (
	"context"
	"errors"
	"fmt"
	"sort"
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
)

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
// stops the run and is returned.
func (r *Reader) Posts(ctx context.Context, posts []events.Post, start time.Time) error {
	sorted := append([]events.Post(nil), posts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].TS > sorted[j].TS })
	for _, p := range sorted {
		if err := r.Post(ctx, p, start); err != nil {
			return err
		}
	}
	return nil
}

// Post reads one post back: its replies after oldest, then its reactions.
func (r *Reader) Post(ctx context.Context, p events.Post, oldest time.Time) error {
	err := r.replies(ctx, p, oldest)
	if err == nil {
		err = r.reactions(ctx, p)
	}
	if gone(err) {
		r.o.Log(fmt.Sprintf("catchup: a watched post in %s cannot be read (%v); skipped", p.Channel, err))
		return nil
	}
	return err
}

func (r *Reader) replies(ctx context.Context, p events.Post, oldest time.Time) error {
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
