// Package events sorts Slack's events into what the watch reports (design
// §4.2, §4.3): replies under watched posts and reactions on them. Mentions
// and DMs come in Phase 3.
package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Kind is what a notice reports.
type Kind string

// The kinds.
const (
	Reply    Kind = "reply"
	Reaction Kind = "reaction"
)

// Notice is one thing to report.
type Notice struct {
	Kind    Kind
	Channel string
	// Reply: the reply's ts and its parent's. Reaction: ItemTS is the post.
	TS       string
	ThreadTS string
	ItemTS   string
	User     string
	Text     string
	Reaction string // Slack's name
	// EventTS: a live reaction's event_ts; empty when catchup found it.
	EventTS string
}

// Key is the dedup key: the same thing found live and by catchup has the
// same key (design §4.3).
func (n Notice) Key() string {
	if n.Kind == Reaction {
		return "reaction:" + n.Channel + ":" + n.ItemTS + ":" + n.User + ":" + n.Reaction
	}
	return "msg:" + n.Channel + ":" + n.TS
}

// Post is a watched post.
type Post struct {
	Channel string `json:"channel"`
	TS      string `json:"ts"`
}

var (
	channelID = regexp.MustCompile(`^[CGD][A-Z0-9]{2,20}$`)
	userID    = regexp.MustCompile(`^[UW][A-Z0-9]{2,20}$`)
	botID     = regexp.MustCompile(`^B[A-Z0-9]{2,20}$`)
	tsShape   = regexp.MustCompile(`^\d{10}\.\d{6}$`)
)

// ValidChannel and ValidTS check Slack's shapes.
func ValidChannel(s string) bool { return channelID.MatchString(s) }

// ValidTS checks a message timestamp's shape.
func ValidTS(s string) bool { return tsShape.MatchString(s) }

// ValidUser checks a user ID's shape.
func ValidUser(s string) bool { return userID.MatchString(s) }

// ValidBot checks a bot ID's shape.
func ValidBot(s string) bool { return botID.MatchString(s) }

// TSTime is the time a ts names.
func TSTime(ts string) (time.Time, bool) {
	if !ValidTS(ts) {
		return time.Time{}, false
	}
	sec, _ := strconv.ParseInt(ts[:10], 10, 64)
	usec, _ := strconv.ParseInt(ts[11:], 10, 64)
	return time.Unix(sec, usec*1000).UTC(), true
}

// TSOf is the ts of a time, for a Web API's oldest.
func TSOf(t time.Time) string {
	if t.Unix() < 0 {
		return "0000000000.000000"
	}
	return fmt.Sprintf("%010d.%06d", t.Unix(), t.Nanosecond()/1000)
}

// Bot is the bot's own identity, from auth.test.
type Bot struct {
	User string // U…
	ID   string // B…
}

// Own reports whether a message's author is the bot.
func (b Bot) Own(user, bot string) bool {
	return (user != "" && user == b.User) || (bot != "" && bot == b.ID)
}

// keptSubtype: subtypes that are still a person's post (design §4.2).
func keptSubtype(s string) bool {
	return s == "" || s == "file_share" || s == "thread_broadcast"
}

// Message is the part of a message the watch reads, live or from the Web API.
type Message struct {
	Type     string `json:"type"`
	Subtype  string `json:"subtype"`
	Channel  string `json:"channel"`
	User     string `json:"user"`
	BotID    string `json:"bot_id"`
	Text     string `json:"text"`
	TS       string `json:"ts"`
	ThreadTS string `json:"thread_ts"`
}

// ReplyOf sorts a message: a reply under a watched post, or nothing. channel
// is used when the message does not name one (the Web API's replies).
func (b Bot) ReplyOf(m Message, channel string, watched func(Post) bool) (Notice, bool) {
	if m.Channel == "" {
		m.Channel = channel
	}
	if b.Own(m.User, m.BotID) || !keptSubtype(m.Subtype) {
		return Notice{}, false
	}
	if !ValidChannel(m.Channel) || !ValidTS(m.TS) || !ValidTS(m.ThreadTS) || m.TS == m.ThreadTS || !ValidUser(m.User) {
		return Notice{}, false
	}
	if !watched(Post{m.Channel, m.ThreadTS}) {
		return Notice{}, false
	}
	return Notice{Kind: Reply, Channel: m.Channel, TS: m.TS, ThreadTS: m.ThreadTS, User: m.User, Text: m.Text}, true
}

// Payload is an events_api payload's outer part.
type Payload struct {
	EventID   string          `json:"event_id"`
	EventTime int64           `json:"event_time"`
	Event     json.RawMessage `json:"event"`
}

type reactionEvent struct {
	Type     string `json:"type"`
	User     string `json:"user"`
	Reaction string `json:"reaction"`
	EventTS  string `json:"event_ts"`
	Item     struct {
		Type    string `json:"type"`
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	} `json:"item"`
}

// Sorter sorts live events. It remembers the last 10,000 event IDs.
type Sorter struct {
	Bot     Bot
	Watched func(Post) bool
	seen    *Recent
}

// NewSorter returns a sorter.
func NewSorter(bot Bot, watched func(Post) bool) *Sorter {
	return &Sorter{Bot: bot, Watched: watched, seen: NewRecent(10000)}
}

// Result is what one event comes to.
type Result struct {
	EventID string
	// At is when it happened, for the range catchup must read if it is not
	// kept: event_time, else now.
	At time.Time
	// Notice, when Ok; when Candidate, the notice it would be.
	Notice Notice
	Ok     bool
	// Duplicate: the event ID was seen before.
	Duplicate bool
	// Candidate: a reply or reaction it may be once the watched list is
	// known (design §4.1 step 7); set when not Ok.
	Candidate bool
	// Dropped names why a malformed event was dropped, for the log.
	Dropped string
}

// Sort reads one payload. It does not mark the event as seen: the caller
// calls Seen once the event is kept.
func (s *Sorter) Sort(raw json.RawMessage, now time.Time) Result {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Event) == 0 {
		return Result{At: now, Dropped: "a payload without an event"}
	}
	r := Result{EventID: p.EventID, At: now}
	if p.EventTime > 0 {
		r.At = time.Unix(p.EventTime, 0).UTC()
	}
	if p.EventID != "" && s.seen.Has(p.EventID) {
		r.Duplicate = true
		return r
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(p.Event, &head) != nil {
		r.Dropped = "an event that is not an object"
		return r
	}
	switch head.Type {
	case "message":
		var m Message
		if json.Unmarshal(p.Event, &m) != nil {
			r.Dropped = "a message event of the wrong shape"
			return r
		}
		r.Notice, r.Ok = s.Bot.ReplyOf(m, "", s.Watched)
		if !r.Ok {
			r.Notice, r.Candidate = s.Bot.ReplyOf(m, "", func(Post) bool { return true })
		}
	case "reaction_added":
		var e reactionEvent
		if json.Unmarshal(p.Event, &e) != nil {
			r.Dropped = "a reaction event of the wrong shape"
			return r
		}
		r.Notice, r.Ok = s.reaction(e, s.Watched)
		if !r.Ok {
			r.Notice, r.Candidate = s.reaction(e, func(Post) bool { return true })
		}
	}
	return r
}

func (s *Sorter) reaction(e reactionEvent, watched func(Post) bool) (Notice, bool) {
	if e.Item.Type != "message" || !ValidChannel(e.Item.Channel) || !ValidTS(e.Item.TS) || !ValidUser(e.User) ||
		e.User == s.Bot.User || e.Reaction == "" || strings.ContainsAny(e.Reaction, "\x00\n") {
		return Notice{}, false
	}
	if !watched(Post{e.Item.Channel, e.Item.TS}) {
		return Notice{}, false
	}
	n := Notice{Kind: Reaction, Channel: e.Item.Channel, ItemTS: e.Item.TS, User: e.User, Reaction: e.Reaction}
	if ValidTS(e.EventTS) {
		n.EventTS = e.EventTS
	}
	return n, true
}

// ErrDropped: a sink could not send a notice in its form and dropped it,
// having logged why; the notice counts as handled.
var ErrDropped = errors.New("the notice cannot be sent and was dropped")

// Post is the watched post a notice belongs to.
func (n Notice) Post() Post {
	if n.Kind == Reaction {
		return Post{n.Channel, n.ItemTS}
	}
	return Post{n.Channel, n.ThreadTS}
}

// Seen marks an event ID as handled.
func (s *Sorter) Seen(id string) {
	if id != "" {
		s.seen.Add(id)
	}
}

// Recent is a set that keeps the last n entries added.
type Recent struct {
	n    int
	set  map[string]struct{}
	ring []string
	next int
}

// NewRecent returns a set of n entries.
func NewRecent(n int) *Recent {
	return &Recent{n: n, set: make(map[string]struct{}, n), ring: make([]string, 0, n)}
}

// Has reports whether k is in the set.
func (r *Recent) Has(k string) bool { _, ok := r.set[k]; return ok }

// Add puts k in, dropping the oldest entry past n.
func (r *Recent) Add(k string) {
	if r.Has(k) {
		return
	}
	if len(r.ring) < r.n {
		r.ring = append(r.ring, k)
	} else {
		delete(r.set, r.ring[r.next])
		r.ring[r.next] = k
		r.next = (r.next + 1) % r.n
	}
	r.set[k] = struct{}{}
}
