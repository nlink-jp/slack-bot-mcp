package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/slack-bot-mcp/internal/ratewin"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// search_joined's bounds (design §3.4).
const (
	MaxQueryJoined    = 200
	MaxSearchChannels = 20
	MaxSearchCalls    = 200
	MaxSearchMessages = 20000
	MaxUnreadListed   = 50
	searchPage        = 200
)

type joinedArgs struct {
	Query      *string  `json:"query"`
	User       *string  `json:"user"`
	Channels   []string `json:"channels"`
	Days       *int     `json:"days"`
	Limit      *int     `json:"limit"`
	MaxSeconds *int     `json:"max_seconds"`
}

type foundMessage struct {
	Channel string `json:"channel"`
	message
}

type threadRef struct {
	Channel  string `json:"channel"`
	ThreadTS string `json:"thread_ts"`
}

type incomplete struct {
	Reason              string      `json:"reason"`
	ChannelsUnread      []string    `json:"channels_unread"`
	ChannelsUnreadTotal int         `json:"channels_unread_total"`
	ThreadsUnread       []threadRef `json:"threads_unread"`
	ThreadsUnreadTotal  int         `json:"threads_unread_total"`
}

type scanned struct {
	Channels int `json:"channels"`
	Threads  int `json:"threads"`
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

// searchSecond is one of max_seconds' seconds; a test shortens it.
var searchSecond = time.Second

// searchCallCap is the call bound for max_seconds: what the window lets
// search_joined hold before its deadline, at most MaxSearchCalls (§3.4).
func searchCallCap(maxSeconds int) int {
	return min(MaxSearchCalls, ratewin.SearchLimit*((maxSeconds+59)/60))
}

type hit struct {
	channel string
	m       slackMessage
}

type parent struct {
	channel, ts, latest string
}

// joinedSearch is one call of search_joined.
type joinedSearch struct {
	h       *handlers
	caller  context.Context
	want    string
	user    string
	limit   int
	callCap int

	calls   int
	read    int
	reason  string // the first bound reached
	found   []hit
	seen    map[string]bool
	sorted  bool
	parents []parent
	skipped int
	// channelsSkipped counts listed channels that could not be read;
	// listCut is set when the list of channels was not read to its end.
	channelsSkipped int
	listCut         bool
	scanned         scanned
}

// searchJoined reads the history and the thread replies of the bot's
// channels for a text or a person's posts (design §3.4).
func (h *handlers) searchJoined(ctx context.Context, a joinedArgs) (any, error) {
	query := ""
	if a.Query != nil {
		if n := utf8.RuneCountInString(*a.Query); n < 1 || n > MaxQueryJoined {
			return nil, invalid("query", "query is 1 to %d characters", MaxQueryJoined)
		}
		query = *a.Query
	}
	user := ""
	if a.User != nil {
		if err := checkUser("user", *a.User); err != nil {
			return nil, err
		}
		user = *a.User
	}
	if a.Query == nil && a.User == nil {
		return nil, invalid("query", "give query, user, or both")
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
	maxSeconds, err := checkRange("max_seconds", a.MaxSeconds, 10, 600, 50)
	if err != nil {
		return nil, err
	}

	s := &joinedSearch{h: h, caller: ctx, want: strings.ToLower(query), user: user, limit: limit,
		callCap: searchCallCap(maxSeconds), seen: map[string]bool{}}
	own, cancel := context.WithTimeout(ratewin.WithClass(ctx, ratewin.Search), time.Duration(maxSeconds)*searchSecond)
	defer cancel()
	half, cancelHalf := context.WithTimeout(own, time.Duration(maxSeconds)*searchSecond/2)
	defer cancelHalf()

	named := len(a.Channels) > 0
	var channels []string
	for _, c := range a.Channels {
		if !slices.Contains(channels, c) {
			channels = append(channels, c) // each channel is read once
		}
	}
	var unlisted []string
	if !named {
		if err := s.gone(); err != nil {
			return nil, err
		}
		channels, unlisted, err = h.joinedChannels(s.listPage(half), true)
		if err != nil {
			var ec errCap
			r := ""
			if errors.As(err, &ec) {
				r = ec.reason
			} else {
				var fatal error
				if r, fatal = s.stop(half, err); fatal != nil {
					return nil, fatal
				}
			}
			if r == "" {
				return nil, toolerr.FromSlack(err)
			}
			s.reason = r
			s.listCut = true
			return s.result(nil, nil, unlisted)
		}
	}

	// The channel stage (§3.4 step 1).
	oldest := fmt.Sprintf("%d.000000", time.Now().Add(-time.Duration(days)*24*time.Hour).Unix())
	var unreadChannels []string
	stopped := false // the whole call ends, not only the channel stage
	for i, ch := range channels {
		if s.reason != "" {
			unreadChannels = append(unreadChannels, channels[i:]...)
			break
		}
		state, err := s.readChannel(half, ch, oldest, named)
		if err != nil {
			return nil, err
		}
		switch state {
		case channelRead:
			s.scanned.Channels++
		case channelSkipped:
			s.channelsSkipped++
		default:
			unreadChannels = append(unreadChannels, ch)
		}
	}
	if s.reason == "rate_limited" || own.Err() != nil {
		stopped = true
	}

	// The thread stage (§3.4 steps 2 and 3).
	sort.SliceStable(s.parents, func(i, j int) bool {
		if s.parents[i].latest != s.parents[j].latest {
			return s.parents[i].latest > s.parents[j].latest
		}
		return s.parents[i].channel < s.parents[j].channel
	})
	var unreadThreads []parent
	if stopped {
		unreadThreads = s.parents
	} else {
		for i, p := range s.parents {
			if s.earlyEnd(p.latest) {
				break
			}
			r, err := s.readThread(own, p)
			if err != nil {
				return nil, err
			}
			if r == "skip" {
				s.skipped++
				continue
			}
			if r != "" {
				s.setReason(r)
				unreadThreads = s.parents[i:]
				break
			}
			s.scanned.Threads++
		}
	}
	return s.result(unreadChannels, unreadThreads, unlisted)
}

// What became of a channel in the channel stage.
const (
	channelRead = iota
	channelUnread
	channelSkipped
)

// readChannel reads one channel's history over the range in the channel
// stage: to its end, cut by a bound, or skipped.
func (s *joinedSearch) readChannel(stage context.Context, ch, oldest string, named bool) (int, error) {
	cursor := ""
	for {
		if err := s.gone(); err != nil {
			return channelUnread, err
		}
		if r := s.channelCap(stage); r != "" {
			s.setReason(r)
			return channelUnread, nil
		}
		args := slackapi.Args{"channel": ch, "limit": min(searchPage, MaxSearchMessages/2-s.read), "oldest": oldest}
		setIf(args, "cursor", cursor)
		resp, err := s.call(stage, slackapi.ConversationsHistory, args)
		if err != nil {
			r, fatal := s.stop(stage, err)
			if fatal != nil {
				return channelUnread, fatal
			}
			if r != "" {
				s.setReason(r)
				return channelUnread, nil
			}
			var se *slackapi.Error
			if !named && errors.As(err, &se) && (se.Kind == slackapi.KindNotInChannel || se.Kind == slackapi.KindMissingScope) {
				return channelSkipped, nil // a channel listed a moment ago and gone, or a kind not readable
			}
			return channelUnread, toolerr.FromSlack(err)
		}
		var hist history
		if err := resp.Decode(&hist); err != nil {
			return channelUnread, toolerr.FromSlack(err)
		}
		for _, m := range hist.Messages {
			s.read++
			s.consider(ch, m)
			if m.ThreadTS != "" && m.ThreadTS == m.TS && tsShape.MatchString(m.TS) && tsShape.MatchString(m.LatestReply) {
				s.parents = append(s.parents, parent{ch, m.TS, m.LatestReply})
			}
		}
		if hist.Meta.NextCursor == "" || hist.Meta.NextCursor == cursor {
			return channelRead, nil
		}
		cursor = hist.Meta.NextCursor
	}
}

// readThread reads one thread's replies, newest first (no oldest: the
// parent is in the range, so every reply is). It returns "" when the thread
// was read to its end, "skip" when it cannot be read, or the bound reached.
func (s *joinedSearch) readThread(own context.Context, p parent) (string, error) {
	cursor := ""
	for {
		if err := s.gone(); err != nil {
			return "", err
		}
		if r := s.threadCap(own); r != "" {
			return r, nil
		}
		args := slackapi.Args{"channel": p.channel, "ts": p.ts, "limit": min(searchPage, MaxSearchMessages-s.read)}
		setIf(args, "cursor", cursor)
		resp, err := s.call(own, slackapi.ConversationsReplies, args)
		if err != nil {
			r, fatal := s.stop(own, err)
			if fatal != nil {
				return "", fatal
			}
			if r != "" {
				return r, nil
			}
			var se *slackapi.Error
			if errors.As(err, &se) && (se.Slack == "thread_not_found" || se.Slack == "channel_not_found" || se.Slack == "not_in_channel") {
				return "skip", nil
			}
			return "", toolerr.FromSlack(err)
		}
		var hist history
		if err := resp.Decode(&hist); err != nil {
			return "", toolerr.FromSlack(err)
		}
		for _, m := range hist.Messages {
			if m.TS == p.ts {
				continue // the parent, first on every page
			}
			s.read++
			if m.TS != m.ThreadTS {
				s.consider(p.channel, m)
			}
		}
		if hist.Meta.NextCursor == "" || hist.Meta.NextCursor == cursor {
			return "", nil
		}
		cursor = hist.Meta.NextCursor
	}
}

func (s *joinedSearch) call(ctx context.Context, m slackapi.Method, args slackapi.Args) (*slackapi.Response, error) {
	s.calls++
	return s.h.slack.Read.Call(ctx, m, args)
}

// channelCap is the bound the channel stage has reached: half of each.
// listPage reads one page of the bot's channels in the channel stage. The
// caller gone is checked before the bounds: half ends with the caller too.
func (s *joinedSearch) listPage(stage context.Context) func(slackapi.Method, slackapi.Args) (*slackapi.Response, error) {
	return func(m slackapi.Method, args slackapi.Args) (*slackapi.Response, error) {
		if err := s.gone(); err != nil {
			return nil, err
		}
		if r := s.channelCap(stage); r != "" {
			return nil, errCap{r}
		}
		return s.call(stage, m, args)
	}
}

func (s *joinedSearch) channelCap(stage context.Context) string {
	switch {
	case s.calls >= s.callCap/2:
		return "call_cap"
	case s.read >= MaxSearchMessages/2:
		return "message_cap"
	case stage.Err() != nil:
		return "time_cap"
	}
	return ""
}

func (s *joinedSearch) threadCap(own context.Context) string {
	switch {
	case s.calls >= s.callCap:
		return "call_cap"
	case s.read >= MaxSearchMessages:
		return "message_cap"
	case own.Err() != nil:
		return "time_cap"
	}
	return ""
}

// stop sorts a failed call: the caller gone is an error; a rate limit or a
// deadline is a bound; anything else is for the caller of stop to judge
// (design §2.2, §3.4). Which deadline was reached is decided from the
// contexts, not from the kind of error.
func (s *joinedSearch) stop(stage context.Context, err error) (string, error) {
	if err := s.gone(); err != nil {
		return "", err
	}
	var se *slackapi.Error
	if errors.As(err, &se) && se.Kind == slackapi.KindRateLimited {
		if se.Deadline {
			// The stage's deadline is the earlier of the tool's and the
			// caller's: when it is the caller's, the wait not made is the
			// caller's, and it gets the error.
			if callersDeadlineFirst(s.caller, stage) {
				return "", toolerr.FromSlack(err)
			}
			return "time_cap", nil
		}
		return "rate_limited", nil
	}
	if stage.Err() != nil {
		return "time_cap", nil
	}
	return "", nil
}

// gone is an error once the caller's ctx has ended: the caller gets no
// result then, rather than one cut by a bound (§3.4).
func (s *joinedSearch) gone() error {
	if s.caller.Err() != nil {
		return mcptool.NewError(toolerr.CodeUnreachable, "the call was cancelled")
	}
	return nil
}

func (s *joinedSearch) setReason(r string) {
	if s.reason == "" {
		s.reason = r
	}
}

// consider keeps m when it matches, once per (channel, ts).
func (s *joinedSearch) consider(ch string, m slackMessage) {
	if !s.match(m) {
		return
	}
	key := ch + "\x00" + m.TS
	if s.seen[key] {
		return
	}
	s.seen[key] = true
	s.found = append(s.found, hit{ch, m})
	s.sorted = false
}

func (s *joinedSearch) match(m slackMessage) bool {
	if s.user != "" {
		if m.User != s.user {
			return false
		}
		switch m.Subtype {
		case "", "thread_broadcast", "file_share":
		default:
			return false // a notice (join, leave, topic, pin…) carries user but is not a post
		}
	}
	return s.want == "" || strings.Contains(strings.ToLower(m.Text), s.want)
}

func (s *joinedSearch) sortFound() {
	if s.sorted {
		return
	}
	sort.SliceStable(s.found, func(i, j int) bool {
		if s.found[i].m.TS != s.found[j].m.TS {
			return s.found[i].m.TS > s.found[j].m.TS
		}
		return s.found[i].channel < s.found[j].channel
	})
	s.sorted = true
}

// earlyEnd reports whether no thread from one whose latest reply is latest on
// can give a match newer than the limit-th newest one (§3.4 step 3).
func (s *joinedSearch) earlyEnd(latest string) bool {
	if len(s.found) < s.limit {
		return false
	}
	s.sortFound()
	return s.found[s.limit-1].m.TS > latest
}

func (s *joinedSearch) result(unreadChannels []string, unreadThreads []parent, unlisted []string) (any, error) {
	s.sortFound()
	found := s.found
	if len(found) > s.limit {
		found = found[:s.limit]
	}
	t := truncations{}
	out := joinedResult{Messages: []foundMessage{}, Scanned: s.scanned}
	out.Scanned.Messages = s.read
	truncated := false
	for _, f := range found {
		msg := toMessage(f.m, t)
		truncated = truncated || msg.TextTruncated
		out.Messages = append(out.Messages, foundMessage{Channel: f.channel, message: msg})
	}
	if s.reason != "" {
		inc := &incomplete{Reason: s.reason, ChannelsUnread: []string{}, ThreadsUnread: []threadRef{},
			ChannelsUnreadTotal: len(unreadChannels), ThreadsUnreadTotal: len(unreadThreads)}
		inc.ChannelsUnread = append(inc.ChannelsUnread, unreadChannels[:min(len(unreadChannels), MaxUnreadListed)]...)
		for _, p := range unreadThreads[:min(len(unreadThreads), MaxUnreadListed)] {
			inc.ThreadsUnread = append(inc.ThreadsUnread, threadRef{p.channel, p.ts})
		}
		out.Incomplete = inc
	}
	var notes []string
	if n := unlistedNote(unlisted); n != "" {
		notes = append(notes, n)
	}
	if s.listCut {
		notes = append(notes, "the list of the bot's channels could not be read to its end, so no channel was searched: search again, or name channels")
	}
	if s.channelsSkipped > 0 {
		notes = append(notes, fmt.Sprintf("%d channels could not be read to their end (the bot left, or it may not read that kind) and were skipped; matches in what was read before are kept", s.channelsSkipped))
	}
	if s.skipped > 0 {
		notes = append(notes, fmt.Sprintf("%d threads could not be read (deleted, or the bot left the channel) and were skipped", s.skipped))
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
