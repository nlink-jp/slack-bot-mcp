// Package ratewin spaces out the server's Slack calls (design §2.2): at most
// a number of calls in any window of time, shared by every tool call running
// in the process, with a part held back from one class of caller. A call
// reserves the earliest slot the limits allow and waits until it; a wait that
// would pass the call's deadline is not made.
package ratewin

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// ErrDeadline is returned when the slot comes after the call's deadline. No
// slot is kept.
var ErrDeadline = errors.New("the wait for Slack's rate would pass the call's deadline")

// Search is the class of search_joined's calls (design §2.2).
const Search = "search"

type classKey struct{}

// WithClass marks the calls made with ctx as class.
func WithClass(ctx context.Context, class string) context.Context {
	return context.WithValue(ctx, classKey{}, class)
}

func classOf(ctx context.Context) string {
	c, _ := ctx.Value(classKey{}).(string)
	return c
}

// Clock is the time a Window uses (tests replace it).
type Clock struct {
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

func realClock() Clock {
	return Clock{Now: time.Now, Sleep: func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
}

// Window allows at most Limit calls in any Per, and at most Class[c] of them
// for the calls of class c.
type Window struct {
	limit int
	per   time.Duration
	class map[string]int
	clock Clock

	mu    sync.Mutex
	slots []slot // reserved, sorted by time
	next  uint64 // the id of the next slot
}

type slot struct {
	at    time.Time
	class string
	id    uint64
}

// NewWindow returns a window. A zero clock is the real one.
func NewWindow(limit int, per time.Duration, class map[string]int, clock Clock) *Window {
	if clock.Now == nil {
		clock = realClock()
	}
	return &Window{limit: limit, per: per, class: class, clock: clock}
}

// Wait reserves the earliest slot the limits allow for ctx's class and waits
// until it. When the slot is after ctx's deadline it returns ErrDeadline
// without keeping the slot; when ctx ends during the wait it gives the slot
// back and returns ctx's error.
func (w *Window) Wait(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	class := classOf(ctx)
	w.mu.Lock()
	now := w.clock.Now()
	w.prune(now)
	at := w.earliest(now, class)
	if dl, ok := ctx.Deadline(); ok && at.After(dl) {
		w.mu.Unlock()
		return ErrDeadline
	}
	w.next++
	id := w.next
	w.insert(slot{at: at, class: class, id: id})
	w.mu.Unlock()
	if d := at.Sub(now); d > 0 {
		if err := w.clock.Sleep(ctx, d); err != nil {
			w.mu.Lock()
			w.remove(id)
			w.mu.Unlock()
			return err
		}
	}
	return nil
}

// prune drops slots no window from now on can contain.
func (w *Window) prune(now time.Time) {
	i := 0
	for i < len(w.slots) && !w.slots[i].at.After(now.Add(-w.per)) {
		i++
	}
	w.slots = w.slots[i:]
}

// earliest is the first time at or after now where a slot of class can be
// added without any window holding more than the limits. The candidates are
// now and the moment each reserved slot leaves the window.
func (w *Window) earliest(now time.Time, class string) time.Time {
	cands := []time.Time{now}
	for _, s := range w.slots {
		if t := s.at.Add(w.per); t.After(now) {
			cands = append(cands, t)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].Before(cands[j]) })
	for _, t := range cands {
		if w.fits(t, class) {
			return t
		}
	}
	return cands[len(cands)-1] // not reached: after the last slot leaves, every window is empty
}

// fits reports whether a slot of class at t keeps every window within the
// limits. A window of length per that holds t covers (u-per, u] for some u in
// [t, t+per); it is enough to check the windows ending at t and at each slot
// in (t, t+per).
func (w *Window) fits(t time.Time, class string) bool {
	sub, hasSub := w.class[class]
	ends := []time.Time{t}
	for _, s := range w.slots {
		if s.at.After(t) && s.at.Before(t.Add(w.per)) {
			ends = append(ends, s.at)
		}
	}
	for _, u := range ends {
		all, same := 1, 1
		for _, s := range w.slots {
			if s.at.After(u.Add(-w.per)) && !s.at.After(u) {
				all++
				if s.class == class {
					same++
				}
			}
		}
		if all > w.limit || (hasSub && same > sub) {
			return false
		}
	}
	return true
}

func (w *Window) insert(s slot) {
	i := sort.Search(len(w.slots), func(i int) bool { return w.slots[i].at.After(s.at) })
	w.slots = append(w.slots, slot{})
	copy(w.slots[i+1:], w.slots[i:])
	w.slots[i] = s
}

func (w *Window) remove(id uint64) {
	for i, s := range w.slots {
		if s.id == id {
			w.slots = append(w.slots[:i], w.slots[i+1:]...)
			return
		}
	}
}

// Gate holds the windows of the methods it spaces out.
type Gate struct{ windows map[string]*Window }

// The windows of design §2.2.
const (
	ReadLimit   = 40 // conversations.history and conversations.replies, a minute
	SearchLimit = 30 // of ReadLimit, what search_joined may hold
	UsersLimit  = 80 // users.info, a minute
)

// NewGate returns the server's gate. A zero clock is the real one.
func NewGate(clock Clock) *Gate {
	read := NewWindow(ReadLimit, time.Minute, map[string]int{Search: SearchLimit}, clock)
	users := NewWindow(UsersLimit, time.Minute, nil, clock)
	return &Gate{windows: map[string]*Window{
		"conversations.history": read,
		"conversations.replies": read,
		"users.info":            users,
	}}
}

// Wait waits for method's window; a method without one passes at once.
func (g *Gate) Wait(ctx context.Context, method string) error {
	w, ok := g.windows[method]
	if !ok {
		return nil
	}
	return w.Wait(ctx)
}
