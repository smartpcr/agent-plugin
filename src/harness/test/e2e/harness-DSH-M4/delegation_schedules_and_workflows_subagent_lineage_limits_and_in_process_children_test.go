//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// sllOuterT is the test running the suite; each scenario wraps it in an sllTB.
var sllOuterT *testing.T

var sllBG = context.Background()

const sllRoute vocab.RouteID = "r/sll"

// sllHang is a model turn that streams a prefix and never finishes: the child
// stays running, holding its slot.
var sllHang = fakemodel.Turn{Events: []fakemodel.Event{fakemodel.Text("working")}, Hang: true}

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: the testkit fake model takes a testing.TB and
// registers cleanups and end-of-test checks; this TB runs them when the
// scenario ends and turns a Fatal into the failing step's error.
// ---------------------------------------------------------------------------

type sllFatal struct{}

type sllTB struct {
	testing.TB

	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *sllTB) Helper() {}

func (t *sllTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *sllTB) TempDir() string {
	dir, err := os.MkdirTemp("", "sll-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (t *sllTB) Error(args ...any)            { t.record(fmt.Sprint(args...)) }
func (t *sllTB) Errorf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)) }
func (t *sllTB) Fail()                        { t.record("failed") }
func (t *sllTB) FailNow()                     { t.record("failed"); panic(sllFatal{}) }
func (t *sllTB) Fatal(args ...any)            { t.record(fmt.Sprint(args...)); panic(sllFatal{}) }
func (t *sllTB) Fatalf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)); panic(sllFatal{}) }
func (t *sllTB) Skip(args ...any)             { t.Fatal("skip is not allowed in a required scenario") }
func (t *sllTB) Skipf(f string, args ...any)  { t.Fatal("skip is not allowed in a required scenario") }
func (t *sllTB) SkipNow()                     { t.Fatal("skip is not allowed in a required scenario") }
func (t *sllTB) Skipped() bool                { return false }

func (t *sllTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

func (t *sllTB) record(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, msg)
}

func (t *sllTB) failure() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

// finish runs the cleanups last-registered first, as testing does, and
// returns every failure recorded during the scenario.
func (t *sllTB) finish() error {
	for {
		t.mu.Lock()
		n := len(t.cleanups)
		if n == 0 {
			t.mu.Unlock()
			break
		}
		f := t.cleanups[n-1]
		t.cleanups = t.cleanups[:n-1]
		t.mu.Unlock()
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(sllFatal); !ok {
						t.record(fmt.Sprint("cleanup panicked: ", r))
					}
				}
			}()
			f()
		}()
	}
	return t.failure()
}

// sllTry runs f, turning a Fatal or a must panic into an error.
func sllTry(tb *sllTB, f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(sllFatal); ok {
				err = tb.failure()
				return
			}
			err = fmt.Errorf("%v", r)
		}
	}()
	return f()
}

func sllMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ---------------------------------------------------------------------------
// The in-process delegation world: a real agent registry and driver over a
// session service on a store, the scripted model on one route, and the real
// subagent manager with its boundary services.
// ---------------------------------------------------------------------------

type sllEnv struct {
	root *cordis.Context
	reg  agent.Registry
	sess session.Service
	rt   subagent.Runtime
	tr   *fakemodel.Transport
}

func sllNewEnv(tb *sllTB, st store.Store, cfg subagent.Config, sb sandbox.Resolver, turns ...fakemodel.Turn) *sllEnv {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	tb.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		sllMust(0, sllMust(root.Use(c, cordis.None{})).Wait())
	}
	sllMust(0, sllMust(root.Use(prompt.Component, prompt.Defaults())).Wait())
	var tsvc tools.Service
	var ps *prompt.Service
	g := sllMust(root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
		if tsvc, err = tools.Key.Get(c); err != nil {
			return err
		}
		ps, err = prompt.Key.Get(c)
		return err
	}))
	sllMust(0, g.Wait())
	models := llm.New()
	e := &sllEnv{root: root, reg: agent.NewRegistry(root), tr: fakemodel.NewTransport(tb, turns...)}
	fakemodel.Register(tb, models, sllRoute, e.tr)
	e.sess = session.NewService(root, st, session.Config{})
	opts := driver.FactoryOptions{Context: root, Scopes: scope.NewTable(root), Models: models, Tools: tsvc, Prompt: ps, Sessions: e.sess}
	f := sllMust(driver.NewFactory(opts))
	sllMust(e.reg.SetFactory(root, f))
	if sb == nil {
		sb = &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}
	}
	e.rt = subagent.New(e.reg,
		subagent.WithInteractions(human.New()),
		subagent.WithSandbox(sb),
		subagent.WithSessions(e.sess),
		subagent.WithConfig(cfg))
	return e
}

// rootAgent creates an idle root agent with session id.
func (e *sllEnv) rootAgent(id session.ID) agent.Ref {
	h := sllMust(e.reg.Create(e.root, agent.CreateOptions{Session: id, Model: agent.ModelSelection{Route: sllRoute}}))
	return h.Agent().Ref()
}

// component is the context of a loaded component that delegates.
func (e *sllEnv) component(name string) *cordis.Context {
	var c *cordis.Context
	f := sllMust(e.root.Apply(name, func(ctx *cordis.Context) error { c = ctx; return nil }))
	sllMust(0, f.Wait())
	return c
}

func (e *sllEnv) spec(id string, creator agent.Ref) subagent.Spec {
	return subagent.Spec{Session: session.ID(id), Creator: creator, Prompt: "do it",
		Model: &agent.ModelSelection{Route: sllRoute}}
}

func (e *sllEnv) waitRequests(n int) error {
	ctx, cancel := context.WithTimeout(sllBG, 10*time.Second)
	defer cancel()
	if err := e.tr.WaitRequests(ctx, n); err != nil {
		return fmt.Errorf("model request %d was never sent: %w", n, err)
	}
	return nil
}

func (e *sllEnv) ledgerOf(root session.ID) (subagent.Ledger, error) {
	r, done, err := e.sess.OpenRead(sllBG, root)
	if err != nil {
		return subagent.Ledger{}, err
	}
	defer done()
	return subagent.ReadLedger(sllBG, r)
}

func sllSettled(a subagent.Activation) (subagent.Result, error) {
	ctx, cancel := context.WithTimeout(sllBG, 10*time.Second)
	defer cancel()
	return a.Result(ctx)
}

// ---------------------------------------------------------------------------
// Scenario state and steps.
// ---------------------------------------------------------------------------

type sllState struct {
	tb *sllTB

	cfg  subagent.Config
	env  *sllEnv
	lead agent.Ref
	comp *cordis.Context

	acts     []subagent.Activation
	startErr []error

	// Lineage scenario: the SQLite home and its first store.
	dbPath string
	st1    *sqlite.Store

	// Sandbox scenario: the fake resolver and the child's activation.
	sb    *sandboxtest.Resolver
	child subagent.Activation
}

func (s *sllState) given(f func() error) error { return sllTry(s.tb, f) }

// --- Scenario: Fan-out limit refuses the extra child ---

func (s *sllState) aTreeWithFanOutLimit(n int) error {
	s.cfg = subagent.Config{MaxActive: n}
	return nil
}

func (s *sllState) aRootAgentThatDelegates(id string) error {
	return s.given(func() error {
		// Every admitted child hangs on its first turn so it keeps its slot.
		turns := make([]fakemodel.Turn, s.cfg.MaxActive)
		for i := range turns {
			turns[i] = sllHang
		}
		s.env = sllNewEnv(s.tb, memstore.New(), s.cfg, nil, turns...)
		s.lead = s.env.rootAgent(session.ID(id))
		s.comp = s.env.component("C")
		return nil
	})
}

func (s *sllState) theRootSpawnsChildren(n int) error {
	return s.given(func() error {
		for i := 1; i <= n; i++ {
			if i == n {
				// The earlier children are running before the last start.
				if err := s.env.waitRequests(n - 1); err != nil {
					return err
				}
			}
			act, err := s.env.rt.Start(s.comp, s.env.spec(fmt.Sprintf("k%d", i), s.lead))
			s.acts = append(s.acts, act)
			s.startErr = append(s.startErr, err)
		}
		return nil
	})
}

func (s *sllState) theLastSpawnReturns(code string) error {
	if len(s.startErr) == 0 {
		return errors.New("no spawn was attempted")
	}
	for i, err := range s.startErr[:len(s.startErr)-1] {
		if err != nil {
			return fmt.Errorf("spawn %d was refused: %v", i+1, err)
		}
	}
	err := s.startErr[len(s.startErr)-1]
	if !errors.Is(err, subagent.ErrLimitFanOut) {
		return fmt.Errorf("the last spawn: %v, want %s", err, subagent.CodeLimitFanOut)
	}
	var se *subagent.Error
	if !errors.As(err, &se) || !strings.HasSuffix(string(se.Code), "/"+code) {
		return fmt.Errorf("the last spawn's code: %v, want …/%s", err, code)
	}
	return nil
}

func (s *sllState) theLedgerRecordsRunning(root string, n int) error {
	l, err := s.env.ledgerOf(session.ID(root))
	if err != nil {
		return err
	}
	var want []session.ID
	for i := 1; i <= n; i++ {
		want = append(want, session.ID(fmt.Sprintf("k%d", i)))
	}
	var got []session.ID
	for _, r := range l.Running() {
		got = append(got, r.Child)
		if r.Creator != session.ID(root) || r.Depth != 1 || r.Provider != subagent.ProviderLocal || r.Kind != subagent.KindSpawn {
			return fmt.Errorf("started record %+v", r.Started)
		}
	}
	if !slices.Equal(got, want) || l.Starts() != n {
		return fmt.Errorf("ledger running %v of %d starts, want %v of %d", got, l.Starts(), want, n)
	}
	return nil
}

func (s *sllState) theRefusedChildWasNeverCreated() error {
	id := session.ID(fmt.Sprintf("k%d", len(s.startErr)))
	if _, ok := s.env.reg.Get(id); ok {
		return fmt.Errorf("the refused child %s is registered", id)
	}
	if kids := s.env.rt.Children(s.comp); len(kids) != len(s.startErr)-1 || slices.Contains(kids, id) {
		return fmt.Errorf("the component owns %v", kids)
	}
	return nil
}

// --- Scenario: Lineage survives restart ---

func (s *sllState) aRootWithTwoFinishedChildrenOnSQLite(root, a, b string) error {
	return s.given(func() error {
		s.dbPath = filepath.Join(s.tb.TempDir(), "sessions.db")
		s.st1 = sllMust(sqlite.Open(sllBG, s.dbPath))
		st1 := s.st1
		s.tb.Cleanup(func() { _ = st1.Close(sllBG) })
		s.env = sllNewEnv(s.tb, s.st1, subagent.Config{}, nil, fakemodel.Reply("one"), fakemodel.Reply("two"))
		s.lead = s.env.rootAgent(session.ID(root))
		s.comp = s.env.component("C")
		for _, id := range []string{a, b} {
			act, err := s.env.rt.Start(s.comp, s.env.spec(id, s.lead))
			if err != nil {
				return fmt.Errorf("start %s: %w", id, err)
			}
			r, err := sllSettled(act)
			if err != nil {
				return fmt.Errorf("result of %s: %w", id, err)
			}
			if r.Stop != subagent.StopCompleted {
				return fmt.Errorf("child %s did not finish: %+v", id, r)
			}
		}
		return nil
	})
}

func (s *sllState) theStoreIsReopened() error {
	return s.given(func() error {
		s.env.root.Dispose()
		if err := s.st1.Close(sllBG); err != nil {
			return fmt.Errorf("close the first store: %w", err)
		}
		st2 := sllMust(sqlite.Open(sllBG, s.dbPath))
		s.tb.Cleanup(func() { _ = st2.Close(sllBG) })
		s.env = sllNewEnv(s.tb, st2, subagent.Config{}, nil)
		return nil
	})
}

func (s *sllState) theLedgerListsChildrenWithEndReason(root, a, b, stop string) error {
	l, err := s.env.ledgerOf(session.ID(root))
	if err != nil {
		return err
	}
	if got := len(l.Runs); got != 2 || len(l.Running()) != 0 {
		return fmt.Errorf("reopened ledger %+v, want two settled runs", l.Runs)
	}
	for i, want := range []string{a, b} {
		r := l.Runs[i]
		if string(r.Child) != want || !r.Settled || string(r.Stop) != stop || r.Cleanup != subagent.CleanupOK {
			return fmt.Errorf("run %d: %+v, want child %s settled %s", i, r, want, stop)
		}
		if r.Creator != session.ID(root) || r.Depth != 1 {
			return fmt.Errorf("run %d lineage: %+v", i, r.Started)
		}
	}
	return nil
}

func (s *sllState) theChildSessionsNameTheRoot(a, b, root string) error {
	for _, id := range []string{a, b} {
		rd, done, err := s.env.sess.OpenRead(sllBG, session.ID(id))
		if err != nil {
			return fmt.Errorf("open child %s: %w", id, err)
		}
		h := rd.Header()
		done()
		if h.Creator != root || h.Origin != "subagent" || h.DelegationDepth != 1 {
			return fmt.Errorf("child %s header %+v, want creator %s", id, h, root)
		}
	}
	return nil
}

// --- Scenario: Child sandbox capped by parent ---

func (s *sllState) aParentWithReadOnlyPolicy(id string) error {
	return s.given(func() error {
		s.sb = &sandboxtest.Resolver{Default: sandbox.ReadOnly}
		s.env = sllNewEnv(s.tb, memstore.New(), subagent.Config{}, s.sb, sllHang)
		s.lead = s.env.rootAgent(session.ID(id))
		s.comp = s.env.component("C")
		if p := sllMust(s.sb.Resolve(sllBG, sandbox.Request{Session: session.ID(id)})); p.Mode() != sandbox.ReadOnly {
			return fmt.Errorf("the parent runs %s, want read-only", p.Mode())
		}
		return nil
	})
}

func (s *sllState) aChildRequestsAccess(id, mode string) error {
	return s.given(func() error {
		sp := s.env.spec(id, s.lead)
		sp.Sandbox = sandbox.Mode(mode)
		act, err := s.env.rt.Start(s.comp, sp)
		if err != nil {
			return fmt.Errorf("start %s: %w", id, err)
		}
		s.child = act
		return s.env.waitRequests(1)
	})
}

func (s *sllState) theChildRunsWithTheParentsCeiling(id, mode string) error {
	return s.given(func() error {
		want := sandbox.Mode(mode)
		if p := sllMust(s.sb.Resolve(sllBG, sandbox.Request{Session: session.ID(id)})); p.Mode() != want {
			return fmt.Errorf("the child runs %s, want the parent's %s", p.Mode(), want)
		}
		ch := s.sb.Changes()
		if len(ch) != 1 || ch[0].Session != session.ID(id) || ch[0].To != want {
			return fmt.Errorf("mode changes %+v, want one setting %s to %s", ch, id, want)
		}
		return nil
	})
}

func (s *sllState) wideningTheChildIsRefused(id, mode string) error {
	sid, m := session.ID(id), sandbox.Mode(mode)
	if _, err := s.sb.Resolve(sllBG, sandbox.Request{Session: sid, Mode: m}); herr.Kind(err) != sandbox.CodeCeiling {
		return fmt.Errorf("an explicit %s request of the child: %v, want %s", m, err, sandbox.CodeCeiling)
	}
	if err := s.sb.SetMode(sllBG, sid, m); herr.Kind(err) != sandbox.CodeCeiling {
		return fmt.Errorf("setting the child to %s: %v, want %s", m, err, sandbox.CodeCeiling)
	}
	if p, err := s.sb.Resolve(sllBG, sandbox.Request{Session: sid}); err != nil || p.Mode() != sandbox.ReadOnly {
		return fmt.Errorf("after the refused change the child runs %v (%v)", p.Mode(), err)
	}
	return nil
}

func InitializeScenario_delegation_schedules_and_workflows_subagent_lineage_limits_and_in_process_children(ctx *godog.ScenarioContext) {
	s := &sllState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = sllState{tb: &sllTB{TB: sllOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if err := s.tb.finish(); err != nil && stepErr == nil {
			return c, fmt.Errorf("scenario cleanup: %w", err)
		}
		return c, nil
	})

	ctx.Step(`^a subagent tree whose limit is (\d+) concurrent children$`, s.aTreeWithFanOutLimit)
	ctx.Step(`^a root agent "([^"]+)" that delegates through a component$`, s.aRootAgentThatDelegates)
	ctx.Step(`^the root spawns (\d+) children$`, s.theRootSpawnsChildren)
	ctx.Step(`^the fourth spawn returns "([^"]+)"$`, s.theLastSpawnReturns)
	ctx.Step(`^the ledger of "([^"]+)" records (\d+) running children$`, s.theLedgerRecordsRunning)
	ctx.Step(`^the refused child was never created$`, s.theRefusedChildWasNeverCreated)

	ctx.Step(`^a root "([^"]+)" with two finished children "([^"]+)" and "([^"]+)" on a temp SQLite home$`, s.aRootWithTwoFinishedChildrenOnSQLite)
	ctx.Step(`^the store is reopened$`, s.theStoreIsReopened)
	ctx.Step(`^the ledger fold of "([^"]+)" lists children "([^"]+)" and "([^"]+)" with end reason "([^"]+)"$`, s.theLedgerListsChildrenWithEndReason)
	ctx.Step(`^the child sessions "([^"]+)" and "([^"]+)" name the root "([^"]+)"$`, s.theChildSessionsNameTheRoot)

	ctx.Step(`^a parent "([^"]+)" with a read-only sandbox policy$`, s.aParentWithReadOnlyPolicy)
	ctx.Step(`^a child "([^"]+)" requests "([^"]+)" access$`, s.aChildRequestsAccess)
	ctx.Step(`^the child "([^"]+)" runs with the parent's "([^"]+)" ceiling$`, s.theChildRunsWithTheParentsCeiling)
	ctx.Step(`^widening the child "([^"]+)" to "([^"]+)" is refused by the ceiling$`, s.wideningTheChildIsRefused)
}

func TestE2E_delegation_schedules_and_workflows_subagent_lineage_limits_and_in_process_children(t *testing.T) {
	sllOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_delegation_schedules_and_workflows_subagent_lineage_limits_and_in_process_children,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"delegation_schedules_and_workflows_subagent_lineage_limits_and_in_process_children.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
