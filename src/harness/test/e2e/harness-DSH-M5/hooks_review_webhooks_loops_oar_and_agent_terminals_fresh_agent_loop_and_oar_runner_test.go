//go:build e2e

// Stage 8.4 (Fresh Agent Loop and OAR Runner). The prefix of this file's names is olr.
// The web host is booted as the att suite does.
package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/oarstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/oar"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/ralph"
)

const (
	olrFeature   = "hooks_review_webhooks_loops_oar_and_agent_terminals_fresh_agent_loop_and_oar_runner.feature"
	olrBundle    = "../../../internal/boot/profile/bundles/x.ralph.yml"
	olrRounds    = 3
	olrObjective = "Port the parser."
	// olrMarker is in the person's message and in nothing a child may see.
	olrMarker = "lighthouse"
	olrTask   = "copy the file"
	olrCall   = "call_1"
	// olrOarLayer mounts x.oar as an operator does, since no shipped layer does; %s is
	// the instance's configuration.
	olrOarLayer = `- insert:
    - id: subagents
      name: subagent.manager
    - id: oar
      name: x.olr-oar
      config: %s
    - id: oar-target
      name: tool.subagent
      config: {instance: oar, runner: oar}
`
)

// olrBase is attLayer without the terminal tools' bundle.
var olrBase = strings.Replace(attLayer, "- id: x.termtools\n  disabled: false\n", "", 1)

var olrRalphLayer = strings.Replace(olrBase, "- insert:\n", "- insert:\n    - id: scripted\n      name: x.olr-runner\n", 1) +
	fmt.Sprintf(`- id: x.ralph
  disabled: false
- id: x.ralph:tool
  name: x.ralph
  merge:
    provider: scripted
    maxRounds: %d
`, olrRounds)

// The x.oar row runs this test binary in place of Node. The package's one TestMain is
// dshbin's, so the stub takes over before it.
func init() {
	if _, ok := os.LookupEnv(oarstub.Env); ok {
		oarstub.Main(nil)
	}
}

var olrSuite struct {
	t  *testing.T
	kw map[string][]string
}

type olrState struct {
	wteState
	host   attHost
	work   string // the session's workspace, made before the host so that it goes after it
	runner *olrRunner
	clk    *clock.Manual
	dir    string // where oarstub records what it saw
	seen   oarstub.Seen
	text   string // the tool's result
	failed bool
}

// ---- the scripted child ----

// olrRunner is the provider "scripted": every child ends at once with a report that
// work remains.
type olrRunner struct {
	mu   sync.Mutex
	reqs []subagent.RunRequest
}

type olrRun struct{ out string }

func (olrRun) Done() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

func (r olrRun) Result() subagent.Result {
	return subagent.Result{Stop: subagent.StopCompleted, Output: r.out, Cleanup: subagent.CleanupOK}
}

func (*olrRunner) Provider() string                    { return "scripted" }
func (*olrRunner) Capabilities() subagent.Capabilities { return subagent.Capabilities{} }

func (r *olrRunner) Start(_ context.Context, req subagent.RunRequest) (subagent.Running, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, req)
	out, err := json.Marshal(olrReport(len(r.reqs)))
	return olrRun{string(out)}, err
}

func (r *olrRunner) requests() []subagent.RunRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]subagent.RunRequest(nil), r.reqs...)
}

func olrReport(n int) ralph.Report {
	return ralph.Report{Status: "continue", Summary: fmt.Sprintf("part %d is done", n), Evidence: []string{}, NextSteps: []string{fmt.Sprintf("do part %d", n+1)}}
}

func (r *olrRunner) item() catalog.Item {
	return catalog.Item{Name: "x.olr-runner", Component: cordis.Define("x.olr-runner", func(ctx *cordis.Context, _ cordis.None) error {
		_, err := subagent.RunnerKey(r.Provider()).Provide(ctx, r)
		return err
	})}
}

// ---- x.oar on a fake clock ----

// olrOarItem is oar.Component with clk for its clock, which the shipped component has no
// setting for.
func olrOarItem(clk oar.Clock) catalog.Item {
	const name = "x.olr-oar"
	return catalog.Item{Name: name, Config: reflect.TypeFor[oar.Config](), Component: cordis.Define(name, func(ctx *cordis.Context, c oar.Config) error {
		h, ok := external.HostOf(ctx)
		if !ok {
			return errors.New("the host gives an external runner nothing")
		}
		r, err := oar.New(oar.Options{Config: c, Registry: h.Registry, Secrets: h.Secrets, Home: h.Home, Clock: clk})
		if err != nil {
			return err
		}
		if _, err := ctx.Effect(name, func() (cordis.Disposer, error) { return r.Close, nil }); err != nil {
			return err
		}
		_, err = subagent.RunnerKey(r.Provider()).Provide(ctx, r)
		return err
	})}
}

func olrDirect(rt http.RoundTripper) http.RoundTripper { return rt }

func (s *olrState) bootOar() {
	s.clk, s.dir, s.work = clock.NewManual(time.Unix(0, 0)), s.tb.TempDir(), s.tb.TempDir()
	pkg := s.tb.TempDir()
	temphome.Write(s.tb, filepath.Join(pkg, "package.json"), "{}")
	script := oarstub.Script{Hang: oarstub.HangTurn, Agent: true, Dir: s.dir}.Value(s.tb)
	conf := oar.Config{Runtime: "claude", LaunchArgs: []string{"--permission-mode", "dontAsk"}, Node: hrdMust(os.Executable()), Package: pkg,
		Env: map[string]*string{oarstub.Env: &script}, StopGrace: 100 * time.Millisecond}
	layer := filepath.Join(s.tb.TempDir(), "oar.yml")
	temphome.Write(s.tb, layer, fmt.Sprintf(olrOarLayer, hrdMust(json.Marshal(conf))))
	s.host = attBootWith(s.tb, layer, olrBase, olrDirect, olrOarItem(s.clk))
}

// ---- the turn ----

// ask is a person's message to a new session, which the model answers with one call of
// tool and, once it has the result, a closing reply. It does not wait for the turn.
func (s *olrState) ask(text, tool string, args any) {
	ctx, cancel := context.WithTimeout(context.Background(), attWait)
	defer cancel()
	h := &s.host
	h.session = hrdMust(h.talk.Create(ctx, conversation.CreateRequest{Workspace: s.work})).Session
	h.model.Script(fakemodel.Calls(fakemodel.Tool(olrCall, tool, string(hrdMust(json.Marshal(args))))), fakemodel.Reply("done"))
	hrdMust(h.talk.Prompt(ctx, conversation.PromptRequest{Session: h.session, RequestID: olrCall, Text: text}))
}

// answered reads the call's result, if the session logged it.
func (s *olrState) answered() bool {
	for _, e := range s.host.events() {
		if e.Type() != event.ToolResult.Name() {
			continue
		}
		if p := hrdMust(event.ToolResult.Decode(e.Record())); p.CallID == olrCall {
			s.text, s.failed = mapcResultText(s.tb, p), p.IsError
			return true
		}
	}
	return false
}

// settles waits for the end of the turn and reads the call's result into out.
func (s *olrState) settles(out any) {
	s.host.await("the turn to end", func() bool {
		for _, e := range s.host.events() {
			if e.Type() == event.TurnEndType.Name() {
				return true
			}
		}
		return false
	})
	if !s.answered() || s.failed {
		s.tb.Fatalf("the call's result is %q (error %v), want a result", s.text, s.failed)
	}
	s.tb.Logf("the tool answers %s", s.text)
	s.must(json.Unmarshal([]byte(s.text), out))
}

func (s *olrState) runs() []subagent.Run {
	ctx, cancel := context.WithTimeout(context.Background(), attWait)
	defer cancel()
	log, done, err := s.host.sessions.OpenRead(ctx, s.host.session)
	s.must(err)
	defer done()
	return hrdMust(subagent.ReadLedger(ctx, log)).Runs
}

// ---- Loop stops at the round budget ----

func (s *olrState) bootRalph() {
	s.runner, s.work = &olrRunner{}, s.tb.TempDir()
	s.host = attBootWith(s.tb, olrBundle, olrRalphLayer, olrDirect, s.runner.item())
}

func (s *olrState) loops() {
	s.ask("The "+olrMarker+" is out. Run a ralph loop to port the parser.", ralph.ToolName, ralph.In{Objective: olrObjective})
	s.settles(&struct{}{})
}

func (s *olrState) fresh(n int) {
	reqs, ids := s.runner.requests(), map[string]bool{string(s.host.session): true}
	if len(reqs) != n {
		s.tb.Fatalf("%d children ran, want %d", len(reqs), n)
	}
	for i, r := range reqs {
		if r.Child == "" || ids[string(r.Child)] || r.Resume || r.Depth != 1 || r.Creator.Session != s.host.session {
			s.tb.Errorf("child %d is %q of %q at depth %d (resume %v), want a new session of the caller %s at depth 1", i+1, r.Child, r.Creator.Session, r.Depth, r.Resume, s.host.session)
		}
		ids[string(r.Child)] = true
	}
}

func (s *olrState) uninherited() {
	for i, r := range s.runner.requests() {
		n := i + 1
		if strings.Contains(r.Prompt, olrMarker) {
			s.tb.Errorf("child %d was given the conversation:\n%s", n, r.Prompt)
		}
		for _, want := range []string{olrObjective, fmt.Sprintf("round %d of at most %d", n, olrRounds)} {
			if !strings.Contains(r.Prompt, want) {
				s.tb.Errorf("child %d was not told %q:\n%s", n, want, r.Prompt)
			}
		}
		for m := 1; m <= olrRounds; m++ {
			if got := strings.Contains(r.Prompt, olrReport(m).Summary); got != (m == n-1) {
				s.tb.Errorf("child %d has the report of round %d: %v", n, m, got)
			}
		}
	}
}

func (s *olrState) limited(outcome, bound string, rounds int) {
	var out ralph.Out
	s.must(json.Unmarshal([]byte(s.text), &out))
	if string(out.Outcome) != outcome || string(out.Bound) != bound || out.RoundsStarted != rounds {
		s.tb.Errorf("ralph answers %q at %q after %d rounds, want %q at %q after %d", out.Outcome, out.Bound, out.RoundsStarted, outcome, bound, rounds)
	}
	if want := olrReport(rounds); out.LastReport == nil || !reflect.DeepEqual(*out.LastReport, want) {
		s.tb.Errorf("the last report is %+v, want %+v", out.LastReport, want)
	}
}

func (s *olrState) recorded(n int) {
	runs, reqs := s.runs(), s.runner.requests()
	if len(runs) != n || len(reqs) != n {
		s.tb.Fatalf("the ledger has %d runs of %d children, want %d: %+v", len(runs), len(reqs), n, runs)
	}
	for i, r := range runs {
		if r.Child != reqs[i].Child || r.Provider != "scripted" || r.ToolCall != olrCall || !r.Settled || r.Stop != subagent.StopCompleted {
			s.tb.Errorf("run %d is recorded as %+v, want child %s settled for %s", i+1, r, reqs[i].Child, olrCall)
		}
	}
}

// ---- OAR child reported unconfined and capped ----

func (s *olrState) delegates() {
	s.ask("Delegate the copy.", "subagent_oar", subagenttools.DelegateIn{Description: "copy", Prompt: olrTask, Wait: true})
	s.host.await("oarstub to hang", func() bool {
		if s.answered() {
			s.tb.Fatalf("the delegation ended before its child hung: %s", s.text)
		}
		s.seen, _ = oarstub.Read(s.dir)
		return s.seen.Hanging
	})
	if !strings.Contains(string(s.seen.Prompt), olrTask) {
		s.tb.Errorf("the child was sent %s, want the task %q", s.seen.Prompt, olrTask)
	}
	s.running()
}

// running holds while the limit is still pending: the run's only timer on the clock.
func (s *olrState) running() {
	if n := s.clk.Waiters(); n != 1 {
		s.tb.Fatalf("%d limits are pending on the fake clock, want the run's one", n)
	}
	if !subprocesstest.Alive(s.seen.Pid) || !subprocesstest.Alive(s.seen.Agent) || s.answered() {
		s.tb.Fatalf("at %s the child %d or its agent %d is gone, or the call has its result %q", s.clk.Now().Sub(time.Unix(0, 0)), s.seen.Pid, s.seen.Agent, s.text)
	}
}

func (s *olrState) capElapses() {
	s.clk.Advance(time.Hour - time.Second)
	s.running()
	s.clk.Advance(time.Second)
	if s.clk.Waiters() != 0 {
		s.tb.Fatal("the run's limit is longer than 1 h")
	}
	s.settles(&struct{}{})
}

func (s *olrState) stopped() {
	for what, pid := range map[string]int{"child": s.seen.Pid, "native agent": s.seen.Agent} {
		if !subprocesstest.Exited(pid) {
			s.tb.Errorf("the %s %d still runs", what, pid)
		}
	}
}

// settled is the run as the model was told it and as the ledger has it.
func (s *olrState) settled() (subagenttools.DelegateOut, subagent.Run) {
	var out subagenttools.DelegateOut
	s.must(json.Unmarshal([]byte(s.text), &out))
	runs := s.runs()
	if len(runs) != 1 || !runs[0].Settled || runs[0].Provider != "oar" || runs[0].ToolCall != olrCall {
		s.tb.Fatalf("the ledger has %+v, want the one settled OAR run", runs)
	}
	return out, runs[0]
}

func (s *olrState) timedOut(stop, why string) {
	out, run := s.settled()
	if out.Stop != stop || !strings.Contains(out.Diagnostic, why) {
		s.tb.Errorf("the model is told %q (%s), want %q with %q", out.Stop, out.Diagnostic, stop, why)
	}
	if string(run.Stop) != stop || !strings.Contains(run.Diagnostic, why) || run.Cleanup != subagent.CleanupOK {
		s.tb.Errorf("the ledger has %+v, want %q with %q, cleaned up", run, stop, why)
	}
}

func (s *olrState) unconfined(where, confined string) {
	out, run := s.settled()
	if !strings.Contains(out.Diagnostic, where) || out.Confined != confined {
		s.tb.Errorf("the model is told %q, confined %q; want %q, confined %q", out.Diagnostic, out.Confined, where, confined)
	}
	if !strings.Contains(run.Diagnostic, where) || string(run.Confined) != confined {
		s.tb.Errorf("the ledger has %q, confined %q; want %q, confined %q", run.Diagnostic, run.Confined, where, confined)
	}
}

// ---- godog ----

func InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_fresh_agent_loop_and_oar_runner(ctx *godog.ScenarioContext) {
	s := &olrState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if olrSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = olrState{wteState: wteState{tb: &mapcTB{TB: olrSuite.t}}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.tb == nil {
			return c, err
		}
		if cerr := s.tb.end(); cerr != nil {
			fmt.Printf("  -> error: cleanup: %s\n", strings.SplitN(cerr.Error(), "\n", 2)[0])
			return c, errors.Join(err, fmt.Errorf("cleanup: %w", cerr))
		}
		return c, err
	})
	(&mcrTrace{}).register(ctx, olrSuite.kw)
	step := func(text string, f func()) {
		ctx.Step(mapcLit(text), func() error { return s.run(f) })
	}

	step("a dsh web host with the x.ralph bundle turned on, a budget of 3 rounds and a scripted child that never reports complete", s.bootRalph)
	step("a person asks for a ralph run and the model calls ralph", s.loops)
	ctx.Step(`^exactly (\d+) children ran, each with a session of its own that resumes nothing$`, func(n int) error { return s.run(func() { s.fresh(n) }) })
	step("no child was given the conversation, only the objective, its round and the report of the round before", s.uninherited)
	ctx.Step(`^ralph answers "([^"]*)" at its bound "([^"]*)" after (\d+) rounds, with the last round's report$`, func(outcome, bound string, n int) error {
		return s.run(func() { s.limited(outcome, bound, n) })
	})
	ctx.Step(`^the session's ledger has those (\d+) runs and no other, each settled for that call$`, func(n int) error { return s.run(func() { s.recorded(n) }) })

	step("a dsh web host on a fake clock, with an OAR runner that sets no limit of its own and a delegation tool for it", s.bootOar)
	step("the model delegated a task to it, whose child oarstub hangs in its turn with a native agent of its own", s.delegates)
	step("the 1 h cap elapses on the fake clock, and not a second before", s.capElapses)
	step("the child and its native agent are stopped", s.stopped)
	ctx.Step(`^the outcome is failed\{timeout\}: the run ends in "([^"]*)" with "([^"]*)"$`, func(stop, why string) error {
		return s.run(func() { s.timedOut(stop, why) })
	})
	ctx.Step(`^the run is reported "([^"]*)" and confined only "([^"]*)", to the model and in the session's ledger$`, func(where, confined string) error {
		return s.run(func() { s.unconfined(where, confined) })
	})
}

func TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_fresh_agent_loop_and_oar_runner(t *testing.T) {
	kw, err := mcrKeywords(olrFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	olrSuite.t, olrSuite.kw = t, kw
	t.Cleanup(func() { olrSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "hooks_review_webhooks_loops_oar_and_agent_terminals_fresh_agent_loop_and_oar_runner",
		ScenarioInitializer: InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_fresh_agent_loop_and_oar_runner,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{olrFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the fresh agent loop and OAR runner scenarios failed")
	}
}
