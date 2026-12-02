package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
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

// DH-D-SUBAGENT-4: a child given no model takes its creator's current route;
// one given a model keeps it.
func TestChildInheritsTheCreatorsModelRoute(t *testing.T) {
	e := newEnv(t, fakemodel.Reply("from one"))
	tr2 := fakemodel.NewTransport(t, fakemodel.Reply("from two"))
	fakemodel.Register(t, e.models, route2, tr2)
	h := must(e.reg.Create(e.root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: route2}}))
	lead := h.Agent().Ref()
	_, c := e.component("C")

	s := e.childOf("k1", lead)
	s.Model = nil
	if r := settled(t, must(e.rt.Start(c, s))); r.Output != "from two" {
		t.Fatalf("a child with no model %+v, want the creator's route %s", r, route2)
	}
	if r := settled(t, must(e.rt.Start(c, e.childOf("k2", lead)))); r.Output != "from one" {
		t.Fatalf("a child given route %s %+v", route, r)
	}
	if len(tr2.Requests()) != 1 || len(e.tr.Requests()) != 1 {
		t.Fatalf("requests: %d on %s, %d on %s", len(tr2.Requests()), route2, len(e.tr.Requests()), route)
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
