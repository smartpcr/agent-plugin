//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/discover"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// mcfOuterT is the test running the suite; each scenario wraps it in an mcfTB.
var mcfOuterT *testing.T

var mcfBG = context.Background()

var mcfAgent = agent.Ref{Session: session.ID("mcp-fleet-e2e"), Incarnation: 1}

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: stubmcp.Build and stubmcp.HTTP take a testing.TB
// and register cleanups; this TB runs them when the scenario ends and turns a
// Fatal into the failing step's error.
// ---------------------------------------------------------------------------

type mcfFatal struct{}

type mcfTB struct {
	testing.TB

	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *mcfTB) Helper() {}

func (t *mcfTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *mcfTB) TempDir() string {
	dir, err := os.MkdirTemp("", "mcf-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (t *mcfTB) Error(args ...any)            { t.record(fmt.Sprint(args...)) }
func (t *mcfTB) Errorf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)) }
func (t *mcfTB) Fail()                        { t.record("failed") }
func (t *mcfTB) FailNow()                     { t.record("failed"); panic(mcfFatal{}) }
func (t *mcfTB) Fatal(args ...any)            { t.record(fmt.Sprint(args...)); panic(mcfFatal{}) }
func (t *mcfTB) Fatalf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)); panic(mcfFatal{}) }
func (t *mcfTB) Skip(...any)                  { t.Fatal("skip is not allowed in a required scenario") }
func (t *mcfTB) Skipf(string, ...any)         { t.Fatal("skip is not allowed in a required scenario") }
func (t *mcfTB) SkipNow()                     { t.Fatal("skip is not allowed in a required scenario") }
func (t *mcfTB) Skipped() bool                { return false }

func (t *mcfTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

func (t *mcfTB) record(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, msg)
}

func (t *mcfTB) failure() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

// finish runs the cleanups last-registered first and returns every failure
// recorded during the scenario.
func (t *mcfTB) finish() error {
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
					if _, ok := r.(mcfFatal); !ok {
						t.record(fmt.Sprint("cleanup panicked: ", r))
					}
				}
			}()
			f()
		}()
	}
	return t.failure()
}

// mcfTry runs f, turning a Fatal into an error.
func mcfTry(tb *mcfTB, f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(mcfFatal); ok {
				err = tb.failure()
				return
			}
			err = fmt.Errorf("%v", r)
		}
	}()
	return f()
}

// ---------------------------------------------------------------------------
// The tool-pipeline world: a session log, an approver, the real tool service.
// ---------------------------------------------------------------------------

// mcfLog is the session log the pipeline appends to.
type mcfLog struct {
	mu  sync.Mutex
	evs []event.Event
}

func (l *mcfLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := event.Seq(len(l.evs) + 1)
	rec, err := d.Stamp(seq, int64(seq))
	if err != nil {
		return event.Receipt{}, err
	}
	l.evs = append(l.evs, event.Of(rec))
	return event.Receipt{Seq: seq}, nil
}

func (l *mcfLog) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.evs)), nil
}

func (l *mcfLog) count(typ string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, ev := range l.evs {
		if ev.Type() == typ {
			n++
		}
	}
	return n
}

func (l *mcfLog) ofType(typ string) []event.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []event.Event
	for _, ev := range l.evs {
		if ev.Type() == typ {
			out = append(out, ev)
		}
	}
	return out
}

// disclosed folds the log through tools.disclosed, as the next step would.
func (l *mcfLog) disclosed() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	def := tools.DisclosedView()
	s := def.Init(session.Header{})
	for _, ev := range l.evs {
		if slices.Contains(def.Types, ev.Type()) {
			s, _ = def.Apply(s, ev)
		}
	}
	return s
}

// mcfApprover answers every ask once-allowed and counts the asks.
type mcfApprover struct {
	human.Registry
	asks atomic.Int32
}

func (a *mcfApprover) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	a.asks.Add(1)
	return human.Answer{Outcome: human.OutcomeAllowedOnce}, human.Actor{Channel: "tui", Name: "e2e"}, nil
}

// mcfStates records every fleet status transition per state.
type mcfStates struct {
	mu sync.Mutex
	n  map[fleet.State]int
}

func (r *mcfStates) note(_ string, s fleet.Status) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n[s.State]++
}

func (r *mcfStates) count(s fleet.State) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n[s]
}

type mcfState struct {
	tb     *mcfTB
	root   *cordis.Context
	svc    tools.Service
	appr   *mcfApprover
	fleet  *fleet.Fleet
	bridge *mcp.Bridge
	states *mcfStates
	log    *mcfLog

	results  []tools.Result
	first    tools.StepView
	callName string
	callID   string
}

func (s *mcfState) given(f func() error) error { return mcfTry(s.tb, f) }

// service mounts the session scope and the real tool service with an
// approval service over the counting approver.
func (s *mcfState) service() error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.tb.Cleanup(root.Dispose)
	fb, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = fb.Wait()
	}
	if err != nil {
		return fmt.Errorf("mount scope: %w", err)
	}
	var tab scope.Table
	g, err := root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		return fmt.Errorf("inject scope table: %w", err)
	}
	s.root, s.appr, s.log = root, &mcfApprover{}, &mcfLog{}
	s.svc = core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{},
		Approval: approval.New(approval.Config{Registry: s.appr})})
	return nil
}

// connect adds e to a new fleet and mounts the bridge over the tool service.
func (s *mcfState) connect(e fleet.Entry) error {
	if err := s.startFleet(e); err != nil {
		return err
	}
	return s.mountBridge(e.Name)
}

// startFleet adds e to a new fleet, which launches the server.
func (s *mcfState) startFleet(e fleet.Entry) error {
	s.states = &mcfStates{n: map[fleet.State]int{}}
	s.fleet = fleet.New(fleet.Options{Version: "e2e"})
	stop := s.fleet.Watch(s.states.note)
	s.tb.Cleanup(func() { stop(); _ = s.fleet.Close(context.Background()) })
	if err := s.fleet.Add(mcfBG, e); err != nil {
		return fmt.Errorf("fleet add %s: %w", e.Name, err)
	}
	return nil
}

// mountBridge mounts the bridge over the tool service and syncs name.
func (s *mcfState) mountBridge(name string) error {
	b, err := mcp.New(mcp.Options{Fleet: s.fleet, Tools: s.svc, Scope: s.root})
	if err != nil {
		return fmt.Errorf("bridge: %w", err)
	}
	s.bridge = b
	s.tb.Cleanup(b.Close)
	if err := b.Sync(name); err != nil {
		return fmt.Errorf("bridge sync %s: %w", name, err)
	}
	return nil
}

func (s *mcfState) stdioEntry(o stubmcp.Options, budget fleet.Budget) fleet.Entry {
	bin := stubmcp.Build(s.tb)
	return fleet.Entry{Name: "stub", Argv: append([]string{bin}, o.Flags()...),
		Launch:  sandbox.Trusted("e2e: the stub MCP server built by the test"),
		Restart: budget}
}

func (s *mcfState) resolve(disclosed []string) (tools.StepView, error) {
	v, err := s.svc.Resolve(mcfBG, tools.Target{Agent: mcfAgent, Disclosed: disclosed})
	if err != nil {
		return nil, fmt.Errorf("resolve: %w", err)
	}
	return v, nil
}

// call runs one model tool call through the guarded pipeline.
func (s *mcfState) call(v tools.StepView, id, name, args string) (tools.Result, error) {
	if v == nil {
		nv, err := s.resolve(nil)
		if err != nil {
			return tools.Result{}, err
		}
		defer nv.Release()
		v = nv
	}
	res, err := s.svc.ExecuteBatch(mcfBG, tools.Batch{View: v, Log: s.log,
		Calls: []tools.CallRequest{{ID: id, Name: name, Arguments: args}}})
	if err != nil {
		return tools.Result{}, fmt.Errorf("execute %s: %w", name, err)
	}
	if len(res.Results) != 1 {
		return tools.Result{}, fmt.Errorf("%d results for one call", len(res.Results))
	}
	return res.Results[0], nil
}

func (s *mcfState) declared(v tools.StepView) (full []string, deferred int) {
	for _, d := range tools.Declared(v) {
		full = append(full, d.Name())
	}
	slices.Sort(full)
	return full, len(tools.Undisclosed(v))
}

func (s *mcfState) hasTool(name string) (bool, error) {
	v, err := s.resolve(nil)
	if err != nil {
		return false, err
	}
	defer v.Release()
	_, ok := v.Lookup(name)
	return ok, nil
}

func mcfEventually(what string, ok func() bool) error {
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", what)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: MCP tool call passes the pipeline
// ---------------------------------------------------------------------------

func (s *mcfState) theStubStartedOverStdio() error {
	return s.given(func() error {
		if err := s.service(); err != nil {
			return err
		}
		if err := s.startFleet(s.stdioEntry(stubmcp.Options{}, fleet.Budget{})); err != nil {
			return err
		}
		if st, _ := s.fleet.Status("stub"); st.State != fleet.Connected {
			return fmt.Errorf("stub status %+v, want connected over stdio", st)
		}
		return nil
	})
}

func (s *mcfState) theBridgePublishesBehindApprover() error {
	return s.given(func() error {
		if err := s.mountBridge("stub"); err != nil {
			return err
		}
		if ok, err := s.hasTool("mcp__stub__echo"); err != nil || !ok {
			return fmt.Errorf("mcp__stub__echo not published (%v)", err)
		}
		return nil
	})
}

func (s *mcfState) theModelCallsWithText(name, text string) error {
	id := fmt.Sprintf("c%d", len(s.results)+1)
	res, err := s.call(nil, id, name, fmt.Sprintf(`{"text":%q}`, text))
	if err != nil {
		return err
	}
	s.callName, s.callID = name, id
	s.results = append(s.results, res)
	return nil
}

func (s *mcfState) theCallIsLoggedOnce() error {
	calls, results := s.log.ofType("tool/call"), s.log.ofType("tool/result")
	if len(calls) != 1 || len(results) != 1 {
		return fmt.Errorf("%d tool/call and %d tool/result events for one call, want 1 each", len(calls), len(results))
	}
	var call event.ToolCallPayload
	if err := json.Unmarshal([]byte(calls[0].Raw()), &call); err != nil {
		return fmt.Errorf("decode tool/call: %w", err)
	}
	var res event.ToolResultPayload
	if err := json.Unmarshal([]byte(results[0].Raw()), &res); err != nil {
		return fmt.Errorf("decode tool/result: %w", err)
	}
	if call.Name != s.callName || call.CallID != s.callID {
		return fmt.Errorf("logged tool/call %q id %q, want %q id %q", call.Name, call.CallID, s.callName, s.callID)
	}
	if res.CallID != call.CallID {
		return fmt.Errorf("logged tool/result for call %q, want %q", res.CallID, call.CallID)
	}
	return nil
}

func (s *mcfState) theApprovalAppliedOneShot(outcome string) error {
	if n := s.appr.asks.Load(); n != 1 {
		return fmt.Errorf("approver asked %d times, want 1", n)
	}
	for _, typ := range []string{"approval/asked", "approval/decided"} {
		if n := s.log.count(typ); n != 1 {
			return fmt.Errorf("%d %s events, want 1", n, typ)
		}
	}
	if got := s.results[0].Approval; got != outcome {
		return fmt.Errorf("result approval %q, want %q", got, outcome)
	}
	return nil
}

func (s *mcfState) theResultReachesTheModel(text string) error {
	r := s.results[0]
	if r.IsError || !strings.Contains(r.Text, text) {
		return fmt.Errorf("result %+v, want %q", r, text)
	}
	return nil
}

func (s *mcfState) aSecondCallAsksAgain(name string) error {
	res, err := s.call(nil, "c2", name, `{"text":"again"}`)
	if err != nil {
		return err
	}
	if res.IsError || !strings.Contains(res.Text, "again") {
		return fmt.Errorf("second call %+v", res)
	}
	if n := s.appr.asks.Load(); n != 2 {
		return fmt.Errorf("approver asked %d times after two calls: once-allowed must not carry over", n)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Crashed server restarted within budget
// ---------------------------------------------------------------------------

func (s *mcfState) theCrashingStub(budget int) error {
	return s.given(func() error {
		if err := s.service(); err != nil {
			return err
		}
		o := stubmcp.Options{CrashFrom: 2, CountFile: filepath.Join(s.tb.TempDir(), "calls")}
		return s.connect(s.stdioEntry(o, fleet.Budget{MaxRestarts: budget, InitialDelay: 10 * time.Millisecond}))
	})
}

func (s *mcfState) theModelCallsThreeTimes(name string) error {
	for i, text := range []string{"one", "two", "three"} {
		if i == 2 {
			// The third call goes to the restarted process.
			if err := mcfEventually("the restart", func() bool { return s.states.count(fleet.Connected) >= 2 }); err != nil {
				return err
			}
		}
		res, err := s.call(nil, fmt.Sprintf("c%d", i+1), name, fmt.Sprintf(`{"text":%q}`, text))
		if err != nil {
			return err
		}
		s.results = append(s.results, res)
	}
	return nil
}

func (s *mcfState) callReturns(n int, text string) error {
	r := s.results[n-1]
	if r.IsError || !strings.Contains(r.Text, text) {
		return fmt.Errorf("call %d %+v, want %q", n, r, text)
	}
	return nil
}

func (s *mcfState) callFails(n int, code string) error {
	r := s.results[n-1]
	if !r.IsError || string(r.Code) != code {
		return fmt.Errorf("call %d %+v, want failure %s", n, r, code)
	}
	return nil
}

func (s *mcfState) theFleetRestartedOnce() error {
	if n := s.states.count(fleet.Reconnecting); n != 1 {
		return fmt.Errorf("%d restarts, want 1", n)
	}
	return nil
}

func (s *mcfState) theEntryIsMarked(name, state string) error {
	if err := mcfEventually("entry "+state, func() bool {
		st, _ := s.fleet.Status(name)
		return string(st.State) == state
	}); err != nil {
		st, _ := s.fleet.Status(name)
		return fmt.Errorf("%w: status %+v", err, st)
	}
	if st, _ := s.fleet.Status(name); st.Stage != "restart" {
		return fmt.Errorf("status %+v, want the restart stage", st)
	}
	return nil
}

func (s *mcfState) theToolsAreWithdrawn(name string) error {
	return mcfEventually("the withdrawal of "+name+"'s tools", func() bool {
		ok, err := s.hasTool(mcp.ToolName(name, "echo"))
		return err == nil && !ok
	})
}

// ---------------------------------------------------------------------------
// Scenario: Large tool set disclosed on demand
// ---------------------------------------------------------------------------

func (s *mcfState) aStubWithManyTools(n int) error {
	return s.given(func() error {
		if err := s.service(); err != nil {
			return err
		}
		spec := stubmcp.HTTP(s.tb, stubmcp.Options{Tools: n})
		return s.connect(fleet.Entry{Name: "stub", HTTP: spec.HTTP})
	})
}

func (s *mcfState) theServiceAlsoHolds(pinned string) error {
	return s.given(func() error {
		pin := tools.Dynamic(tools.DynamicSpec{
			Name: pinned, Description: "Pinned " + pinned + ".", Origin: "e2e",
			Schema: json.RawMessage(`{"type":"object","properties":{}}`),
			Run: func(context.Context, json.RawMessage, tools.Run) (json.RawMessage, error) {
				return json.RawMessage(`"ok"`), nil
			},
		})
		if _, err := s.svc.RegisterSet(s.root, []*tools.Declaration{discover.Tool(), pin}); err != nil {
			return fmt.Errorf("register: %w", err)
		}
		return nil
	})
}

func (s *mcfState) theFirstRequestIsBuilt() error {
	v, err := s.resolve(nil)
	if err != nil {
		return err
	}
	s.first = v
	s.tb.Cleanup(v.Release)
	return nil
}

func (s *mcfState) onlyAreDeclared(a, b string) error {
	full, _ := s.declared(s.first)
	want := []string{a, b}
	slices.Sort(want)
	if !slices.Equal(full, want) {
		return fmt.Errorf("first request declares %v, want %v", full, want)
	}
	return nil
}

func (s *mcfState) toolsHeldBack(n int) error {
	_, deferred := s.declared(s.first)
	if deferred != n {
		return fmt.Errorf("%d tools undisclosed, want %d", deferred, n)
	}
	return nil
}

func (s *mcfState) theModelCallsDisclosure(name string) error {
	r, err := s.call(s.first, "d1", discover.Name, fmt.Sprintf(`{"query":%q}`, name))
	if err != nil {
		return err
	}
	if r.IsError || !strings.Contains(r.Text, name) {
		return fmt.Errorf("%s: %+v", discover.Name, r)
	}
	return nil
}

func (s *mcfState) theCurrentRequestDoesNotDeclare(name string) error {
	if full, _ := s.declared(s.first); slices.Contains(full, name) {
		return fmt.Errorf("the disclosure changed the current request: %v", full)
	}
	return nil
}

func (s *mcfState) theNextRequestDeclares(a, b, c string) error {
	disclosed := s.log.disclosed()
	if !slices.Equal(disclosed, []string{a}) {
		return fmt.Errorf("tools.disclosed = %v, want [%s]", disclosed, a)
	}
	v, err := s.resolve(disclosed)
	if err != nil {
		return err
	}
	defer v.Release()
	full, _ := s.declared(v)
	want := []string{a, b, c}
	slices.Sort(want)
	if !slices.Equal(full, want) {
		return fmt.Errorf("next request declares %v, want %v", full, want)
	}
	r, err := s.call(v, "d2", a, `{}`)
	if err != nil {
		return err
	}
	if r.IsError || !strings.Contains(r.Text, "tool_042") {
		return fmt.Errorf("call of the disclosed tool %+v", r)
	}
	return nil
}

func InitializeScenario_connectors_plugins_credentials_and_operations_mcp_client_and_server_fleet(ctx *godog.ScenarioContext) {
	s := &mcfState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = mcfState{tb: &mcfTB{TB: mcfOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if err := s.tb.finish(); err != nil && stepErr == nil {
			return c, fmt.Errorf("scenario cleanup: %w", err)
		}
		return c, nil
	})

	ctx.Step(`^the stub MCP server is started over stdio by the test$`, s.theStubStartedOverStdio)
	ctx.Step(`^the bridge publishes its tools behind an approver that allows each ask once$`, s.theBridgePublishesBehindApprover)
	ctx.Step(`^the model calls "([^"]+)" with text "([^"]*)"$`, s.theModelCallsWithText)
	ctx.Step(`^the call is logged once through the tool service$`, s.theCallIsLoggedOnce)
	ctx.Step(`^the approval was asked once and applied "([^"]+)"$`, s.theApprovalAppliedOneShot)
	ctx.Step(`^the result "([^"]*)" reaches the model$`, s.theResultReachesTheModel)
	ctx.Step(`^a second call to "([^"]+)" asks for approval again$`, s.aSecondCallAsksAgain)

	ctx.Step(`^the stub MCP server over stdio exits on its second call and has a restart budget of (\d+)$`, s.theCrashingStub)
	ctx.Step(`^the model calls "([^"]+)" three times$`, s.theModelCallsThreeTimes)
	ctx.Step(`^call (\d+) returns "([^"]*)"$`, s.callReturns)
	ctx.Step(`^call (\d+) fails "([^"]+)"$`, s.callFails)
	ctx.Step(`^the fleet restarted the server once$`, s.theFleetRestartedOnce)
	ctx.Step(`^the fleet entry "([^"]+)" is marked "([^"]+)"$`, s.theEntryIsMarked)
	ctx.Step(`^the tools of "([^"]+)" are withdrawn$`, s.theToolsAreWithdrawn)

	ctx.Step(`^a stub MCP server exposing (\d+) tools connected in-process through the bridge$`, s.aStubWithManyTools)
	ctx.Step(`^the tool service also holds the disclosure tool and a pinned tool "([^"]+)"$`, s.theServiceAlsoHolds)
	ctx.Step(`^the first request is built$`, s.theFirstRequestIsBuilt)
	ctx.Step(`^only "([^"]+)" and "([^"]+)" are declared$`, s.onlyAreDeclared)
	ctx.Step(`^(\d+) MCP tools are held back undisclosed$`, s.toolsHeldBack)
	ctx.Step(`^the model calls the disclosure tool for "([^"]+)"$`, s.theModelCallsDisclosure)
	ctx.Step(`^the current request still does not declare "([^"]+)"$`, s.theCurrentRequestDoesNotDeclare)
	ctx.Step(`^the next request declares "([^"]+)", "([^"]+)" and "([^"]+)"$`, s.theNextRequestDeclares)
}

func TestE2E_connectors_plugins_credentials_and_operations_mcp_client_and_server_fleet(t *testing.T) {
	mcfOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_mcp_client_and_server_fleet,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_mcp_client_and_server_fleet.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
