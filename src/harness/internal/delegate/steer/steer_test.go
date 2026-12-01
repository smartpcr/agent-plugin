package steer_test

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/steer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
)

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// A user message releases every waiter of the agent; a job or schedule
// notice releases none (DH-ADR-JOBS-3).
func TestUserMessageReleasesEveryWaiter(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	h, err := session.NewService(root, memstore.New(), session.Config{}).
		Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s-steer"}})
	if err != nil {
		t.Fatal(err)
	}
	in, err := agent.OpenInbox(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	var w steer.Watches
	t.Cleanup(w.Close)
	a, relA := w.Signal(in)
	b, relB := w.Signal(in)
	defer relA()
	defer relB()
	for i, src := range []string{"job", "schedule"} {
		if _, err := in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "n" + string(rune('0'+i)), Source: src, Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if closed(a) || closed(b) {
		t.Fatal("a notice released a wait")
	}
	if _, err := in.Send(ctx, agent.ListNextStep, agent.InboxMessage{ID: "u1", Source: agent.SourceUser, Text: "stop"}); err != nil {
		t.Fatal(err)
	}
	if !closed(a) || !closed(b) {
		t.Fatal("a user message did not release every waiter")
	}
	c, relC := w.Signal(in)
	defer relC()
	if closed(c) {
		t.Fatal("a later wait starts released")
	}
}
