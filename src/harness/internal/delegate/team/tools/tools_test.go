package teamtools

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

var bg = context.Background()

// newTools is the task tools over a held root "lead" whose tree has "rev";
// the board is off.
func newTools(t *testing.T) (*Tools, *team.Board) {
	t.Helper()
	c := cordis.New()
	c.Loggers().ClearExporters()
	c.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(c.Dispose)
	sess := session.NewService(c, memstore.New(), session.Config{})
	h, err := sess.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "lead"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	b := team.NewBoard(sess, nil)
	roots := map[session.ID]session.ID{"lead": "lead", "rev": "lead"}
	return New(b, func(_ context.Context, a session.ID) (session.ID, error) {
		if r, ok := roots[a]; ok {
			return r, nil
		}
		return "", ErrNoTree
	}), b
}

func runAs(id session.ID) tools.Run { return tools.Run{CallID: "c1", Agent: agent.Ref{Session: id}} }

// visible is the names of the declarations active for agent.
func visible(t *testing.T, ts *Tools, id session.ID) []string {
	t.Helper()
	var out []string
	for _, d := range ts.Declarations() {
		if err := d.Err(); err != nil {
			t.Fatalf("%s: %v", d.Name(), err)
		}
		ok, err := d.Active(tools.Target{Agent: agent.Ref{Session: id}})
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			out = append(out, d.Name())
		}
	}
	return out
}

// policy is the team policy section's text for id.
func policy(t *testing.T, ts *Tools, id session.ID) string {
	t.Helper()
	p, err := ts.PolicyFor(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

//dsh:test DH-T-SUBAGENT-28
func TestTeamModeOffHidesTheToolsAndThePolicy(t *testing.T) {
	ts, b := newTools(t)
	for _, id := range []session.ID{"lead", "rev"} {
		if v := visible(t, ts, id); len(v) != 0 || policy(t, ts, id) != "" {
			t.Fatalf("mode off: %s sees tools %v and policy %q", id, v, policy(t, ts, id))
		}
	}
	if _, err := ts.Create(bg, CreateIn{Subject: "x"}, runAs("rev")); !errors.Is(err, &team.Error{Code: team.CodeModeOff}) {
		t.Fatalf("a task call with the mode off: %v", err)
	}

	if err := b.SetMode(bg, "lead", team.Actor{Principal: "user:alice"}, true, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []session.ID{"lead", "rev"} {
		if v := visible(t, ts, id); len(v) != 4 || policy(t, ts, id) != Policy {
			t.Fatalf("mode on: %s sees tools %v and policy %q", id, v, policy(t, ts, id))
		}
	}
	if v := visible(t, ts, "stranger"); len(v) != 0 {
		t.Fatalf("an agent outside any tree sees %v", v)
	}
}

// Scenario: a failure to read the tree or the board is an error, not "off".
// When the root's log cannot be opened, or the tree lookup fails, every task
// tool's activation and the policy section fail instead of silently dropping
// the team's tools; an agent outside any tree still just sees nothing.
func TestAnUnreadableBoardIsAnErrorNotOff(t *testing.T) {
	_, b := newTools(t)
	fault := errors.New("disk on fire")
	ts := New(b, func(_ context.Context, a session.ID) (session.ID, error) {
		switch a {
		case "orphan":
			return "ghost", nil // a root whose log is not in the store
		case "broken":
			return "", fault
		}
		return "", &subagent.Error{Code: subagent.CodeNotInTree}
	})
	for _, id := range []session.ID{"orphan", "broken"} {
		for _, d := range ts.Declarations() {
			if ok, err := d.Active(tools.Target{Agent: agent.Ref{Session: id}}); err == nil || ok {
				t.Fatalf("%s for %s: active %v, err %v; want an error", d.Name(), id, ok, err)
			}
		}
		if p, err := ts.PolicyFor(bg, id); !errors.Is(err, &team.Error{Code: team.CodeUnavailable}) || p != "" {
			t.Fatalf("policy for %s = %q, %v; want team/board-unavailable", id, p, err)
		}
	}
	if _, err := ts.PolicyFor(bg, "broken"); !errors.Is(err, fault) {
		t.Fatalf("the cause is lost: %v", err)
	}
	if v := visible(t, ts, "stranger"); len(v) != 0 || policy(t, ts, "stranger") != "" {
		t.Fatalf("an agent outside any tree sees %v", v)
	}
}

func TestTaskToolsActAsTheCaller(t *testing.T) {
	ts, b := newTools(t)
	if err := b.SetMode(bg, "lead", team.Actor{Principal: "user:alice"}, true, false); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a", "b"} {
		if _, err := ts.Create(bg, CreateIn{Subject: s}, runAs("lead")); err != nil {
			t.Fatal(err)
		}
	}
	if c, err := ts.Create(bg, CreateIn{Subject: "c", BlockedBy: " 1, ,2", WriteScopes: "src/**"}, runAs("lead")); err != nil ||
		!slices.Equal(c.BlockedBy, []string{"1", "2"}) || !slices.Equal(c.WriteScopes, []string{"src/**"}) || c.Ready {
		t.Fatalf("create with lists: %+v %v", c, err)
	}
	got, err := ts.Update(bg, UpdateIn{ID: "2", Op: "claim", ExpectedRevision: 1}, runAs("rev"))
	if err != nil || got.Owner != "rev" || got.Status != "in_progress" || got.Revision != 2 {
		t.Fatalf("claim: %+v %v", got, err)
	}
	if _, err := ts.Update(bg, UpdateIn{ID: "2", Op: "release", ExpectedRevision: 1}, runAs("rev")); !errors.Is(err, &team.Error{Code: team.CodeStale}) {
		t.Fatalf("stale release: %v", err)
	}
	p1, err := ts.List(bg, ListIn{Limit: 2}, runAs("rev"))
	if err != nil || len(p1.Tasks) != 2 || p1.Cursor != "2" {
		t.Fatalf("first page %+v %v", p1, err)
	}
	p2, err := ts.List(bg, ListIn{Limit: 2, Cursor: p1.Cursor}, runAs("rev"))
	if err != nil || len(p2.Tasks) != 1 || p2.Tasks[0].ID != "3" || p2.Cursor != "" {
		t.Fatalf("second page %+v %v", p2, err)
	}
	un, err := ts.List(bg, ListIn{Unowned: true}, runAs("lead"))
	if err != nil || len(un.Tasks) != 2 {
		t.Fatalf("unowned %+v %v", un, err)
	}
	if _, err := ts.Get(bg, GetIn{ID: "1"}, runAs("stranger")); !errors.Is(err, &team.Error{Code: team.CodeUnavailable}) {
		t.Fatalf("a caller outside any tree: %v", err)
	}
}
