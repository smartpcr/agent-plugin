package terminal_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

const (
	agentOwner  terminal.Owner = "agent"
	personOwner terminal.Owner = "user:s1"
)

func openShared(t *testing.T, s *terminal.Service) terminal.Info {
	t.Helper()
	info, err := s.Open(context.Background(), "fake", terminal.StartRequest{Owner: agentOwner, Session: "s1", Size: size, Dir: "d", Title: "build", Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func wantReason(t *testing.T, what string, err error, r herr.Reason) {
	t.Helper()
	if !herr.Has(err, r) {
		t.Fatalf("%s: %v; want %s", what, err, r)
	}
}

// After a take-over the opener may only read and let go; the person owns the
// terminal, which keeps running until they close it.
func TestTakeOverMovesControlAndTheOpenerOnlyReleases(t *testing.T) {
	ctx := context.Background()
	b := &fakeBackend{}
	s := newService(t, b)
	in := openShared(t, s)
	if in.Control != terminal.ControlOwner || !in.Shared || in.Title != "build" || in.Dir != "d" {
		t.Fatalf("opened %+v", in)
	}
	_, _, err := s.Read(personOwner, in.ID)
	wantReason(t, "a person's read before the take-over", err, terminal.ReasonForeignOwner)
	for range 2 { // the second is a no-op
		if err := s.TakeOver(personOwner, in.ID); err != nil {
			t.Fatal(err)
		}
	}
	wantReason(t, "another person", s.TakeOver("user:s2", in.ID), terminal.ReasonForeignOwner)
	if err := s.Input(personOwner, in.ID, []byte("mine")); err != nil {
		t.Fatal(err)
	}
	_, err = s.Send(ctx, agentOwner, in.ID, terminal.SendRequest{Input: []byte("agent")})
	wantReason(t, "send", err, terminal.ReasonPersonControl)
	wantReason(t, "input", s.Input(agentOwner, in.ID, []byte("agent")), terminal.ReasonPersonControl)
	wantReason(t, "signal", s.Signal(agentOwner, in.ID, subprocess.Interrupt), terminal.ReasonPersonControl)
	wantReason(t, "resize", s.Resize(agentOwner, in.ID, size), terminal.ReasonPersonControl)
	if got := b.conn(0).typedText(); got != "mine" {
		t.Fatalf("the program was typed %q", got)
	}
	if _, _, err := s.Read(agentOwner, in.ID); err != nil {
		t.Fatalf("the opener's read: %v", err)
	}
	if l := s.List(agentOwner); len(l) != 1 || l[0].Control != terminal.ControlPerson || l[0].Owner != agentOwner {
		t.Fatalf("the opener's list %+v", l)
	}
	if released, err := s.End(ctx, agentOwner, in.ID); err != nil || !released || b.conn(0).closeCount() != 0 {
		t.Fatalf("End by the opener = %v, %v (closes %d); want released", released, err, b.conn(0).closeCount())
	}
	_, _, err = s.Read(agentOwner, in.ID)
	wantReason(t, "read after the release", err, terminal.ReasonNotFound)
	if l := s.List(agentOwner); len(l) != 0 {
		t.Fatalf("the opener still lists %+v", l)
	}
	if l := s.List(personOwner); len(l) != 1 || l[0].Owner != personOwner {
		t.Fatalf("the person's list %+v", l)
	}
	if released, err := s.End(ctx, personOwner, in.ID); err != nil || released || b.conn(0).closeCount() != 1 {
		t.Fatalf("End by the person = %v, %v; want closed", released, err)
	}
}

// A terminal nobody shared, or one that is gone, cannot be taken.
func TestTakeOverNeedsASharedTerminal(t *testing.T) {
	s := newService(t, &fakeBackend{})
	in := open(t, s, agentOwner)
	wantReason(t, "unshared", s.TakeOver(personOwner, in.ID), terminal.ReasonForeignOwner)
	wantReason(t, "unknown", s.TakeOver(personOwner, "term-99"), terminal.ReasonNotFound)
	if _, err := s.Send(context.Background(), agentOwner, in.ID, terminal.SendRequest{Input: []byte("x"), Idle: time.Millisecond}); err != nil {
		t.Fatalf("the owner's send after a refused take-over: %v", err)
	}
}

// The opener's send that waits ends at the take-over with what it read.
func TestTakeOverEndsAWaitingSend(t *testing.T) {
	b := &fakeBackend{}
	s := newService(t, b)
	in := openShared(t, s)
	c := b.conn(0)
	c.onTyped(t, func() {
		c.write(t, "partial")()
		waitSeq(t, s, agentOwner, in.ID, 1)
		if err := s.TakeOver(personOwner, in.ID); err != nil {
			t.Error(err)
		}
	})
	res, err := s.Send(context.Background(), agentOwner, in.ID, terminal.SendRequest{Input: []byte("run"), UntilOnly: true, Timeout: 30 * time.Second})
	wantReason(t, "the waiting send", err, terminal.ReasonPersonControl)
	if !strings.Contains(res.Text, "partial") {
		t.Fatalf("the send returned %q; want what it had read", res.Text)
	}
}

// Input longer than one chunk stops at the take-over: no byte of the opener's
// follows the person's.
func TestTakeOverStopsTheOpenersTyping(t *testing.T) {
	b := &fakeBackend{}
	s := newService(t, b)
	in := openShared(t, s)
	c := b.conn(0)
	c.onTyped(t, func() {
		if err := s.TakeOver(personOwner, in.ID); err != nil {
			t.Error(err)
		}
		if err := s.Input(personOwner, in.ID, []byte("P")); err != nil {
			t.Error(err)
		}
	})
	// The fake holds 64 unread writes, so the opener cannot finish before the
	// take-over: 1 MiB is far more chunks than that.
	_, err := s.Send(context.Background(), agentOwner, in.ID, terminal.SendRequest{Input: []byte(strings.Repeat("a", 1<<20)), Timeout: 20 * time.Second})
	wantReason(t, "the interrupted send", err, terminal.ReasonPersonControl)
	go func() { // drain what the fake still announces
		for {
			select {
			case <-c.typed:
			case <-c.exited:
				return
			}
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.HasSuffix(c.typedText(), "P") {
		if time.Now().After(deadline) {
			t.Fatal("the person's key never came last")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The opener's end releases what a person took and ends the rest.
func TestCloseOwnerReleasesATakenTerminal(t *testing.T) {
	ctx := context.Background()
	b := &fakeBackend{}
	s := newService(t, b)
	taken, kept := openShared(t, s), openShared(t, s)
	if err := s.TakeOver(personOwner, taken.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseOwner(ctx, agentOwner); err != nil {
		t.Fatal(err)
	}
	if b.conn(0).closeCount() != 0 || b.conn(1).closeCount() != 1 {
		t.Fatalf("closes: taken %d, kept %d", b.conn(0).closeCount(), b.conn(1).closeCount())
	}
	wantReason(t, "taking a closed terminal", s.TakeOver(personOwner, kept.ID), terminal.ReasonNotFound)
	if l := s.List(personOwner); len(l) != 1 || l[0].ID != taken.ID {
		t.Fatalf("the person's list %+v", l)
	}
	if err := s.CloseOwner(ctx, personOwner); err != nil || b.conn(0).closeCount() != 1 {
		t.Fatalf("the person's end: %v, closes %d", err, b.conn(0).closeCount())
	}
}
