package subagent_test

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// ledgerOf folds the stored log of root.
func (e *env) ledgerOf(root session.ID) subagent.Ledger {
	e.t.Helper()
	r, done := must2(e.sess.OpenRead(bg, root))
	defer done()
	return must(subagent.ReadLedger(bg, r))
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

func childrenOf(runs []subagent.Run) []session.ID {
	var out []session.ID
	for _, r := range runs {
		out = append(out, r.Child)
	}
	return out
}

// Scenario "Fan-out limit refuses the extra child", DH-D-SUBAGENT-3: with a
// limit of 3 concurrent children the fourth start of the tree is refused with
// limit-fan-out before anything is recorded, and the ledger holds 3 running
// runs; a freed slot admits the next start.
//
//dsh:test DH-T-SUBAGENT-10
func TestFanOutLimitRefusesTheExtraChild(t *testing.T) {
	e := newEnvOn(t, memstore.New(), subagent.Config{MaxActive: 3}, hang, hang, hang, hang)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	var acts []subagent.Activation
	for _, id := range []string{"k1", "k2", "k3"} {
		s := e.spec(id)
		s.Creator = lead
		acts = append(acts, must(e.rt.Start(c, s)))
	}
	s := e.spec("k4")
	s.Creator = lead
	waitRequests(t, e.tr, 3)
	_, err := e.rt.Start(c, s)
	if !errors.Is(err, subagent.ErrLimitFanOut) {
		t.Fatalf("the fourth start: %v, want %s", err, subagent.CodeLimitFanOut)
	}
	if _, ok := e.reg.Get("k4"); ok {
		t.Fatal("the refused child exists")
	}
	l := e.ledgerOf("lead")
	if got := childrenOf(l.Running()); !slices.Equal(got, []session.ID{"k1", "k2", "k3"}) || l.Starts() != 3 {
		t.Fatalf("ledger running %v of %d starts, want k1 k2 k3 of 3", got, l.Starts())
	}
	for _, r := range l.Running() {
		if r.Creator != "lead" || r.Depth != 1 || r.Provider != subagent.ProviderLocal || r.Kind != subagent.KindSpawn {
			t.Fatalf("started record %+v", r.Started)
		}
	}

	must(0, acts[0].Dispose(bg))
	if _, err := e.rt.Start(c, s); err != nil {
		t.Fatalf("a start after a slot was freed: %v", err)
	}
	waitRequests(t, e.tr, 4)
}

// DH-D-SUBAGENT-3: a child is at its creator's depth plus one, recorded in its
// header; with the default depth limit of 1 a child cannot delegate.
//
//dsh:test DH-T-SUBAGENT-10
func TestDepthLimitRefusesAGrandchild(t *testing.T) {
	e := newEnv(t, hang)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	s := e.spec("k1")
	s.Creator = lead
	k1 := must(e.rt.Start(c, s))
	waitRequests(t, e.tr, 1)
	if h := k1.Agent().Session().Header(); h.DelegationDepth != 1 || h.Creator != "lead" || h.Origin != "subagent" {
		t.Fatalf("child header %+v", h)
	}
	g := e.spec("g1")
	g.Creator = k1.Agent().Ref()
	if _, err := e.rt.Start(c, g); !errors.Is(err, subagent.ErrLimitDepth) {
		t.Fatalf("a grandchild at the default depth limit: %v, want %s", err, subagent.CodeLimitDepth)
	}
	if l := e.ledgerOf("lead"); l.Starts() != 1 {
		t.Fatalf("the refused grandchild was recorded: %+v", l.Runs)
	}
}

// Scenario "Lineage survives restart", DH-D-SUBAGENT-2: on a SQLite home, a
// root's two finished children are in its ledger with their end reasons after
// the store is reopened, and their sessions name the root. A run the dead host
// left open is closed as interrupted at the tree's first use, and the start
// budget counts every recorded run across the restart.
//
//dsh:test DH-T-SUBAGENT-7
func TestLineageSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	cfg := subagent.Config{MaxStartsPerTree: 4}
	st1 := must(sqlite.Open(bg, path))
	e1 := newEnvOn(t, st1, cfg, fakemodel.Reply("one"), fakemodel.Reply("two"))
	lead := e1.rootAgent("lead")
	_, c := e1.component("C")
	for _, id := range []string{"a", "b"} {
		s := e1.spec(id)
		s.Creator = lead
		if r := settled(t, must(e1.rt.Start(c, s))); r.Stop != subagent.StopCompleted {
			t.Fatalf("%s: %+v", id, r)
		}
	}
	// A run whose host died between A3 and S5.
	d := must(subagent.StartedType.Draft(subagent.Started{Run: "run_lost", Child: "lost", Creator: "lead",
		Name: "lost", Provider: subagent.ProviderLocal, Kind: subagent.KindSpawn, Depth: 1}))
	must(e1.sess.RecordLogOnly(bg, "lead", []event.Draft{d}, session.LogOnlyOptions{}))
	e1.root.Dispose()
	must(0, st1.Close(bg))

	st2 := must(sqlite.Open(bg, path))
	t.Cleanup(func() { _ = st2.Close(bg) })
	e2 := newEnvOn(t, st2, cfg, fakemodel.Reply("three"))
	l := e2.ledgerOf("lead")
	if len(l.Runs) != 3 || len(l.Running()) != 1 {
		t.Fatalf("reopened ledger %+v", l.Runs)
	}
	for _, r := range l.Runs[:2] {
		if !r.Settled || r.Stop != subagent.StopCompleted || r.Cleanup != subagent.CleanupOK {
			t.Fatalf("run %s: %+v", r.Child, r)
		}
		rd, done := must2(e2.sess.OpenRead(bg, r.Child))
		h := rd.Header()
		done()
		if h.Creator != "lead" || h.Origin != "subagent" || h.DelegationDepth != 1 {
			t.Fatalf("child %s header %+v", r.Child, h)
		}
	}

	_, c2 := e2.component("C")
	root := agent.Ref{Session: "lead"}
	s := e2.spec("c")
	s.Creator = root
	settled(t, must(e2.rt.Start(c2, s)))
	l = e2.ledgerOf("lead")
	if i := slices.IndexFunc(l.Runs, func(r subagent.Run) bool { return r.Child == "lost" }); l.Runs[i].Stop != subagent.StopInterrupted {
		t.Fatalf("the lost run: %+v", l.Runs[i])
	}
	if len(l.Running()) != 0 || l.Starts() != 4 {
		t.Fatalf("ledger after the restart %+v", l.Runs)
	}
	s = e2.spec("d")
	s.Creator = root
	if _, err := e2.rt.Start(c2, s); !errors.Is(err, subagent.ErrLimitTotalWork) {
		t.Fatalf("the fifth start of the tree: %v, want %s", err, subagent.CodeLimitTotalWork)
	}
}
