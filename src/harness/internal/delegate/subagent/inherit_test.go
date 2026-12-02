package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// statSeam is the filesystem seam's Stat over the real filesystem.
type statSeam struct{}

func (statSeam) Stat(_ context.Context, r fs.Ref) (fs.Info, error) {
	fi, err := os.Stat(r.Path)
	if errors.Is(err, os.ErrNotExist) {
		return fs.Info{}, nil
	}
	if err != nil {
		return fs.Info{}, err
	}
	typ := fs.TypeFile
	if fi.IsDir() {
		typ = fs.TypeDir
	}
	return fs.Info{Exists: true, Type: typ, Target: fs.Target{Display: r.Path}}, nil
}

// lineAt is where the session log b last carries the working-directory
// context line of dir, -1 for nowhere.
func lineAt(b, dir string) int {
	line, _ := json.Marshal(workdir.ContextLine(dir))
	return strings.LastIndex(b, strings.Trim(string(line), `"`))
}

// DH-D-SUBAGENT-4: a child starts in its creator's working directory as of
// the start (A2), not the one the creator was created in: a spawned child's
// header records it, a forked child's log moves to it after the inherited
// prefix, and the driver's working-directory service sends each child's
// first request with it (its log's context line).
func TestChildStartsInTheCreatorsWorkingDirectory(t *testing.T) {
	base := must(filepath.EvalSymlinks(t.TempDir()))
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	must(0, os.Mkdir(a, 0o755))
	must(0, os.Mkdir(b, 0o755))
	e := newEnvWith(t, memstore.New(), subagent.Config{}, true,
		fakemodel.Reply("noted"), fakemodel.Reply("spawned"), fakemodel.Reply("forked"))
	h := must(e.reg.Create(e.root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: route}, Cwd: a}))
	la := h.Agent()
	must(agent.Send(bg, la, agent.ListNextTurn, agent.InboxMessage{Source: "test", Text: "look around"}))
	waitRequests(t, e.tr, 1)
	must(0, agent.WaitIdle(bg, la))
	must(e.wd.Change(bg, "lead", b))

	_, c := e.component("C")
	if r := settled(t, must(e.rt.Start(c, e.childOf("k1", la.Ref())))); r.Stop != subagent.StopCompleted {
		t.Fatalf("spawned child %+v", r)
	}
	rd, done := must2(e.sess.OpenRead(bg, "k1"))
	cwd := rd.Header().Cwd
	done()
	if cwd != b {
		t.Fatalf("the spawned child's header cwd %q, want %q", cwd, b)
	}
	if l := e.logOf("k1"); lineAt(l, b) < 0 || lineAt(l, a) >= 0 {
		t.Fatalf("the spawned child's context does not name only %s: %s", b, l)
	}

	s := e.childOf("k2", la.Ref())
	s.Provider = local.Fork(e.sess)
	if r := settled(t, must(e.rt.Start(c, s))); r.Stop != subagent.StopCompleted || r.Output != "forked" {
		t.Fatalf("forked child %+v", r)
	}
	if l := e.logOf("k2"); lineAt(l, a) < 0 || lineAt(l, b) < lineAt(l, a) {
		t.Fatalf("the forked child's context does not move from %s to %s: %s", a, b, l)
	}
}

const route2 vocab.RouteID = "r/sub2"

// DH-D-SUBAGENT-4: a child given no model takes the route its creator's next
// step would use, a selection made after the creator's last turn included;
// one given a model runs on it. A forked child's inherited prefix names the
// creator's old route in its request headers, yet the fork runs on the route
// its start chose, as the ledger records.
func TestChildInheritsTheCreatorsModelRoute(t *testing.T) {
	e := newEnv(t, fakemodel.Reply("noted"), fakemodel.Reply("one-k2"))
	tr2 := fakemodel.NewTransport(t, fakemodel.Reply("two-k1"), fakemodel.Reply("two-k3"), fakemodel.Reply("two-k4"))
	fakemodel.Register(t, e.models, route2, tr2)
	lead := e.rootAgent("lead")
	la, _ := e.reg.Get("lead")
	must(agent.Send(bg, la, agent.ListNextTurn, agent.InboxMessage{Source: "test", Text: "remember"}))
	waitRequests(t, e.tr, 1)
	must(0, agent.WaitIdle(bg, la))
	ls, _ := e.sess.Get("lead")
	must(ls.Flush(bg))
	must(agent.SelectModel(bg, la, agent.ModelSelection{Route: route2}))
	_, c := e.component("C")

	inherit := func(s subagent.Spec) subagent.Spec { s.Model = nil; return s }
	fork := func(s subagent.Spec) subagent.Spec { s.Provider = local.Fork(e.sess); return s }
	for _, tc := range []struct {
		name string
		spec subagent.Spec
		want string
		at   vocab.RouteID
	}{
		{"a spawned child with no model", inherit(e.childOf("k1", lead)), "two-k1", route2},
		{"a spawned child given a route", e.childOf("k2", lead), "one-k2", route},
		{"a fork given another route", fork(e.childOf("k3", lead)), "two-k3", route2},
		{"a fork with no model", fork(inherit(e.childOf("k4", lead))), "two-k4", route2},
	} {
		if tc.name == "a fork given another route" {
			tc.spec.Model = &agent.ModelSelection{Route: route2}
		}
		if r := settled(t, must(e.rt.Start(c, tc.spec))); r.Output != tc.want {
			t.Fatalf("%s: %+v, want %q from %s", tc.name, r, tc.want, tc.at)
		}
	}
	if len(tr2.Requests()) != 3 || len(e.tr.Requests()) != 2 {
		t.Fatalf("requests: %d on %s, %d on %s", len(tr2.Requests()), route2, len(e.tr.Requests()), route)
	}
	for _, r := range e.ledgerOf("lead").Runs {
		if want := map[session.ID]vocab.RouteID{"k1": route2, "k2": route, "k3": route2, "k4": route2}[r.Child]; r.Route != string(want) {
			t.Fatalf("the ledger records %s on %q, want %s", r.Child, r.Route, want)
		}
	}
}

// gate is a Preparer that stops in Prepare until proceed is closed, after
// closing reached.
type gate struct {
	reached, proceed chan struct{}
}

func (g gate) Prepare(ctx context.Context, r subagent.PrepareRequest) (subagent.Seed, error) {
	close(g.reached)
	<-g.proceed
	return local.Spawn().Prepare(ctx, r)
}

// DH-D-SUBAGENT-4: the working directory is captured at A2, the admission:
// a creator that moves while its child's start waits in preparation, or for
// a releasing run of the same name, starts the child where it moved to.
func TestChildCapturesTheDirectoryAtAdmission(t *testing.T) {
	for _, wait := range []string{"preparation", "reservation"} {
		t.Run(wait, func(t *testing.T) {
			base := must(filepath.EvalSymlinks(t.TempDir()))
			a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
			must(0, os.Mkdir(a, 0o755))
			must(0, os.Mkdir(b, 0o755))
			turns := []fakemodel.Turn{fakemodel.Reply("done")}
			if wait == "reservation" {
				turns = append([]fakemodel.Turn{hang}, turns...)
			}
			e := newEnvWith(t, memstore.New(), subagent.Config{}, true, turns...)
			lead := must(e.reg.Create(e.root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: route}, Cwd: a})).Agent().Ref()
			_, c := e.component("C")
			rec := record(e.rt)
			g := gate{reached: make(chan struct{}), proceed: make(chan struct{})}
			s := e.childOf("k1", lead)
			s.Name, s.Provider = "w", g

			// The run to wait for: one of the same name, held releasing at S2.
			release := func() {}
			if wait == "reservation" {
				close(g.proceed)
				first := e.childOf("x1", lead)
				first.Name = "w"
				act := must(e.rt.Start(c, first))
				waitRequests(t, e.tr, 1)
				reached, proceed := rec.hold(t, "x1", "S2")
				go func() { _ = act.Dispose(bg) }()
				within(t, reached, "the first run releasing")
				release = proceed
			}
			started := make(chan subagent.Activation, 1)
			go func() { started <- must(e.rt.Start(c, s)) }()
			within(t, g.reached, "the start in its preparation")
			must(e.wd.Change(bg, "lead", b))
			if wait == "preparation" {
				close(g.proceed)
			} else {
				select {
				case <-started:
					t.Fatal("the start was admitted while the run of its name was releasing")
				case <-time.After(20 * time.Millisecond):
				}
				release()
			}
			settled(t, <-started)
			rd, done := must2(e.sess.OpenRead(bg, "k1"))
			cwd := rd.Header().Cwd
			done()
			if cwd != b {
				t.Fatalf("the child's header cwd %q, want %q where its creator moved", cwd, b)
			}
		})
	}
}

// DH-D-SUBAGENT-3: a start whose lineage cannot be read is refused before
// admission, with subagent/ledger-unavailable: neither a creator whose header
// read fails (taken for a root, its child would pass the depth limit) nor an
// ancestor's (the walk would stop short of the root and charge the wrong
// tree).
func TestUnreadableLineageRefusesTheStart(t *testing.T) {
	t.Run("creator", func(t *testing.T) {
		e := newEnv(t, fakemodel.Reply("done"))
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		settled(t, must(e.rt.Start(c, e.childOf("k1", lead))))

		flaky := &flakyRead{Service: e.sess, id: "k1"}
		flaky.armed.Store(true)
		e.with(subagent.Config{}, subagent.WithSessions(flaky))
		k1 := agent.Ref{Session: "k1"}
		if _, err := e.rt.Start(c, e.childOf("g1", k1)); !errors.Is(err, subagent.ErrLedger) {
			t.Fatalf("a child of an unreadable creator: %v, want %s", err, subagent.CodeLedger)
		}
		if _, _, err := e.sess.OpenRead(bg, "g1"); err == nil {
			t.Fatal("the refused child was stored")
		}
		if _, err := e.rt.Start(c, e.childOf("g1", k1)); !errors.Is(err, subagent.ErrLimitDepth) {
			t.Fatalf("a child of a depth-1 creator: %v, want %s", err, subagent.CodeLimitDepth)
		}
	})
	t.Run("ancestor", func(t *testing.T) {
		e := newEnv(t, fakemodel.Reply("done"))
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		settled(t, must(e.rt.Start(c, e.childOf("k1", lead))))
		g1 := must(e.reg.Create(e.root, agent.CreateOptions{Session: "g1", Model: agent.ModelSelection{Route: route},
			Parent: agent.Ref{Session: "k1"}, Depth: 2})).Agent().Ref()

		flaky := &flakyRead{Service: e.sess, id: "k1"}
		flaky.armed.Store(true)
		e.with(subagent.Config{MaxDepth: 3}, subagent.WithSessions(flaky))
		if _, err := e.rt.Start(c, e.childOf("x1", g1)); !errors.Is(err, subagent.ErrLedger) {
			t.Fatalf("a child under an unreadable ancestor: %v, want %s", err, subagent.CodeLedger)
		}
		if _, _, err := e.sess.OpenRead(bg, "x1"); err == nil {
			t.Fatal("the refused child was stored")
		}
		if l := e.ledgerOf("lead"); len(l.Runs) != 1 {
			t.Fatalf("the root's ledger %+v", l.Runs)
		}
	})
}
