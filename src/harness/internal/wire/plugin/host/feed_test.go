package host

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
)

// sink is a plugin end that can stall: each send waits for a release.
type sink struct {
	mu      sync.Mutex
	got     []string
	entered chan struct{}
	release chan struct{}
	ready   bool
}

func (s *sink) send(method string, params any) error {
	s.mu.Lock()
	ready := s.ready
	s.mu.Unlock()
	if !ready {
		return errNotRunning
	}
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
	s.mu.Lock()
	defer s.mu.Unlock()
	switch p := params.(type) {
	case proto.EventParams:
		s.got = append(s.got, method+" "+p.Session+" "+p.Type+" "+itoa(p.Seq))
	case proto.GapParams:
		s.got = append(s.got, method+" "+p.Session+" "+itoa(p.From)+".."+itoa(p.To))
	}
	return nil
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func (s *sink) await(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		got := slices.Clone(s.got)
		s.mu.Unlock()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivered %v, want %d", got, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// DH-T-EXT-10: only subscribed types are queued; a stalled plugin never holds
// the committer, the queue stays bounded and the dropped stretch arrives as one
// events/gap before that session's next event; a process's subscriptions end
// with it, and nothing is delivered after unload.
//
//dsh:test DH-T-EXT-10
func TestFeedIsBoundedAndTellsGaps(t *testing.T) {
	s := &sink{entered: make(chan struct{}, 1), release: make(chan struct{}), ready: true}
	f := newFeed(4, s.send, nil)
	defer f.close()
	f.subscribe([]string{"a"}, true)

	f.offer("s1", 1, "a", `{}`)
	<-s.entered // the sender holds 1, stalled
	offered := make(chan struct{})
	go func() {
		for seq := int64(2); seq <= 8; seq++ {
			f.offer("s1", seq, "a", `{}`)
			f.offer("s1", seq, "b", `{}`) // not subscribed
		}
		close(offered)
	}()
	select {
	case <-offered:
	case <-time.After(5 * time.Second):
		t.Fatal("offering blocked on a stalled plugin")
	}
	f.mu.Lock()
	queued := len(f.q)
	f.mu.Unlock()
	if queued != 4 {
		t.Fatalf("queue holds %d, want the bound 4", queued)
	}
	close(s.release)
	got := s.await(t, 6)
	want := []string{
		"events/notify s1 a 1", "events/notify s1 a 2", "events/notify s1 a 3", "events/notify s1 a 4", "events/notify s1 a 5",
		"events/gap s1 6..8",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("delivered\n%v\nwant\n%v", got, want)
	}
	f.offer("s1", 9, "a", `{}`)
	if got := s.await(t, 7); got[6] != "events/notify s1 a 9" {
		t.Fatalf("after the gap: %v", got)
	}
	if !f.knows("s1") || f.knows("s2") {
		t.Fatal("the sessions events were sent from are the ones records may go to")
	}

	f.reset() // the process stopped: the next one subscribes again
	f.offer("s1", 10, "a", `{}`)
	f.subscribe([]string{"a"}, true)
	f.subscribe([]string{"a"}, false)
	f.offer("s1", 11, "a", `{}`)
	f.close()
	f.offer("s1", 12, "a", `{}`)
	time.Sleep(50 * time.Millisecond)
	if got := s.await(t, 7); len(got) != 7 {
		t.Fatalf("delivered after reset, unsubscribe or close: %v", got[7:])
	}
}

// A plugin may answer its first event of a session with a record before the
// host's write of that event returns: the session is known while the event is
// written, stays known once it is sent, and is not known after a send that
// failed nor for any other session.
//
//dsh:test DH-T-EXT-10
func TestFeedKnowsTheSessionWhileItsEventIsWritten(t *testing.T) {
	var f *feed
	during := make(chan [2]bool, 2)
	send := func(_ string, params any) error {
		e, ok := params.(proto.EventParams)
		if !ok {
			return nil // the gap telling bad's lost event
		}
		during <- [2]bool{f.knows(e.Session), f.knows("other")}
		if e.Session == "bad" {
			return errors.New("connection closed")
		}
		return nil
	}
	f = newFeed(4, send, nil)
	defer f.close()
	f.subscribe([]string{"a"}, true)
	for _, sess := range []string{"s1", "bad"} {
		f.offer(sess, 1, "a", `{}`)
		select {
		case got := <-during:
			if !got[0] || got[1] {
				t.Fatalf("while writing %s's event: knows it %v, knows another %v", sess, got[0], got[1])
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s's event was not sent", sess)
		}
	}
	f.offer("s1", 2, "a", `{}`) // sent after bad's failed send has settled
	<-during
	if !f.knows("s1") || f.knows("bad") {
		t.Fatalf("after the sends: s1 known %v, bad known %v", f.knows("s1"), f.knows("bad"))
	}
}

// An event committed while the process subscribed during its handshake but is
// not yet running waits for the running report instead of being dropped.
func TestFeedHoldsEventsUntilRunning(t *testing.T) {
	s := &sink{entered: make(chan struct{}, 1), release: make(chan struct{})}
	close(s.release)
	f := newFeed(4, s.send, nil)
	defer f.close()
	f.subscribe([]string{"a"}, true)
	f.offer("s1", 1, "a", `{"x":1}`)
	time.Sleep(50 * time.Millisecond)
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
	f.running()
	if got := s.await(t, 1); got[0] != plugin.MethodEventsNotify+" s1 a 1" {
		t.Fatalf("held event: %v", got)
	}
}

// An event the process cannot be sent (a frame over the plugin's line limit)
// is not lost silently: it is told as an events/gap of its seq before the
// session's next event, and the failure is reported.
func TestFeedAccountsForAnUndeliverableEvent(t *testing.T) {
	s := &sink{entered: make(chan struct{}, 1), release: make(chan struct{}), ready: true}
	close(s.release)
	var mu sync.Mutex
	var failed []string
	send := func(method string, params any) error {
		if e, ok := params.(proto.EventParams); ok && len(e.Payload) > 16 {
			return errors.New("frame too large")
		}
		return s.send(method, params)
	}
	f := newFeed(4, send, func(method string, err error) {
		mu.Lock()
		defer mu.Unlock()
		failed = append(failed, method+": "+err.Error())
	})
	defer f.close()
	f.subscribe([]string{"a"}, true)
	f.offer("s1", 1, "a", `{}`)
	f.offer("s1", 2, "a", `{"big":"`+strings.Repeat("x", 64)+`"}`)
	f.offer("s1", 3, "a", `{}`)
	want := []string{"events/notify s1 a 1", "events/gap s1 2..2", "events/notify s1 a 3"}
	if got := s.await(t, 3); !slices.Equal(got, want) {
		t.Fatalf("delivered %v, want %v", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(failed, []string{"events/notify: frame too large"}) {
		t.Fatalf("reported %v", failed)
	}
}
