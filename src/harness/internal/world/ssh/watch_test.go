package ssh_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
)

// firstMode fails t unless the watch's first event is its mode, which it
// returns.
func firstMode(t *testing.T, events <-chan ssh.WatchEvent, ended <-chan error) string {
	t.Helper()
	select {
	case e := <-events:
		if e.Kind != ssh.WatchMode || e.Mode == "" {
			t.Fatalf("first event %+v, want the mode", e)
		}
		return e.Mode
	case err := <-ended:
		t.Fatalf("the watch ended: %v", err)
	}
	return ""
}

// droppable opens a connection on a fake that drops it once the file drop
// appears. gone is closed when the connection itself says that its first link
// has ended: its first state after ready, which is lost, or connecting when a
// caller redialled before the loss was told.
func droppable(t *testing.T, w world, o fakessh.Options) (c *ssh.Connection, drop string, gone <-chan struct{}) {
	t.Helper()
	o.Drop = filepath.Join(t.TempDir(), "drop")
	ended := make(chan struct{})
	var ready atomic.Bool
	var once sync.Once
	c = w.openTold(t, o, func(s ssh.State, _ error) {
		switch {
		case s == ssh.StateReady:
			ready.Store(true)
		case ready.Load():
			once.Do(func() { close(ended) })
		}
	})
	return c, o.Drop, ended
}

// cut drops the connection through the fake's Drop file and waits until the
// connection reports that it is gone, after which nothing more arrives over
// the first link. The fake's "cut" record does not say that: the fake writes
// it while it still serves, and a helper that outlives the record for a moment
// lists a file made meanwhile over the first link, as a plain create that no
// resync precedes because nothing was lost yet.
func cut(t *testing.T, ctx context.Context, drop string, gone <-chan struct{}) {
	t.Helper()
	if err := os.WriteFile(drop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gone:
	case <-ctx.Done():
		t.Fatal("the connection was not dropped")
	}
}

// watchOf runs c.Watch in the background, on the workspace unless o names a
// path; the events arrive on the returned channel, Watch's error on ended.
func watchOf(ctx context.Context, c *ssh.Connection, o ssh.WatchOptions) (events chan ssh.WatchEvent, ended chan error) {
	events, ended = make(chan ssh.WatchEvent, 256), make(chan error, 1)
	if o.Path == "" {
		o.Path = "."
	}
	go func() { ended <- c.Watch(ctx, o, func(e ssh.WatchEvent) { events <- e }) }()
	return events, ended
}

// next is the next event that is not a mode or change event.
func next(t *testing.T, ctx context.Context, events <-chan ssh.WatchEvent, ended <-chan error) ssh.WatchEvent {
	t.Helper()
	for {
		select {
		case e := <-events:
			if e.Kind != ssh.WatchMode && e.Kind != ssh.WatchChange {
				return e
			}
		case err := <-ended:
			t.Fatalf("the watch ended: %v", err)
		case <-ctx.Done():
			t.Fatal("no event in time")
		}
	}
}

// Plan scenario "Remote watch resyncs after reconnect" (DH-T-SANDBOX-16): the
// first create, then resync and the create made across the drop, each once.
//
//dsh:test DH-T-SANDBOX-16
func TestRemoteWatchResyncsAfterReconnect(t *testing.T) {
	w := newWorld(t)
	c, drop, gone := droppable(t, w, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	events, ended := watchOf(ctx, c, ssh.WatchOptions{})
	firstMode(t, events, ended)

	w.file(t, "one", 10)
	if e := next(t, ctx, events, ended); e != (ssh.WatchEvent{Kind: ssh.WatchCreate, Name: "one"}) {
		t.Fatalf("got %+v, want create one", e)
	}
	cut(t, ctx, drop, gone)
	w.file(t, "two", 10)
	for _, want := range []ssh.WatchEvent{{Kind: ssh.WatchResync}, {Kind: ssh.WatchCreate, Name: "two"}} {
		if e := next(t, ctx, events, ended); e != want {
			t.Fatalf("got %+v, want %+v", e, want)
		}
	}
	// Nothing is replayed: the next events are the next change and remove,
	// in order. A change of "one" can only come from this rewrite: one seen
	// while it was being created was reported before the resync.
	w.file(t, "one", 20)
	for changed := false; !changed; {
		select {
		case e := <-events:
			if e.Kind == ssh.WatchMode || e == (ssh.WatchEvent{Kind: ssh.WatchChange, Name: "two"}) {
				continue
			}
			if e != (ssh.WatchEvent{Kind: ssh.WatchChange, Name: "one"}) {
				t.Fatalf("got %+v, want change one", e)
			}
			changed = true
		case err := <-ended:
			t.Fatalf("the watch ended: %v", err)
		case <-ctx.Done():
			t.Fatal("no change of one in time")
		}
	}
	if err := os.Remove(filepath.Join(w.ws, "one")); err != nil {
		t.Fatal(err)
	}
	if e := next(t, ctx, events, ended); e != (ssh.WatchEvent{Kind: ssh.WatchRemove, Name: "one"}) {
		t.Fatalf("got %+v, want remove one", e)
	}
	if c.Dials() != 2 {
		t.Fatalf("dials %d, want one redial", c.Dials())
	}
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the watch ended with %v, want its context's end", err)
	}
}

// tick advances the fake clock one interval at a time, each time until the
// poller waits again, at most n times or until done holds for the events
// seen, which it returns.
func tick(t *testing.T, m *clock.Manual, every time.Duration, events <-chan ssh.WatchEvent, n int, done func([]ssh.WatchEvent) bool) []ssh.WatchEvent {
	t.Helper()
	var seen []ssh.WatchEvent
	for range n {
		if !m.BlockUntil(1, 30*time.Second) {
			t.Fatal("the poller is not waiting on the clock")
		}
		m.Advance(every)
		if !m.BlockUntil(1, 30*time.Second) {
			t.Fatal("the poller did not wait again")
		}
		for len(events) > 0 {
			seen = append(seen, <-events)
		}
		if done(seen) {
			break
		}
	}
	return seen
}

// has says whether seen holds e.
func has(e ssh.WatchEvent) func([]ssh.WatchEvent) bool {
	return func(seen []ssh.WatchEvent) bool { return slices.Contains(seen, e) }
}

// Plan scenario "Polling fallback when the helper cannot watch": the stream
// says mode=poll and a change arrives within two intervals of the fake clock,
// both from a helper that cannot watch on its host and from an older one of
// the same protocol that has no fs.watch at all.
//
//dsh:test DH-T-SANDBOX-16
func TestRemoteWatchPollsWhenTheHelperCannotWatch(t *testing.T) {
	for name, o := range map[string]fakessh.Options{"unsupported": {NoWatch: true}, "no method": {OldHelper: true}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c := w.open(t, o)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			m := clock.NewManual(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC))
			events, ended := watchOf(ctx, c, ssh.WatchOptions{Poll: time.Second, After: m.After})
			if mode := firstMode(t, events, ended); mode != "poll" {
				t.Fatalf("mode %q, want poll", mode)
			}
			w.file(t, "new", 10)
			created := ssh.WatchEvent{Kind: ssh.WatchCreate, Name: "new"}
			if !has(created)(tick(t, m, time.Second, events, 2, has(created))) {
				t.Fatal("the create was not reported within two poll intervals")
			}
			if err := os.Remove(filepath.Join(w.ws, "new")); err != nil {
				t.Fatal(err)
			}
			removed := ssh.WatchEvent{Kind: ssh.WatchRemove, Name: "new"}
			if !has(removed)(tick(t, m, time.Second, events, 2, has(removed))) {
				t.Fatal("the remove was not reported within two poll intervals")
			}
			cancel()
			if err := <-ended; !errors.Is(err, context.Canceled) {
				t.Fatalf("the watch ended with %v", err)
			}
		})
	}
}

// A connection lost while the poller waits is redialled by the next list
// without an error; what changed meanwhile still comes after a resync.
//
//dsh:test DH-T-SANDBOX-16
func TestRemoteWatchPollResyncsAfterADropBetweenPolls(t *testing.T) {
	w := newWorld(t)
	c, drop, gone := droppable(t, w, fakessh.Options{NoWatch: true})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	m := clock.NewManual(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC))
	events, ended := watchOf(ctx, c, ssh.WatchOptions{Poll: time.Second, After: m.After})
	firstMode(t, events, ended)
	w.file(t, "one", 10)
	one := ssh.WatchEvent{Kind: ssh.WatchCreate, Name: "one"}
	if !has(one)(tick(t, m, time.Second, events, 2, has(one))) {
		t.Fatal("the first create was not reported")
	}
	if !m.BlockUntil(1, 30*time.Second) {
		t.Fatal("the poller is not waiting on the clock")
	}
	cut(t, ctx, drop, gone)
	w.file(t, "two", 10)
	two := ssh.WatchEvent{Kind: ssh.WatchCreate, Name: "two"}
	var got []ssh.WatchEvent
	for _, e := range tick(t, m, time.Second, events, 3, has(two)) {
		if e.Kind != ssh.WatchMode && e.Kind != ssh.WatchChange {
			got = append(got, e)
		}
	}
	if want := []ssh.WatchEvent{{Kind: ssh.WatchResync}, two}; !slices.Equal(got, want) {
		t.Fatalf("after the drop got %+v, want %+v", got, want)
	}
	if c.Dials() != 2 {
		t.Fatalf("dials %d, want one redial", c.Dials())
	}
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the watch ended with %v", err)
	}
}

// A directory that grows past the watch's limit ends the watch with
// fs/too-large, in either mode, instead of reporting the entry the cut listing
// leaves out as removed.
func TestRemoteWatchRefusesAListingPastItsLimit(t *testing.T) {
	for name, o := range map[string]fakessh.Options{"watch": {}, "poll": {NoWatch: true}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.file(t, "b", 1)
			w.file(t, "c", 1)
			c := w.open(t, o)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			m := clock.NewManual(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC))
			events, ended := watchOf(ctx, c, ssh.WatchOptions{Limit: 2, Poll: time.Second, After: m.After})
			firstMode(t, events, ended)
			w.file(t, "a", 1)
			if name == "poll" {
				if !m.BlockUntil(1, 30*time.Second) {
					t.Fatal("the poller is not waiting on the clock")
				}
				m.Advance(time.Second)
			}
			select {
			case err := <-ended:
				if !herr.Has(err, wfs.CodeTooLarge) {
					t.Fatalf("the watch ended with %v, want %s", err, wfs.CodeTooLarge)
				}
			case <-ctx.Done():
				t.Fatal("the watch went on past its limit")
			}
			for len(events) > 0 {
				if e := <-events; e.Kind == ssh.WatchRemove || e.Kind == ssh.WatchCreate {
					t.Fatalf("a cut listing was reported as %+v", e)
				}
			}
		})
	}
}

// A watched directory that goes away ends the watch with the helper's own
// filesystem error, never a cancellation of the caller's live context; one
// that does not exist is refused at once, not polled.
func TestRemoteWatchEndsWithTheHelpersError(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.Watch(ctx, ssh.WatchOptions{Path: "missing"}, func(ssh.WatchEvent) {}); !herr.Has(err, wfs.CodeNotFound) {
		t.Fatalf("watch of a missing directory: %v, want %s", err, wfs.CodeNotFound)
	}
	for i := range 5 {
		name := fmt.Sprint("sub", i)
		if err := os.Mkdir(filepath.Join(w.ws, name), 0o700); err != nil {
			t.Fatal(err)
		}
		events, ended := watchOf(ctx, c, ssh.WatchOptions{Path: name})
		firstMode(t, events, ended)
		if err := os.RemoveAll(filepath.Join(w.ws, name)); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-ended:
			r, _ := herr.ReasonOf(err)
			if errors.Is(err, context.Canceled) || !slices.Contains(wfs.Codes, r) {
				t.Fatalf("watch %d ended with %v (%q), want the helper's filesystem error", i, err, r)
			}
		case <-ctx.Done():
			t.Fatal("the watch of a removed directory went on")
		}
	}
}
