package ssh_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
)

// watchOf runs c.Watch on the workspace in the background; the events arrive
// on the returned channel, Watch's error on ended once ctx ends.
func watchOf(ctx context.Context, c *ssh.Connection, o ssh.WatchOptions) (events chan ssh.WatchEvent, ended chan error) {
	events, ended = make(chan ssh.WatchEvent, 256), make(chan error, 1)
	o.Path = "."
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
	drop := filepath.Join(t.TempDir(), "drop")
	c := w.open(t, fakessh.Options{Drop: drop})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	events, ended := watchOf(ctx, c, ssh.WatchOptions{})
	select {
	case e := <-events:
		if e.Kind != ssh.WatchMode || e.Mode == "" {
			t.Fatalf("first event %+v, want the mode", e)
		}
	case err := <-ended:
		t.Fatalf("the watch ended: %v", err)
	}

	w.file(t, "one", 10)
	if e := next(t, ctx, events, ended); e != (ssh.WatchEvent{Kind: ssh.WatchCreate, Name: "one"}) {
		t.Fatalf("got %+v, want create one", e)
	}
	if err := os.WriteFile(drop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for w.count(t, "cut") == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("the connection was not dropped")
		case <-time.After(20 * time.Millisecond):
		}
	}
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

// Plan scenario "Polling fallback when the helper cannot watch": the stream
// says mode=poll and a change arrives within two intervals of the fake clock.
//
//dsh:test DH-T-SANDBOX-16
func TestRemoteWatchPollsWhenTheHelperCannotWatch(t *testing.T) {
	w := newWorld(t)
	c := w.open(t, fakessh.Options{NoWatch: true})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	m := clock.NewManual(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC))
	events, ended := watchOf(ctx, c, ssh.WatchOptions{Poll: time.Second, After: m.After})
	select {
	case e := <-events:
		if e != (ssh.WatchEvent{Kind: ssh.WatchMode, Mode: "poll"}) {
			t.Fatalf("first event %+v, want mode=poll", e)
		}
	case err := <-ended:
		t.Fatalf("the watch ended: %v", err)
	}
	// within advances the fake clock by up to two intervals, each time until
	// the poller waits again, and returns the first create or remove of name.
	within := func(kind, name string) bool {
		for range 2 {
			if !m.BlockUntil(1, 30*time.Second) {
				t.Fatal("the poller is not waiting on the clock")
			}
			m.Advance(time.Second)
			if !m.BlockUntil(1, 30*time.Second) {
				t.Fatal("the poller did not wait again")
			}
			for len(events) > 0 {
				if e := <-events; e.Kind == kind && e.Name == name {
					return true
				}
			}
		}
		return false
	}
	w.file(t, "new", 10)
	if !within(ssh.WatchCreate, "new") {
		t.Fatal("the create was not reported within two poll intervals")
	}
	if err := os.Remove(filepath.Join(w.ws, "new")); err != nil {
		t.Fatal(err)
	}
	if !within(ssh.WatchRemove, "new") {
		t.Fatal("the remove was not reported within two poll intervals")
	}
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the watch ended with %v", err)
	}
}
