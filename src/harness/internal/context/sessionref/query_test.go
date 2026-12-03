package sessionref_test

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/sessionref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// querySource is a QuerySource over a memstore holding session "sa" (a user
// prompt and its answer), with the default caller policy.
func querySource(t *testing.T) sessionref.QuerySource {
	t.Helper()
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	reg := views.New()
	if _, err := views.RegisterBuiltins(reg); err != nil {
		t.Fatal(err)
	}
	st := memstore.New()
	svc := session.NewService(root, st, session.Config{Folder: reg})
	h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "sa"}})
	if err != nil {
		t.Fatal(err)
	}
	u, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: userMsg(t, "a1", "cli", "plan the release")})
	if err != nil {
		t.Fatal(err)
	}
	a, err := event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: assistantMsg(t, "ship on friday")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.AppendGroup(ctx, []event.Draft{u, a}); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(ctx); err != nil {
		t.Fatal(err)
	}
	q := query.New(st)
	return sessionref.QuerySource{
		Query:   func(context.Context) (*query.Service, error) { return q, nil },
		Callers: sessionref.LocalOwner,
	}
}

// DH-D-CONTEXT-4: the production source reads the cited session through the
// query service as the citing principal's caller; the local owner sees it,
// any other principal and a missing session are refused alike.
func TestQuerySourceCapturesUnderTheCallersPrincipal(t *testing.T) {
	ctx := context.Background()
	src := querySource(t)
	for _, owner := range []string{agent.SourceUser, "cli"} {
		cp, err := src.Capture(ctx, owner, "sa")
		if err != nil {
			t.Fatalf("%s: %v", owner, err)
		}
		if cp.ID != "sa" || len(cp.Messages) != 2 || text(cp.Messages[0]) != "plan the release" || text(cp.Messages[1]) != "ship on friday" {
			t.Fatalf("%s: captured %+v", owner, cp)
		}
		if cp.Through == 0 {
			t.Fatalf("%s: through %d", owner, cp.Through)
		}
	}
	for _, c := range []struct {
		principal string
		id        session.ID
	}{{"sdk:client", "sa"}, {"web-peer", "sa"}, {"", "sa"}, {"cli", "s-missing"}} {
		_, err := src.Capture(ctx, c.principal, c.id)
		if !herr.Has(err, sessionref.CodeNotVisible) {
			t.Fatalf("%q reading %s: %v, want %s", c.principal, c.id, err, sessionref.CodeNotVisible)
		}
	}
	if _, err := (sessionref.QuerySource{Callers: sessionref.LocalOwner}).Capture(ctx, "cli", "sa"); !herr.Has(err, sessionref.CodeNotVisible) {
		t.Fatalf("no query service: %v", err)
	}
}
