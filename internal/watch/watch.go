// Package watch runs the watch (design §4): it keeps the Socket Mode
// connection, sorts its events, hands what it finds to the sink, and reads
// back what the connection may have missed. It reads Slack and never writes
// to it.
package watch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/catchup"
	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/socketmode"
	"github.com/nlink-jp/slack-bot-mcp/internal/state"
)

// The bounds (design §4.1, §4.4, §4.5, §4.7).
const (
	MaxWatched    = 2000
	MaxBuffered   = 1000
	OwnPostsAge   = 7 * 24 * time.Hour
	Margin        = 120 * time.Second
	AliveEvery    = 30 * time.Second
	RetryFirst    = time.Minute
	RetryMost     = 10 * time.Minute
	recentKeys    = 10000
	sourceSocket  = "socket"
	sourceCatchup = "catchup"
)

// Sink takes what the watch finds (los.Sink).
type Sink interface {
	// Offer queues a notice without waiting; state.ErrQueueFull when full.
	Offer(events.Notice) error
	// Room is closed when the queue next has room.
	Room() <-chan struct{}
	// Fault reports a fault's start or end.
	Fault(source, reason string, on bool)
	// Split reports a confirmed split of the app's events (on) or its end
	// (design §5.6), with Slack's count and this watch's.
	Split(on bool, num, own int)
	// Gap reports a range older than 7 days that was not read back; the
	// watch has logged it.
	Gap(from, to time.Time)
	// Run sends and reads until the sink's input ends; onWatch gets the
	// watched posts each time they are given.
	Run(ctx context.Context, onWatch func([]events.Post)) error
}

// Options are the watch's.
type Options struct {
	Dir    *state.Dir
	Bot    events.Bot
	Slack  catchup.Caller // the bot token's reader
	Sink   Sink
	Socket socketmode.Options
	Log    func(string)
	Now    func() time.Time
	// Catchup tunes the reader (tests); Slack, Bot, Emit and Reported are set here.
	Catchup catchup.Options
	// Retry is the wait before the n-th retry of a catchup (n from 1); the
	// default is 1 min doubling to 10 min.
	Retry func(n int) time.Duration
	// Types is the kinds of conversation catchup reads for mentions and DMs
	// (catchup.Types of the bot token's permissions); "" reads none.
	Types string
	// OwnPosts is the jsonl form: the watched posts are the bot's own posts
	// (design §4.4), not los's.
	OwnPosts bool
}

type ownPost struct {
	Channel string    `json:"channel"`
	TS      string    `json:"ts"`
	Seen    time.Time `json:"seen"`
}

type ownPostsFile struct {
	Posts []ownPost `json:"posts"`
}

type coverage struct {
	UncoveredSince *time.Time `json:"uncovered_since"`
}

type alive struct {
	At time.Time `json:"at"`
}

type watchedFile struct {
	Posts []events.Post `json:"posts"`
}

// held is a reply or reaction kept until los names the watched posts; alt is
// what it is if its post is not watched (a mention or DM in a thread).
type held struct {
	n     events.Notice
	alt   events.Notice
	okAlt bool
}

// watcher is the watch's state. mu guards everything below it.
type watcher struct {
	o      Options
	sorter *events.Sorter
	rep    *catchup.Reported

	mu            sync.Mutex
	alive         time.Time
	aliveWritten  time.Time
	uncovered     *time.Time
	taints        int // bumped whenever something may have been missed
	watched       map[events.Post]bool
	watchedList   []events.Post
	watchReceived bool
	buffer        []held
	bufferDropped bool
	keys          *events.Recent
	connected     bool
	split         bool
	jobs          chan struct{}
	full          bool
	singles       []events.Post
	replay        []events.Notice
	own           []ownPost
	gapFrom       time.Time // the last gap reported
}

// Run runs the watch until the sink's input ends or ctx ends, then closes the
// connection with the close handshake and writes its state.
func Run(ctx context.Context, o Options) error {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = func(string) {}
	}
	if o.Retry == nil {
		o.Retry = func(n int) time.Duration {
			d := RetryFirst
			for i := 1; i < n && d < RetryMost; i++ {
				d *= 2
			}
			return min(d, RetryMost)
		}
	}
	o.Dir.Log = o.Log
	w := &watcher{o: o, rep: catchup.NewReported(), watched: map[events.Post]bool{}, keys: events.NewRecent(recentKeys), jobs: make(chan struct{}, 1)}
	w.sorter = events.NewSorter(o.Bot, func(p events.Post) bool { return w.watched[p] })
	w.load()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	sinkErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		sinkErr <- o.Sink.Run(ctx, w.onWatch)
		cancel()
	}()
	wg.Add(1)
	go func() { defer wg.Done(); w.catchupLoop(ctx) }()

	so := o.Socket
	socketmode.New(so, (*handler)(w)).Run(ctx)
	cancel()
	wg.Wait()
	w.save()
	select {
	case err := <-sinkErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	default:
	}
	return nil
}

// load reads the state files (design §4.7) and opens the range that may have
// been missed while the watch was not running.
func (w *watcher) load() {
	var a alive
	if w.o.Dir.Read(state.AliveFile, &a) {
		w.alive = a.At
	}
	var c coverage
	if w.o.Dir.Read(state.CoverageFile, &c) {
		w.uncovered = c.UncoveredSince
	}
	if w.o.OwnPosts {
		var of ownPostsFile
		if w.o.Dir.Read(state.OwnPostsFile, &of) {
			w.own = of.Posts
		}
		w.pruneOwn()
		w.watchReceived = true
	} else {
		var wf watchedFile
		if w.o.Dir.Read(state.WatchedFile, &wf) {
			w.setWatched(wf.Posts)
		}
	}
	var pairs map[string][]string
	if w.o.Dir.Read(state.ReactionsFile, &pairs) {
		w.rep.Load(pairs)
	}
	if w.uncovered == nil && !w.alive.IsZero() {
		at := w.alive
		w.setUncovered(&at)
	}
}

func (w *watcher) save() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.alive.IsZero() {
		w.write(state.AliveFile, alive{w.alive})
	}
	w.write(state.CoverageFile, coverage{w.uncovered})
	w.write(state.ReactionsFile, w.rep.Snapshot())
}

func (w *watcher) write(name string, v any) {
	if err := w.o.Dir.Write(name, v); err != nil {
		w.o.Log(fmt.Sprintf("watch: %s could not be written: %v", name, err))
	}
}

func (w *watcher) setUncovered(at *time.Time) {
	w.uncovered = at
	w.write(state.CoverageFile, coverage{at})
}

// taint records that what happened after at may have been missed: the range
// to read back starts no later than at (design §4.5).
func (w *watcher) taint(at time.Time) {
	w.taints++
	if w.uncovered == nil || at.Before(*w.uncovered) {
		w.setUncovered(&at)
	}
	// A range is open: catchup reads it as soon as it can (design §4.5).
	w.poke()
}

// pruneOwn drops the bot's own posts seen more than 7 days ago and the
// oldest past 2,000, and makes the rest the watched posts (design §4.4).
func (w *watcher) pruneOwn() {
	floor := w.o.Now().Add(-OwnPostsAge)
	kept := w.own[:0]
	seen := map[events.Post]bool{}
	for _, p := range w.own {
		post := events.Post{Channel: p.Channel, TS: p.TS}
		if p.Seen.Before(floor) || seen[post] || !events.ValidChannel(p.Channel) || !events.ValidTS(p.TS) {
			continue
		}
		seen[post] = true
		kept = append(kept, p)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].TS > kept[j].TS })
	if len(kept) > MaxWatched {
		kept = kept[:MaxWatched]
	}
	w.own = kept
	posts := make([]events.Post, len(kept))
	for i, p := range kept {
		posts[i] = events.Post{Channel: p.Channel, TS: p.TS}
	}
	w.setWatched(posts)
	w.rep.Keep(w.watchedList)
}

// ownPost records a post of the bot's own as watched (the jsonl form); w.mu
// is held. It reports whether the post is new.
func (w *watcher) ownPost(p events.Post) bool {
	if !w.o.OwnPosts || w.watched[p] {
		return false
	}
	w.own = append(w.own, ownPost{Channel: p.Channel, TS: p.TS, Seen: w.o.Now()})
	w.pruneOwn()
	w.write(state.OwnPostsFile, ownPostsFile{w.own})
	return w.watched[p]
}

func (w *watcher) setWatched(posts []events.Post) {
	sort.Slice(posts, func(i, j int) bool { return posts[i].TS > posts[j].TS })
	if len(posts) > MaxWatched {
		w.o.Log(fmt.Sprintf("watch: %d watched posts past %d, the oldest, are not watched", len(posts)-MaxWatched, MaxWatched))
		posts = posts[:MaxWatched]
	}
	w.watchedList = posts
	w.watched = make(map[events.Post]bool, len(posts))
	for _, p := range posts {
		w.watched[p] = true
	}
}

// onWatch takes los's watched posts (design §4.4).
func (w *watcher) onWatch(posts []events.Post) {
	w.mu.Lock()
	defer w.mu.Unlock()
	old := w.watched
	w.setWatched(posts)
	w.write(state.WatchedFile, watchedFile{w.watchedList})
	w.rep.Keep(w.watchedList)
	for _, p := range w.watchedList {
		if !old[p] {
			w.singles = append(w.singles, p)
		}
	}
	if !w.watchReceived {
		w.watchReceived = true
		for _, h := range w.buffer {
			switch {
			case w.watched[h.n.Post()]:
				w.replay = append(w.replay, h.n)
			case h.okAlt:
				w.replay = append(w.replay, h.alt)
			}
		}
		w.buffer = nil
		w.full = true
	}
	w.poke()
}

func (w *watcher) poke() {
	select {
	case w.jobs <- struct{}{}:
	default:
	}
}

// handler is the watcher as socketmode's Handler.
type handler watcher

func (h *handler) w() *watcher { return (*watcher)(h) }

func (h *handler) Frame(time.Time) {
	w := h.w()
	w.mu.Lock()
	defer w.mu.Unlock()
	// The watch's own wall clock, so tests can move it.
	w.alive = w.o.Now()
	if w.alive.Sub(w.aliveWritten) >= AliveEvery {
		w.aliveWritten = w.alive
		w.write(state.AliveFile, alive{w.alive})
	}
}

func (h *handler) Event(e socketmode.Event) bool {
	w := h.w()
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.sorter.Sort(e.Payload, w.o.Now())
	if r.Dropped != "" {
		w.o.Log("watch: " + r.Dropped + " was dropped")
	}
	if r.Duplicate {
		return true
	}
	if e.Closing {
		// It cannot be acknowledged; Slack sends it again elsewhere.
		w.taint(r.At)
	}
	if r.Own != nil {
		w.ownPost(*r.Own)
	}
	switch {
	case r.Candidate && !w.watchReceived:
		// Held until los says which posts are watched (design §4.1 step 7).
		if len(w.buffer) >= MaxBuffered {
			w.buffer = w.buffer[1:]
			if !w.bufferDropped {
				w.bufferDropped = true
				w.o.Log(fmt.Sprintf("watch: more than %d notices that may be replies or reactions (thread mentions and DMs among them) came before los named the watched posts; the oldest were dropped and catchup reads them back", MaxBuffered))
			}
		}
		w.buffer = append(w.buffer, held{r.Notice, r.Alt, r.OkAlt})
		w.taint(r.At)
	case r.Ok || r.OkAlt:
		n := r.Notice
		if !r.Ok {
			n = r.Alt
		}
		err := w.offer(n)
		if errors.Is(err, state.ErrQueueFull) {
			w.taint(r.At)
			return false
		}
		if err != nil {
			w.o.Log(fmt.Sprintf("watch: a notice could not be queued: %v", err))
			w.taint(r.At)
			return false
		}
	}
	w.sorter.Seen(r.EventID)
	return true
}

// offer queues a notice once; w.mu is held.
func (w *watcher) offer(n events.Notice) error {
	if w.keys.Has(n.Key()) {
		return nil
	}
	err := w.o.Sink.Offer(n)
	if err != nil && !errors.Is(err, events.ErrDropped) {
		return err
	}
	w.keys.Add(n.Key())
	if n.Kind == events.Reaction {
		w.rep.Add(n.Post(), n.Reaction, n.User)
	}
	return nil
}

// emit queues a notice found by catchup, waiting for room (design §4.5).
func (w *watcher) emit(ctx context.Context, n events.Notice) error {
	for {
		room := w.o.Sink.Room()
		w.mu.Lock()
		err := w.offer(n)
		w.mu.Unlock()
		if !errors.Is(err, state.ErrQueueFull) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-room:
		}
	}
}

func (h *handler) Connected(afterBreak bool) {
	w := h.w()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.connected = true
	if afterBreak {
		w.full = true
		w.poke()
	}
}

func (h *handler) Lost() {
	w := h.w()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.connected = false
	w.taints++
	if w.uncovered == nil {
		at := w.alive
		if at.IsZero() {
			at = w.o.Now()
		}
		w.setUncovered(&at)
	}
}

func (h *handler) Fault(reason string, on bool) { h.w().o.Sink.Fault(sourceSocket, reason, on) }

func (h *handler) Suspect(lastClean time.Time, s socketmode.Split) {
	w := h.w()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.split = true
	w.taint(lastClean)
	w.o.Log(fmt.Sprintf("watch: Slack counts %d connections for the app and this watch has %d; checking again before reporting", s.NumConnections, s.Own))
}

func (h *handler) SplitConfirmed(s socketmode.Split) {
	w := h.w()
	w.o.Log(fmt.Sprintf("watch: the app's events are split with another connection (Slack counts %d, this watch has %d); another watch or tool is using the app", s.NumConnections, s.Own))
	w.o.Sink.Split(true, s.NumConnections, s.Own)
}

func (h *handler) SplitCleared(confirmed bool) {
	w := h.w()
	w.mu.Lock()
	w.split = false
	w.full = true
	w.poke()
	w.mu.Unlock()
	if confirmed {
		w.o.Sink.Split(false, 0, 0)
	}
}

// catchupLoop runs the read-backs one at a time (design §4.5).
func (w *watcher) catchupLoop(ctx context.Context) {
	co := w.o.Catchup
	co.Slack, co.Bot, co.Reported, co.Emit = w.o.Slack, w.o.Bot, w.rep, w.emit
	if co.Log == nil {
		co.Log = w.o.Log
	}
	reader := catchup.New(co)
	var retry <-chan time.Time
	tries := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.jobs:
		case <-retry:
			retry = nil
			w.mu.Lock()
			w.full = true
			w.mu.Unlock()
		}
		ok := w.runJobs(ctx, reader)
		if ctx.Err() != nil {
			return
		}
		w.mu.Lock()
		pending := w.uncovered != nil || w.full || len(w.singles) > 0
		wait := pending && !w.split && w.connected && w.watchReceived
		w.mu.Unlock()
		switch {
		case ok && !pending:
			tries = 0
			retry = nil
		case wait && retry == nil:
			tries++
			retry = time.After(w.o.Retry(tries))
		}
	}
}

// runJobs runs what is asked: the notices held before the first watch, new
// posts, then the full read-back. It reports whether all of it succeeded.
func (w *watcher) runJobs(ctx context.Context, reader *catchup.Reader) bool {
	w.mu.Lock()
	replay := w.replay
	w.replay = nil
	w.mu.Unlock()
	for _, n := range replay {
		if err := w.emit(ctx, n); err != nil && ctx.Err() != nil {
			return false
		}
	}

	w.mu.Lock()
	ready := w.connected && w.watchReceived && !w.split
	singles := w.singles
	if ready {
		w.singles = nil
	}
	w.mu.Unlock()
	if !ready {
		return false
	}
	// Single read-backs come from los's watch list only, never in the
	// jsonl form, so they record no own posts.
	for i, p := range singles {
		oldest, _ := events.TSTime(p.TS)
		if floor := w.o.Now().Add(-catchup.MaxDepth); oldest.Before(floor) {
			oldest = floor // never older than 7 days (design §4.5)
		}
		if err := reader.Post(ctx, p, oldest, nil); err != nil {
			w.mu.Lock()
			w.singles = append(w.singles, singles[i:]...)
			w.mu.Unlock()
			w.failed(err)
			return false
		}
	}

	w.mu.Lock()
	full := w.full
	w.full = false
	start := w.uncovered
	taints := w.taints
	posts := append([]events.Post(nil), w.watchedList...)
	w.mu.Unlock()
	if !full && start == nil {
		w.cleared()
		return true
	}
	if start != nil {
		from := start.Add(-Margin)
		floor := w.o.Now().Add(-catchup.MaxDepth)
		// A gap is told only when uncovered_since itself is older than 7
		// days; the margin before it is only read when it can be.
		if start.Before(floor) && !start.Equal(w.gapFrom) {
			w.gapFrom = *start
			w.o.Log(fmt.Sprintf("watch: what came from %s to %s is older than 7 days and was not read back",
				start.UTC().Format(time.RFC3339), floor.UTC().Format(time.RFC3339)))
			w.o.Sink.Gap(*start, floor)
		}
		if from.Before(floor) {
			from = floor
		}
		if err := w.readBack(ctx, reader, posts, from); err != nil {
			w.mu.Lock()
			w.full = true
			w.mu.Unlock()
			w.failed(err)
			return false
		}
	}
	w.cleared()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.taints == taints && w.connected && !w.split && w.watchReceived && w.uncovered != nil {
		w.setUncovered(nil)
	}
	w.write(state.ReactionsFile, w.rep.Snapshot())
	return true
}

// readBack reads back the watched posts (design §4.5 step 1), then mentions
// and DMs (step 2). In the jsonl form, the bot's own posts either step finds
// are recorded as watched and read back too.
func (w *watcher) readBack(ctx context.Context, reader *catchup.Reader, posts []events.Post, from time.Time) error {
	read := make(map[events.Post]bool, len(posts))
	for _, p := range posts {
		read[p] = true
	}
	var found []events.Post
	var own func(events.Post)
	if w.o.OwnPosts {
		own = func(p events.Post) { found = append(found, p) }
	}
	if err := reader.Posts(ctx, posts, from, own); err != nil {
		return err
	}
	if err := reader.Conversations(ctx, from, w.o.Types, func(p events.Post) bool { return read[p] }, own); err != nil {
		return err
	}
	for i := 0; i < len(found); i++ { // reading one may find more
		p := found[i]
		w.mu.Lock()
		added := w.ownPost(p)
		w.mu.Unlock()
		if !added || read[p] {
			continue
		}
		read[p] = true
		if err := reader.Post(ctx, p, from, own); err != nil {
			return err
		}
	}
	return nil
}

var catchupReasons = []string{"auth", "unreachable", "rate_limited", "bad_response"}

func (w *watcher) failed(err error) {
	var se *slackapi.Error
	if !errors.As(err, &se) {
		if !errors.Is(err, context.Canceled) {
			w.o.Log(fmt.Sprintf("watch: catchup stopped: %v", err))
		}
		return
	}
	reason := "bad_response"
	switch se.Kind {
	case slackapi.KindAuth, slackapi.KindRateLimited, slackapi.KindUnreachable:
		reason = se.Kind
	}
	w.o.Log(fmt.Sprintf("watch: catchup stopped and will be tried again: %v", err))
	for _, r := range catchupReasons {
		w.o.Sink.Fault(sourceCatchup, r, r == reason)
	}
}

func (w *watcher) cleared() {
	for _, r := range catchupReasons {
		w.o.Sink.Fault(sourceCatchup, r, false)
	}
}
