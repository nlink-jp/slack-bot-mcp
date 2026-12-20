package ratewin

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeClock stands still unless a test moves it; Sleep records the wait.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	waits  []time.Duration
	cancel bool // Sleep fails as if ctx ended
}

func newClock() *fakeClock { return &fakeClock{now: time.Now()} }

func (c *fakeClock) clock() Clock {
	return Clock{
		Now: func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.waits = append(c.waits, d)
			if c.cancel {
				return context.Canceled
			}
			return nil
		},
	}
}

func (c *fakeClock) advance(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

func (c *fakeClock) lastWait() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.waits) == 0 {
		return 0
	}
	return c.waits[len(c.waits)-1]
}

func waitN(t *testing.T, w *Window, ctx context.Context, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := w.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// The 41st call in a minute waits until the first leaves the window (§2.2).
func TestFortyFirstWaits(t *testing.T) {
	c := newClock()
	w := NewWindow(40, time.Minute, nil, c.clock())
	waitN(t, w, context.Background(), 40)
	if len(c.waits) != 0 {
		t.Fatalf("the first 40 waited: %v", c.waits)
	}
	waitN(t, w, context.Background(), 1)
	if got := c.lastWait(); got != time.Minute {
		t.Fatalf("41st waited %v, want 1m", got)
	}
}

// The window slides: calls leave it one by one, not all at once.
func TestWindowSlides(t *testing.T) {
	c := newClock()
	w := NewWindow(40, time.Minute, nil, c.clock())
	waitN(t, w, context.Background(), 20)
	c.advance(30 * time.Second)
	waitN(t, w, context.Background(), 20)
	c.advance(30 * time.Second) // the first 20 leave now
	waitN(t, w, context.Background(), 20)
	if len(c.waits) != 0 {
		t.Fatalf("waited %v", c.waits)
	}
	waitN(t, w, context.Background(), 1)
	if got := c.lastWait(); got != 30*time.Second {
		t.Fatalf("waited %v, want 30s (until the second 20 leave)", got)
	}
}

// search_joined holds at most 30 of the 40; the other tools keep 10 even
// while a search waits (§2.2).
func TestSearchKeepsTenForTheOthers(t *testing.T) {
	c := newClock()
	w := NewWindow(ReadLimit, time.Minute, map[string]int{Search: SearchLimit}, c.clock())
	search := WithClass(context.Background(), Search)
	waitN(t, w, search, 30)
	if len(c.waits) != 0 {
		t.Fatalf("the first 30 searches waited: %v", c.waits)
	}
	waitN(t, w, search, 1)
	if got := c.lastWait(); got != time.Minute {
		t.Fatalf("31st search waited %v, want 1m", got)
	}
	n := len(c.waits)
	waitN(t, w, context.Background(), 9) // the reserved 31st search slot is at +1m, not now
	if len(c.waits) != n {
		t.Fatalf("other tools waited while the search waited: %v", c.waits[n:])
	}
	waitN(t, w, context.Background(), 1)
	if len(c.waits) != n {
		t.Fatalf("the 10th other call waited: %v", c.waits[n:])
	}
	waitN(t, w, context.Background(), 1)
	if got := c.lastWait(); got != time.Minute {
		t.Fatalf("the 11th other call waited %v, want 1m", got)
	}
}

// A slot after the deadline is not waited for and not kept.
func TestDeadlineNotWaitedAndNotKept(t *testing.T) {
	c := newClock()
	w := NewWindow(2, time.Minute, nil, c.clock())
	waitN(t, w, context.Background(), 2)
	ctx, cancel := context.WithDeadline(context.Background(), c.now.Add(10*time.Second))
	defer cancel()
	if err := w.Wait(ctx); !errors.Is(err, ErrDeadline) {
		t.Fatalf("err = %v, want ErrDeadline", err)
	}
	if len(c.waits) != 0 {
		t.Fatalf("waited %v", c.waits)
	}
	if len(w.slots) != 2 {
		t.Fatalf("%d slots kept, want 2", len(w.slots))
	}
	// A deadline after the slot waits.
	ctx2, cancel2 := context.WithDeadline(context.Background(), c.now.Add(2*time.Minute))
	defer cancel2()
	if err := w.Wait(ctx2); err != nil || c.lastWait() != time.Minute {
		t.Fatalf("err %v, wait %v", err, c.lastWait())
	}
}

// When ctx ends during the wait, the slot is given back.
func TestCancelGivesTheSlotBack(t *testing.T) {
	c := newClock()
	w := NewWindow(1, time.Minute, nil, c.clock())
	waitN(t, w, context.Background(), 1)
	c.cancel = true
	if err := w.Wait(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(w.slots) != 1 {
		t.Fatalf("%d slots, want 1 (the cancelled one given back)", len(w.slots))
	}
	ended, stop := context.WithCancel(context.Background())
	stop()
	if err := w.Wait(ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("an ended ctx: err = %v", err)
	}
}

// Calls running at once share one window, and the slots go out in order.
func TestConcurrentCallsShareTheWindow(t *testing.T) {
	c := newClock()
	g := NewGate(c.clock())
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m := "conversations.history"
			if i%2 == 1 {
				m = "conversations.replies"
			}
			if err := g.Wait(context.Background(), m); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	w := g.windows["conversations.history"]
	now, later := 0, 0
	for _, s := range w.slots {
		switch s.at.Sub(c.now) {
		case 0:
			now++
		case time.Minute:
			later++
		default:
			t.Errorf("a slot at %v", s.at.Sub(c.now))
		}
	}
	if now != 40 || later != 10 {
		t.Fatalf("%d now and %d a minute later, want 40 and 10", now, later)
	}
}

// users.info has its own window of 80; other methods pass at once.
func TestGateWindows(t *testing.T) {
	c := newClock()
	g := NewGate(c.clock())
	for i := 0; i < 80; i++ {
		if err := g.Wait(context.Background(), "users.info"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 40; i++ {
		if err := g.Wait(context.Background(), "conversations.history"); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.waits) != 0 {
		t.Fatalf("waited %v: users.info and history share a window", c.waits)
	}
	if err := g.Wait(context.Background(), "chat.postMessage"); err != nil || len(c.waits) != 0 {
		t.Fatalf("a method without a window: err %v waits %v", err, c.waits)
	}
	if err := g.Wait(context.Background(), "users.info"); err != nil || c.lastWait() != time.Minute {
		t.Fatalf("81st users.info: err %v wait %v", err, c.lastWait())
	}
}

// First come, first served: each asker gets the earliest slot left when it
// asks, so later askers never get an earlier slot, except one given back
// (design §2.2).
func TestSlotsInOrderOfAsking(t *testing.T) {
	c := newClock()
	w := NewWindow(2, time.Minute, nil, c.clock())
	waitN(t, w, context.Background(), 2)
	slotOf := func() time.Duration {
		t.Helper()
		if err := w.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		return c.lastWait()
	}
	if a, b, d := slotOf(), slotOf(), slotOf(); a != time.Minute || b != time.Minute || d != 2*time.Minute {
		t.Fatalf("slots %v %v %v, want 1m 1m 2m", a, b, d)
	}
	// One gives its slot back; the next asker takes it, and the one after
	// that is behind everyone before.
	c.mu.Lock()
	c.cancel = true
	c.mu.Unlock()
	if err := w.Wait(context.Background()); err == nil {
		t.Fatal("no error from a cancelled wait")
	}
	if got := c.lastWait(); got != 2*time.Minute {
		t.Fatalf("the cancelled asker had %v", got)
	}
	c.mu.Lock()
	c.cancel = false
	c.mu.Unlock()
	if e, f := slotOf(), slotOf(); e != 2*time.Minute || f != 3*time.Minute {
		t.Fatalf("after a give-back: %v %v, want 2m 3m", e, f)
	}
}
