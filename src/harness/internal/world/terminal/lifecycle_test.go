package terminal_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// The owner's end closes its sessions and awaits them; other owners keep theirs.
// The host's end (Shutdown) closes the rest and refuses new sessions (M4-C-10).
//
//dsh:test DH-T-EXEC-10
func TestOwnerAndHostEndCloseSessions(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	ctx := context.Background()
	open(t, s, "alice")
	open(t, s, "alice")
	bob := open(t, s, "bob")
	if err := s.CloseOwner(ctx, "alice"); err != nil {
		t.Fatalf("CloseOwner: %v", err)
	}
	if got := s.List("alice"); len(got) != 0 {
		t.Errorf("alice still has %v", got)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-b.conn(i).Exited():
		default:
			t.Errorf("alice's session %d still runs after CloseOwner returned", i)
		}
	}
	if got := s.List("bob"); len(got) != 1 || got[0].ID != bob.ID {
		t.Fatalf("bob's sessions = %v", got)
	}
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-b.conn(2).Exited():
	default:
		t.Error("bob's session survived the host's end")
	}
	if _, err := s.Open(ctx, "fake", terminal.StartRequest{Owner: "bob", Size: size}); !herr.Has(err, terminal.ReasonShutdown) {
		t.Errorf("Open after Shutdown = %v; want %s", err, terminal.ReasonShutdown)
	}
}

// A failed close leaves the session listed, and a later Close finishes it.
func TestCloseRetries(t *testing.T) {
	b := &fakeBackend{prompt: "$ ", start: func(c *fakeConn) {
		c.mu.Lock()
		c.closeErrs = 1
		c.mu.Unlock()
		_, _ = c.outW.Write([]byte(marker + "$ "))
	}}
	s := newService(t, b)
	info := open(t, s, "alice")
	ctx := context.Background()
	if err := s.Close(ctx, "alice", info.ID); err == nil {
		t.Fatal("Close succeeded although the program's close failed")
	}
	if got := s.List("alice"); len(got) != 1 {
		t.Fatalf("a failed close unpublished the session: %v", got)
	}
	if err := s.Close(ctx, "alice", info.ID); err != nil {
		t.Fatalf("retried Close: %v", err)
	}
	if got := s.List("alice"); len(got) != 0 {
		t.Errorf("closed session still listed: %v", got)
	}
}

func next(t *testing.T, a *terminal.Attachment) (terminal.Event, bool) {
	t.Helper()
	select {
	case ev, ok := <-a.C:
		return ev, ok
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
		return terminal.Event{}, false
	}
}

// Attach gives a snapshot equal to the state after its seq, then every later
// chunk in order to each viewer, then the exit notice.
//
//dsh:test DH-T-EXEC-12
func TestAttachSnapshotThenOrderedChunks(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	info := open(t, s, "alice")
	c := b.conn(0)
	c.emit(t, "\x1b[31mred\x1b[0m\r\n")
	waitSeq(t, s, "alice", info.ID, 2)
	a1, err := s.Attach("alice", info.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := s.Attach("alice", info.ID, 0)
	if a1.Snapshot.Seq != 2 || a1.Snapshot.Size != size || !strings.Contains(string(a1.Snapshot.Bytes), "red") {
		t.Errorf("snapshot = seq %d size %v %q", a1.Snapshot.Seq, a1.Snapshot.Size, a1.Snapshot.Bytes)
	}
	chunks := []string{"one\r\n", "two\r\n", "three\r\n"}
	for _, ch := range chunks {
		c.emit(t, ch)
	}
	for _, a := range []*terminal.Attachment{a1, a2} {
		for i, want := range chunks {
			ev, ok := next(t, a)
			if !ok || ev.Seq != uint64(3+i) || string(ev.Bytes) != want {
				t.Errorf("event %d = %+v, %v; want seq %d %q", i, ev, ok, 3+i, want)
			}
			a.Ack(len(ev.Bytes))
		}
	}
	c.exit()
	for _, a := range []*terminal.Attachment{a1, a2} {
		if ev, ok := next(t, a); !ok || !ev.Exit {
			t.Errorf("want the exit notice, got %+v, %v", ev, ok)
		}
		if _, ok := next(t, a); ok {
			t.Error("C stays open after the exit notice")
		}
	}
}

// A viewer that does not acknowledge is dropped at its bound; the pump goes on
// and a keeping-up viewer still gets every chunk.
//
//dsh:test DH-T-EXEC-12
func TestSlowViewerDropped(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	info := open(t, s, "alice")
	c := b.conn(0)
	slow, _ := s.Attach("alice", info.ID, 8)
	fast, _ := s.Attach("alice", info.ID, 8)
	for i := 0; i < 5; i++ {
		c.emit(t, "abcd")
		ev, ok := next(t, fast)
		if !ok || string(ev.Bytes) != "abcd" {
			t.Fatalf("fast viewer event %d = %+v, %v", i, ev, ok)
		}
		fast.Ack(len(ev.Bytes))
	}
	n := 0
	for range slow.C {
		n++
	}
	if n != 2 || !slow.Dropped() || fast.Dropped() {
		t.Errorf("slow got %d chunks, dropped %v; fast dropped %v; want 2, true, false", n, slow.Dropped(), fast.Dropped())
	}
}

// A cursor-position query is answered once, by the host's screen; a viewer only
// sees the query bytes and has no path to answer.
//
//dsh:test DH-T-EXEC-12
func TestHostAnswersCursorQuery(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	info := open(t, s, "alice")
	c := b.conn(0)
	a, _ := s.Attach("alice", info.ID, 0)
	c.emit(t, "\x1b[6n")
	if ev, ok := next(t, a); !ok || string(ev.Bytes) != "\x1b[6n" {
		t.Errorf("viewer event = %+v, %v", ev, ok)
	}
	<-c.typed
	if got := c.typedText(); got != "\x1b[1;3R" {
		t.Errorf("the program got %q; want one cursor report", got)
	}
	if err := s.Resize("alice", info.ID, size); err != nil {
		t.Errorf("Resize: %v", err)
	}
}

// The program's lifetime is not the opening call's: cancelling Open's context
// after it returned leaves the program running; Close ends it.
//
//dsh:test DH-T-EXEC-10
func TestOpenedSessionOutlivesTheOpenersContext(t *testing.T) {
	b := &fakeBackend{prompt: "$ "}
	s := newService(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	info, err := s.Open(ctx, "fake", terminal.StartRequest{Owner: "alice", Size: size})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	b.mu.Lock()
	life := b.ctxs[0]
	b.mu.Unlock()
	if life.Err() != nil {
		t.Fatal("the program's context ended with the opener's")
	}
	if _, err := s.Send(context.Background(), "alice", info.ID, terminal.SendRequest{Input: []byte("x"), Timeout: 200 * time.Millisecond}); err != nil {
		t.Fatalf("the session no longer works after the opener's context ended: %v", err)
	}
	if err := s.Close(context.Background(), "alice", info.ID); err != nil {
		t.Fatal(err)
	}
	if life.Err() == nil {
		t.Fatal("Close left the program's context alive")
	}
}

// An Open still waiting for its first prompt is cancelled and awaited by the
// owner's end and by the host's end: neither returns while it may still be
// published, and nothing is published after.
//
//dsh:test DH-T-EXEC-10
func TestEndsSettleOpensInFlight(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(*terminal.Service) error
	}{
		{"CloseOwner", func(s *terminal.Service) error { return s.CloseOwner(context.Background(), "alice") }},
		{"Shutdown", func(s *terminal.Service) error { return s.Shutdown(context.Background()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			b := &fakeBackend{prompt: "$ ", start: func(*fakeConn) { close(started) }} // never prompts
			s := newService(t, b)
			errc, done := make(chan error, 1), make(chan struct{})
			t.Cleanup(func() { _ = s.Shutdown(context.Background()); joinWithin(t, done) })
			go func() {
				defer close(done)
				_, err := s.Open(context.Background(), "fake", terminal.StartRequest{Owner: "alice", Size: size})
				errc <- err
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("the backend never started")
			}
			if err := tc.end(s); err != nil {
				t.Fatal(err)
			}
			// The end awaits the Open's settling inside the service (it leaves
			// the pending set and the opening fence before it is done), not the
			// opener's goroutine receiving the result: that is checked after.
			if pending, opening := terminal.OpensInFlight(s); pending != 0 || opening != 0 {
				t.Fatalf("%s returned before the Open in flight settled: %d pending, %d opening", tc.name, pending, opening)
			}
			select {
			case <-b.conn(0).Exited():
			default:
				t.Fatal("the program of the cancelled Open still runs")
			}
			if got := s.List("alice"); len(got) != 0 {
				t.Fatalf("published after the end: %v", got)
			}
			select {
			case err := <-errc:
				if err == nil {
					t.Fatal("the cancelled Open succeeded")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the cancelled Open never returned")
			}
		})
	}
}
