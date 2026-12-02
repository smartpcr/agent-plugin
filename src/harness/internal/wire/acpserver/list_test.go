package acpserver_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

func ids(list []acpwire.Session) []string {
	var out []string
	for _, s := range list {
		out = append(out, s.ID)
	}
	slices.Sort(out)
	return out
}

// session/list reads the stored root sessions (query.List): a closed session
// is listed, a fresh connection over the same store lists what another
// connection created, cwd filters, and a subagent's session is never listed.
func TestSessionListReadsTheStore(t *testing.T) {
	st := memstore.New()
	root, reg, _ := newRegistryOn(t, st, fakemodel.Reply("a"), fakemodel.Reply("b"), fakemodel.Reply("kid"))
	first := dial(t, must(acpserver.New(acpserver.Options{Owner: root, Agents: reg, Query: query.New(st)})), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must(first.Initialize(ctx))
	dirA, dirB := t.TempDir(), t.TempDir()
	a := must(first.NewSession(ctx, dirA))
	b := must(first.NewSession(ctx, dirB))
	must(first.Prompt(ctx, a, "one"))
	must(first.Prompt(ctx, b, "two"))

	parent, ok := reg.Get(session.ID(a))
	if !ok {
		t.Fatalf("no agent for session %s", a)
	}
	kid := must(reg.Create(root, agent.CreateOptions{Session: "ses_acp_list_kid", Parent: parent.Ref(), Cwd: dirA}))
	t.Cleanup(func() { _ = kid.Dispose(context.Background()) })
	must(agent.Send(ctx, kid.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, By: "test", Text: "work"}))
	must(0, agent.WaitIdle(ctx, kid.Agent()))
	must(0, first.CloseSession(ctx, a))

	if got, want := ids(must(first.ListSessions(ctx, ""))), ids([]acpwire.Session{{ID: a}, {ID: b}}); !slices.Equal(got, want) {
		t.Fatalf("session/list after close = %v; want %v (closed listed, subagent left out)", got, want)
	}

	root2, reg2, _ := newRegistryOn(t, st)
	fresh := dial(t, must(acpserver.New(acpserver.Options{Owner: root2, Agents: reg2, Query: query.New(st)})), nil)
	must(fresh.Initialize(ctx))
	if got := ids(must(fresh.ListSessions(ctx, ""))); !slices.Equal(got, ids([]acpwire.Session{{ID: a}, {ID: b}})) {
		t.Fatalf("session/list on a fresh connection = %v; want [%s %s]", got, a, b)
	}
	list := must(fresh.ListSessions(ctx, dirB))
	if len(list) != 1 || list[0].ID != b || list[0].Cwd != dirB {
		t.Fatalf("session/list in %s = %+v; want only %s", dirB, list, b)
	}
	if got := ids(must(fresh.ListSessions(ctx, dirA))); !slices.Equal(got, []string{a}) {
		t.Fatalf("session/list in %s = %v; want only %s, not its subagent", dirA, got, a)
	}

	// One session a page: the client follows nextCursor through every page,
	// including one the subagent filter leaves empty, and loses none.
	root3, reg3, _ := newRegistryOn(t, st)
	paged := dial(t, must(acpserver.New(acpserver.Options{Owner: root3, Agents: reg3, Query: query.New(st), PageSize: 1})), nil)
	must(paged.Initialize(ctx))
	if got := ids(must(paged.ListSessions(ctx, ""))); !slices.Equal(got, ids([]acpwire.Session{{ID: a}, {ID: b}})) {
		t.Fatalf("paged session/list = %v; want [%s %s] across pages", got, a, b)
	}
}
