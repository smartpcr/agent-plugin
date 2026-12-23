package tree_test

import (
	"reflect"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/tree"
)

func ev[T any](t *testing.T, seq int, typ *event.Type[T], v T) event.Event {
	t.Helper()
	d, err := typ.Draft(v)
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.Stamp(event.Seq(seq), int64(seq))
	if err != nil {
		t.Fatal(err)
	}
	return event.Of(r)
}

func started(t *testing.T, seq int, run, child, creator, name string, depth int) event.Event {
	return ev(t, seq, subagent.StartedType, subagent.Started{Run: run, Child: session.ID(child), Creator: session.ID(creator),
		Name: name, Provider: subagent.ProviderLocal, Kind: subagent.KindSpawn, Depth: depth})
}

func settled(t *testing.T, seq int, run, child string, stop subagent.StopReason, diag string, c subagent.CleanupState) event.Event {
	return ev(t, seq, subagent.SettledType, subagent.Settled{Run: run, Child: session.ID(child), Stop: stop, Diagnostic: diag, Cleanup: c})
}

// TestTreeFromTheLedger: members nest under their creator in start order, each
// stop reason is its own state, a resumed member shows its latest run, a member
// whose creator the ledger lacks sits under the root, and running members are
// counted for the panel indicator (DH-T-UIWORK-9, TC-33 gate half).
func TestTreeFromTheLedger(t *testing.T) {
	def := subagent.LedgerView()
	l := def.Init(session.Header{})
	for _, e := range []event.Event{
		started(t, 1, "r1", "s-rev", "root", "reviewer", 1),
		started(t, 2, "r2", "s-chk", "s-rev", "checker", 2),
		started(t, 3, "r3", "s-wr", "root", "writer", 1),
		settled(t, 4, "r2", "s-chk", subagent.StopError, "model refused", subagent.CleanupOK),
		settled(t, 5, "r3", "s-wr", subagent.StopCompleted, "", subagent.CleanupOK),
		started(t, 6, "r4", "s-ab", "root", "aborter", 1),
		settled(t, 7, "r4", "s-ab", subagent.StopAborted, "stopped by the owner", subagent.CleanupFailed),
		started(t, 8, "r5", "s-sf", "root", "never", 1),
		settled(t, 9, "r5", "s-sf", subagent.StopStartFailed, "no model", ""),
		started(t, 10, "r6", "s-lost", "s-gone", "orphan", 2),
		settled(t, 11, "r6", "s-lost", subagent.StopInterrupted, "", ""),
		ev(t, 12, subagent.StartedType, subagent.Started{Run: "r7", Child: "s-wr", Creator: "root", Name: "writer",
			Provider: subagent.ProviderLocal, Kind: subagent.KindResume, Depth: 1}),
	} {
		l, _ = def.Apply(l, e)
	}
	got := tree.Build("root", l)
	want := tree.Tree{Root: "root", Running: 2, Members: []tree.Node{
		{Session: "s-rev", Name: "reviewer", Provider: "local", Kind: "spawn", Depth: 1, Runs: 1, State: tree.StateRunning,
			Link: "/sessions/s-rev", Children: []tree.Node{
				{Session: "s-chk", Name: "checker", Provider: "local", Kind: "spawn", Depth: 2, Runs: 1, State: tree.StateError,
					Diagnostic: "model refused", Link: "/sessions/s-chk"},
			}},
		{Session: "s-wr", Name: "writer", Provider: "local", Kind: "resume", Depth: 1, Runs: 2, State: tree.StateRunning, Link: "/sessions/s-wr"},
		{Session: "s-ab", Name: "aborter", Provider: "local", Kind: "spawn", Depth: 1, Runs: 1, State: tree.StateAborted,
			Diagnostic: "stopped by the owner", CleanupFailed: true, Link: "/sessions/s-ab"},
		{Session: "s-sf", Name: "never", Provider: "local", Kind: "spawn", Depth: 1, Runs: 1, State: tree.StateStartFailed,
			Diagnostic: "no model", Link: "/sessions/s-sf"},
		{Session: "s-lost", Name: "orphan", Provider: "local", Kind: "spawn", Depth: 2, Runs: 1, State: tree.StateInterrupted, Link: "/sessions/s-lost"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tree\n got %+v\nwant %+v", got, want)
	}
	states := map[tree.State]bool{}
	for _, s := range []tree.State{tree.StateRunning, tree.StateCompleted, tree.StateAborted, tree.StateError, tree.StateStartFailed, tree.StateMaxTokens, tree.StateInterrupted} {
		if states[s] {
			t.Errorf("state %q is not distinct", s)
		}
		if k := msg.Key("work.tree.state." + string(s)); !msg.Has(k) {
			t.Errorf("state %q has no label %q", s, k)
		}
		states[s] = true
	}
}

// TestEmptyLedger: a root that delegated nothing has no member and nothing
// running.
func TestEmptyLedger(t *testing.T) {
	if got := tree.Build("root", subagent.Ledger{}); len(got.Members) != 0 || got.Running != 0 {
		t.Fatalf("empty ledger: %+v", got)
	}
}
