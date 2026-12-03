package sdkserver_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/sdkserver"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// stored creates a session on cl and closes it: stored, not live.
func stored(t *testing.T, cl *client) session.ID {
	t.Helper()
	id := cl.create()
	var r protocol.LastSeqResult
	cl.call("session/close", protocol.SessionRef{SessionID: id}, &r)
	return session.ID(id)
}

// H-1: a due schedule's message, queued in a stored session's inbox, runs on
// the carrier: the open connection is told its events, and once idle the
// carrier disposes the agent.
func TestScheduleActivatesASessionOnTheCarrier(t *testing.T) {
	r := newRig(t, fakemodel.Reply("the scheduled reply"))
	srv := r.server()
	cl := connectTold(t, srv)
	sid, _ := cl.create()
	var closed protocol.LastSeqResult
	cl.call("session/close", protocol.SessionRef{SessionID: sid}, &closed)
	id := session.ID(sid)

	d := &schedule.SessionDeliverer{Sessions: r.svc, Store: r.st, Agents: r.reg, Activator: srv}
	if err := d.Deliver(context.Background(), sid, false, agent.InboxMessage{ID: "sched-1", Source: "schedule", Text: "wake up"}); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	for {
		e := decode[protocol.SessionEventNotification](t, cl.await(sdkserver.EventNotification))
		if e.SessionID != sid || e.RootSessionID != sid || e.Event.Seq <= closed.LastSeq {
			t.Fatalf("session.event = %+v, want %s after seq %d", e.Scope, sid, closed.LastSeq)
		}
		if e.Event.Type == "assistant/message" {
			if !strings.Contains(string(e.Event.Data), "the scheduled reply") {
				t.Fatalf("assistant/message = %s", e.Event.Data)
			}
			break
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for _, live := r.reg.Get(id); live; _, live = r.reg.Get(id) {
		if time.Now().After(deadline) {
			t.Fatal("the activated agent is still live once idle")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// H-1: a session the carrier holds may be resumed once to take the handle; a
// permission override on it is sdk/session-live, and a second connection is
// session/owned. A session a connection owns live is returned as is.
func TestCarriedSessionIsResumedOnce(t *testing.T) {
	r := newRig(t)
	srv := r.server()
	first, second := connect(t, srv), connect(t, srv)
	id := stored(t, first)

	a, release, err := srv.Activate(context.Background(), id)
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	_ = release
	if again, _, err := srv.Activate(context.Background(), id); err != nil || again != a {
		t.Fatalf("Activate of a live agent = %v, %v; want it as is", again, err)
	}
	first.refused("session/resume", protocol.SessionResumeParams{SessionID: string(id), PermissionMode: "plan"}, protocol.ReasonSessionLive)
	var res protocol.SessionResumeResult
	first.call("session/resume", protocol.SessionResumeParams{SessionID: string(id)}, &res)
	if res.SessionID != string(id) {
		t.Fatalf("resume = %+v", res)
	}
	if got, ok := r.reg.Get(id); !ok || got != a {
		t.Fatalf("after resume the live agent = %v, %v; want the activated one", got, ok)
	}
	second.refused("session/resume", protocol.SessionResumeParams{SessionID: string(id)}, string(store.CodeOwned))
	first.call("session/resume", protocol.SessionResumeParams{SessionID: string(id)}, &res)

	var closed protocol.LastSeqResult
	first.call("session/close", protocol.SessionRef{SessionID: string(id)}, &closed)
	if _, live := r.reg.Get(id); live {
		t.Fatal("the session is live after its new owner closed it")
	}

	owned := first.create()
	live, _ := r.reg.Get(session.ID(owned))
	if got, _, err := srv.Activate(context.Background(), session.ID(owned)); err != nil || got != live {
		t.Fatalf("Activate of a session the connection owns live = %v, %v; want it as is", got, err)
	}
	first.call("session/close", protocol.SessionRef{SessionID: owned}, &closed)
}
