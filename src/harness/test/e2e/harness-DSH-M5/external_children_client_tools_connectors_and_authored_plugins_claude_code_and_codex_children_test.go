//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/acp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/codex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/sdkchild"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/meter"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/codexstandin"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// Stage 5.2 (DH-D-SUBAGENT-7/8, P-58): Claude Code and Codex children. The
// scenarios run the real subagent manager in this process; every child is a
// real process: service:stub-children (internal/testkit/stubchildren, built
// once per run into a temp dir and named by each provider's command setting)
// or a dsh built from this checkout.

const (
	cccFeature = "external_children_client_tools_connectors_and_authored_plugins_claude_code_and_codex_children.feature"
	// cccStubPkg is service:stub-children's package under the module root.
	cccStubPkg = "./internal/testkit/stubchildren"
	// cccMarkEnv is stubchildren.MarkEnv: each start writes <role>-<pid> there.
	cccMarkEnv = "STUBCHILDREN_MARKS"
	// cccRoute is the parent's scripted model route.
	cccRoute vocab.RouteID = "r/ccc"
	// cccBound bounds each settlement and each wait on a child.
	cccBound = 2 * time.Minute
	cccChild = "x"
)

var bgCCC = context.Background()

// cccSuite is the run's state: the suite's *testing.T (temp dirs, built
// binaries and fakes are cleaned up when it ends) and the module root.
var cccSuite struct {
	t        *testing.T
	mod      string
	stubOnce sync.Once
	stub     string
	stubErr  error
}

// cccMust panics with err; cccTry turns the panic back into the step's error.
func cccMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func cccTry(what string, fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s: %v", what, r)
		}
	}()
	fn()
	return nil
}

// cccGo is the running test's own go tool, or the go on PATH.
func cccGo() (string, error) {
	name := "go"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if p := filepath.Join(runtime.GOROOT(), "bin", name); runtime.GOROOT() != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	if p, err := exec.LookPath("go"); err == nil {
		return p, nil
	}
	return "", errors.New("fail (preflight: go-toolchain): no go tool in GOROOT or on PATH")
}

// cccGoCmd is a go command in the module root with the workspace off and no
// inherited GOFLAGS, as the harness gate runs it.
func cccGoCmd(args ...string) (*exec.Cmd, error) {
	tool, err := cccGo()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(tool, args...)
	cmd.Dir = cccSuite.mod
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "GOWORK") && !strings.EqualFold(k, "GOFLAGS") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, "GOWORK=off", "GOFLAGS=")
	return cmd, nil
}

// cccStub builds service:stub-children once per run.
func cccStub() (string, error) {
	cccSuite.stubOnce.Do(func() {
		exe := filepath.Join(cccSuite.t.TempDir(), "stubchildren")
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		cmd, err := cccGoCmd("build", "-tags", "e2e", "-o", exe, cccStubPkg)
		if err != nil {
			cccSuite.stubErr = err
			return
		}
		fmt.Printf("    $ go build -tags e2e -o %s %s\n", exe, cccStubPkg)
		if out, err := cmd.CombinedOutput(); err != nil {
			cccSuite.stubErr = fmt.Errorf("fail (preflight: stub-children): go build %s: %v\n%s", cccStubPkg, err, out)
			return
		}
		cccSuite.stub = exe
	})
	return cccSuite.stub, cccSuite.stubErr
}

// cccEnv is the in-process host: a cordis root with the scope, tools and
// prompt services, an agent registry whose driver runs the scripted model on
// cccRoute, a session service over an in-memory store and the subagent
// manager with an interaction registry and a workspace-write resolver.
type cccEnv struct {
	root   *cordis.Context
	reg    agent.Registry
	sess   session.Service
	rt     subagent.Runtime
	humans human.Registry
}

func (s *cccState) newEnv(turns ...fakemodel.Turn) (e *cccEnv, err error) {
	err = cccTry("the subagent manager's host", func() {
		t := cccSuite.t
		root := cordis.New()
		root.Loggers().ClearExporters()
		root.Loggers().AddExporter(&cordis.MemoryExporter{})
		s.defers = append(s.defers, root.Dispose)
		for _, c := range []*cordis.Component{scope.Component, core.Component} {
			cccMust(0, cccMust(root.Use(c, cordis.None{})).Wait())
		}
		cccMust(0, cccMust(root.Use(prompt.Component, prompt.Defaults())).Wait())
		var tsvc tools.Service
		var ps *prompt.Service
		cccMust(0, cccMust(root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
			if tsvc, err = tools.Key.Get(c); err != nil {
				return err
			}
			ps, err = prompt.Key.Get(c)
			return err
		})).Wait())
		models := llm.New(llm.WithInterception(root))
		fakemodel.Register(t, models, cccRoute, fakemodel.NewTransport(t, turns...))
		e = &cccEnv{root: root, reg: agent.NewRegistry(root), humans: human.New()}
		e.sess = session.NewService(root, memstore.New(), session.Config{})
		f := cccMust(driver.NewFactory(driver.FactoryOptions{Context: root, Scopes: scope.NewTable(root), Models: models,
			Tools: tsvc, Prompt: ps, Sessions: e.sess}))
		cccMust(e.reg.SetFactory(root, f))
		e.rt = subagent.New(e.reg, subagent.WithInteractions(e.humans),
			subagent.WithSandbox(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}),
			subagent.WithSessions(e.sess), subagent.WithConfig(subagent.Config{}))
	})
	return e, err
}

// component is a loaded fiber standing for the component that delegates.
func (e *cccEnv) component() *cordis.Context {
	var c *cordis.Context
	cccMust(0, cccMust(e.root.Apply("C", func(ctx *cordis.Context) error { c = ctx; return nil })).Wait())
	return c
}

// events is the stored log of id.
func (e *cccEnv) events(id session.ID) (evs []event.Event, err error) {
	r, done, err := e.sess.OpenRead(bgCCC, id)
	if err != nil {
		return nil, err
	}
	defer done()
	return r.Read(bgCCC, 0, 0)
}

// records decodes every event of typ in id's log.
func (e *cccEnv) records(id session.ID, typ string) ([]map[string]any, error) {
	evs, err := e.events(id)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, ev := range evs {
		if ev.Type() == typ {
			var m map[string]any
			if err := json.Unmarshal([]byte(ev.Raw()), &m); err != nil {
				return nil, fmt.Errorf("%s in %s's log: %v", typ, id, err)
			}
			out = append(out, m)
		}
	}
	return out, nil
}

func cccFold[S any](e *cccEnv, id session.ID, d views.Definition[S]) (S, error) {
	var zero S
	r, done, err := e.sess.OpenRead(bgCCC, id)
	if err != nil {
		return zero, err
	}
	defer done()
	evs, err := r.Read(bgCCC, 0, int(r.Len()))
	if err != nil {
		return zero, err
	}
	return views.FoldFrom(d, d.Init(r.Header()), evs), nil
}

func (e *cccEnv) ledger(id session.ID) (subagent.Ledger, error) {
	r, done, err := e.sess.OpenRead(bgCCC, id)
	if err != nil {
		return subagent.Ledger{}, err
	}
	defer done()
	return subagent.ReadLedger(bgCCC, r)
}

// cccPerson answers each approval it is shown with outcome, as the person on
// the root's channel does.
type cccPerson struct {
	reg     human.Registry
	outcome human.Outcome
	seen    chan human.Item
}

func (p *cccPerson) Deliver(_ context.Context, it human.Item) error {
	p.seen <- it
	go func() {
		_ = p.reg.Answer(bgCCC, human.Actor{Channel: "ui", Name: "person"}, it.ID, human.Answer{Outcome: p.outcome})
	}()
	return nil
}

func (p *cccPerson) Withdraw(human.ID, human.Reason) {}

// cccSeam is the host's sandbox seam: it records each start it is asked to
// plan and plans it as the test binary's trusted launch.
type cccSeam struct {
	mu   sync.Mutex
	argv [][]string
}

func (s *cccSeam) Describe(context.Context) []sandbox.Status { return nil }
func (s *cccSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *cccSeam) Prepare(_ context.Context, _ sandbox.Policy, argv []string) (sandbox.Launch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.argv = append(s.argv, argv)
	return subprocesstest.Launch, nil
}

func (s *cccSeam) planned() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.argv) }

// cccFullStage is a test sandbox seam's stage that confirms its start fully
// confined, as a host seam would.
type cccFullStage struct{}

func (cccFullStage) Wrap(argv []string, _ []uintptr, _ sandbox.Pass) (sandbox.Wrapped, error) {
	return sandbox.Wrapped{Argv: argv}, nil
}
func (cccFullStage) Confirm(context.Context) (sandbox.Confinement, error) {
	return sandbox.Confinement{State: sandbox.StateFull, Backend: sandbox.BackendBwrap}, nil
}
func (cccFullStage) Release(context.Context) error { return nil }

// cccState is one scenario's state.
type cccState struct {
	w      *m5World
	stub   string
	marks  string
	defers []func()
	cwd    string

	env   *cccEnv
	lead  agent.Ref
	owner *cordis.Context
	spec  subagent.Spec
	act   subagent.Activation
	res   subagent.Result

	codex       codexstandin.Script
	usageBefore vocab.Usage
	person      *cccPerson
	claudeDir   string

	// The layer scenario.
	sdkHome   string
	parent    string
	layerOut  []string
	seam      *cccSeam
	layerEnv  *cccEnv
	acpBefore int
	layerRuns []subagent.Run

	// The confinement scenario: each child's subagent/settled record.
	confined map[string]map[string]any
}

func (s *cccState) dispose() {
	for i := len(s.defers) - 1; i >= 0; i-- {
		s.defers[i]()
	}
	s.defers = nil
	if s.cwd != "" {
		_ = os.Chdir(s.cwd)
	}
}

func (s *cccState) stubBuilt() error {
	exe, err := cccStub()
	if err != nil {
		return err
	}
	s.stub, s.marks = exe, cccSuite.t.TempDir()
	return nil
}

func (s *cccState) rootAgent(id string, turns ...fakemodel.Turn) error {
	e, err := s.newEnv(turns...)
	if err != nil {
		return err
	}
	s.env = e
	return cccTry("the root agent", func() {
		h := cccMust(e.reg.Create(e.root, agent.CreateOptions{Session: session.ID(id), Model: agent.ModelSelection{Route: cccRoute}}))
		s.lead = h.Agent().Ref()
		s.owner = e.component()
	})
}

func (s *cccState) rootAgentPlain(id string) error { return s.rootAgent(id) }
func (s *cccState) rootAgentModel(id, answer string) error {
	return s.rootAgent(id, fakemodel.Reply(answer))
}

// childSpec is a task for the child cccChild run by r, created by lead.
func (s *cccState) childSpec(id string, r subagent.Runner) subagent.Spec {
	return subagent.Spec{Session: session.ID(id), Prompt: "do the delegated task", Creator: s.lead, Runner: r}
}

// codexRunner is the codex provider in mode over the stand-in playing sc,
// each start planned as launch; it returns sc with its record file set.
func (s *cccState) codexRunner(sc codexstandin.Script, mode codex.Mode, launch sandbox.Launch) (*codex.Runner, codexstandin.Script, error) {
	sc.Record = filepath.Join(cccSuite.t.TempDir(), "codex.json")
	raw, err := json.Marshal(sc)
	if err != nil {
		return nil, sc, err
	}
	r, err := codex.New(codex.Options{
		Config: codex.Config{Command: s.stub, Env: []string{codexstandin.Env + "=" + string(raw), cccMarkEnv + "=" + s.marks}, Mode: mode},
		Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
			return launch, nil
		},
	})
	return r, sc, err
}

func (s *cccState) settle(a subagent.Activation) (subagent.Result, error) {
	ctx, cancel := context.WithTimeout(bgCCC, cccBound)
	defer cancel()
	r, err := a.Result(ctx)
	if err != nil {
		return r, fmt.Errorf("the run did not settle within %s: %v", cccBound, err)
	}
	return r, nil
}

// run starts spec and waits for its settlement.
func (s *cccState) run(spec subagent.Spec) error {
	s.spec = spec
	act, err := s.env.rt.Start(s.owner, spec)
	if err != nil {
		return fmt.Errorf("the start of %s: %w", spec.Session, err)
	}
	s.act = act
	s.res, err = s.settle(act)
	return err
}

// Codex usage.

func (s *cccState) codexUsage(answer string, in, out int) error {
	s.codex = codexstandin.Script{Answer: answer, Usage: &codexstandin.Usage{Input: in, Output: out}}
	return nil
}

func (s *cccState) leadTotal(want int) error {
	l, err := s.env.ledger(s.lead.Session)
	if err != nil {
		return err
	}
	s.usageBefore = l.Usage()
	if s.usageBefore.Total != want {
		return fmt.Errorf("lead's token total is %d (%+v), want %d", s.usageBefore.Total, s.usageBefore, want)
	}
	return nil
}

func (s *cccState) delegateCodex() error { return s.delegateCodexIn("") }

func (s *cccState) delegateCodexIn(mode string) error {
	r, sc, err := s.codexRunner(s.codex, codex.Mode(mode), subprocesstest.Launch)
	if err != nil {
		return err
	}
	s.codex = sc
	return s.run(s.childSpec(cccChild, r))
}

func (s *cccState) settledWith(stop, answer, provider string) error {
	if string(s.res.Stop) != stop || s.res.Output != answer {
		return fmt.Errorf("the run settled %+v, want %s with %q", s.res, stop, answer)
	}
	started, err := s.env.records(s.lead.Session, subagent.StartedType.Name())
	if err != nil {
		return err
	}
	if len(started) != 1 || started[0]["provider"] != provider || started[0]["child"] != cccChild {
		return fmt.Errorf("lead's subagent/started records %v, want one of child %s under provider %s", started, cccChild, provider)
	}
	return nil
}

func (s *cccState) settledUsage(in, out, total int) error {
	recs, err := s.env.records(s.lead.Session, subagent.SettledType.Name())
	if err != nil {
		return err
	}
	if len(recs) != 1 {
		return fmt.Errorf("lead's log holds %d subagent/settled records, want 1: %v", len(recs), recs)
	}
	raw, _ := json.Marshal(recs[0])
	var st subagent.Settled
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	want := vocab.Usage{Input: in, Output: out, Total: total}
	if st.Usage == nil || *st.Usage != want {
		return fmt.Errorf("subagent/settled %s carries usage %+v, want %+v", raw, st.Usage, want)
	}
	if s.res.Usage == nil || *s.res.Usage != want {
		return fmt.Errorf("the run's result carries usage %+v, want %+v", s.res.Usage, want)
	}
	return nil
}

func (s *cccState) totalRises(by int) error {
	l, err := s.env.ledger(s.lead.Session)
	if err != nil {
		return err
	}
	if s.codex.Usage == nil {
		return fmt.Errorf("the Codex stand-in was not scripted to emit usage")
	}
	wantIn, wantOut := s.usageBefore.Input+s.codex.Usage.Input, s.usageBefore.Output+s.codex.Usage.Output
	if got := l.Usage(); got.Total != s.usageBefore.Total+by || got.Input != wantIn || got.Output != wantOut {
		return fmt.Errorf("lead's ledger usage rose from %+v to %+v, want +%d (%d in, %d out)", s.usageBefore, got, by, wantIn, wantOut)
	}
	// The parent's own totals, with no model call of its own: the token
	// meter's billed usage and the statistics strip count the settlement once.
	u, err := cccFold(s.env, s.lead.Session, meter.UsageView())
	if err != nil {
		return err
	}
	if meter.Total(u.Billed) != s.usageBefore.Total+by || u.Delegated.Total != by || u.Attempts != 0 {
		return fmt.Errorf("lead's token meter %+v, want %d delegated", u, by)
	}
	st, err := cccFold(s.env, s.lead.Session, views.StatsView())
	if err != nil {
		return err
	}
	if st.Usage.Total != s.usageBefore.Total+by || st.Delegated == nil || st.Delegated.Total != by {
		return fmt.Errorf("lead's statistics %+v (delegated %+v), want %d", st.Usage, st.Delegated, by)
	}
	return nil
}

func (s *cccState) unsavedThread(policy string) error {
	rec := codexstandin.Read(cccSuite.t, s.codex)
	if want := []string{"initialize", "initialized", "thread/start", "turn/start"}; !slices.Equal(rec.Methods, want) {
		return fmt.Errorf("the stand-in saw the methods %q, want %q", rec.Methods, want)
	}
	ts := string(rec.ThreadStart)
	if !strings.Contains(ts, `"ephemeral":true`) || !strings.Contains(ts, `"approvalPolicy":"`+policy+`"`) {
		return fmt.Errorf("thread/start %s is not one unsaved thread of approval policy %s", ts, policy)
	}
	if rec.Prompt != s.spec.Prompt {
		return fmt.Errorf("the stand-in's prompt is %q, want the task %q", rec.Prompt, s.spec.Prompt)
	}
	return nil
}

// Claude Code cancel.

func (s *cccState) claudeSleeping(fixture string) error {
	path := filepath.Join(cccSuite.mod, "internal", "llm", "provider", "claudecode", "testdata", fixture)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("the recorded fixture: %v", err)
	}
	s.claudeDir = cccSuite.t.TempDir()
	r, err := claudecode.New(claudecode.Options{
		Config: claudecode.Config{Command: s.stub, Env: []string{standin.RoleEnv + "=" + standin.Role, standin.RecordEnv + "=" + s.claudeDir,
			standin.FixtureEnv + "=" + path, standin.ModeEnv + "=sleep", cccMarkEnv + "=" + s.marks}},
		Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
			return subprocesstest.Launch, nil
		},
	})
	if err != nil {
		return err
	}
	s.spec = s.childSpec(cccChild, r)
	return nil
}

func (s *cccState) delegateClaude() error {
	act, err := s.env.rt.Start(s.owner, s.spec)
	if err != nil {
		return fmt.Errorf("the start: %w", err)
	}
	s.act = act
	return nil
}

func (s *cccState) claudeReportsSleeping() error {
	ctx, cancel := context.WithTimeout(bgCCC, cccBound)
	defer cancel()
	var pid int
	if err := procwait.Poll(ctx, func() bool {
		b, err := os.ReadFile(filepath.Join(s.claudeDir, "sleeping"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil && pid > 0
	}); err != nil {
		return fmt.Errorf("claudestandin never reported sleeping mid-answer: %v", err)
	}
	return nil
}

func (s *cccState) parentCancels() error {
	if err := s.env.rt.Interrupt(s.lead, cccChild); err != nil {
		return err
	}
	var err error
	s.res, err = s.settle(s.act)
	return err
}

func (s *cccState) settledAborted(stop, diag, cleanup string) error {
	if string(s.res.Stop) != stop || s.res.Diagnostic != diag || s.res.Output != "" || string(s.res.Cleanup) != cleanup {
		return fmt.Errorf("the run settled %+v, want %s %q with no output and cleanup %s", s.res, stop, diag, cleanup)
	}
	return nil
}

// marked is the pids of every start of role marked by service:stub-children.
func (s *cccState) marked(dir, role string) ([]int, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, e := range ents {
		if v, ok := strings.CutPrefix(e.Name(), role+"-"); ok {
			if p, err := strconv.Atoi(v); err == nil {
				pids = append(pids, p)
			}
		}
	}
	return pids, nil
}

func (s *cccState) noneSurvive(secs int) error {
	pids, err := s.marked(s.marks, "claude")
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(s.claudeDir, "sleeping"))
	if err != nil {
		return err
	}
	sleeper, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if !slices.Contains(pids, sleeper) {
		return fmt.Errorf("the sleeping stand-in %d is not among the marked starts %v", sleeper, pids)
	}
	ctx, cancel := context.WithTimeout(bgCCC, time.Duration(secs)*time.Second)
	defer cancel()
	var left []int
	if err := procwait.Poll(ctx, func() bool {
		left = left[:0]
		for _, p := range pids {
			if !subprocesstest.Exited(p) {
				left = append(left, p)
			}
		}
		return len(left) == 0
	}); err != nil {
		return fmt.Errorf("processes %v of the stand-in's starts %v survive: %v", left, pids, err)
	}
	fmt.Printf("    every start of the stand-in %v has exited\n", pids)
	return nil
}

// Codex approval.

func (s *cccState) personAnswers(channel, outcome string) error {
	var o human.Outcome
	switch outcome {
	case "denied":
		o = human.OutcomeDenied
	case "allowed-once":
		o = human.OutcomeAllowedOnce
	default:
		return fmt.Errorf("unknown outcome %q", outcome)
	}
	s.person = &cccPerson{reg: s.env.humans, outcome: o, seen: make(chan human.Item, 8)}
	return cccTry("the person's channel", func() {
		cccMust(s.env.humans.RegisterAnswerer(s.env.root, human.Channel(channel), s.person))
		cccMust(s.env.humans.Bind(s.env.root, s.lead, human.Binding{Channel: human.Channel(channel)}))
	})
}

func (s *cccState) codexAsks(command, answer string) error {
	s.codex = codexstandin.Script{Answer: answer, Command: command}
	return nil
}

func (s *cccState) askedOnce(display, origin string) error {
	if n := len(s.person.seen); n != 1 {
		return fmt.Errorf("the person was asked %d times, want 1", n)
	}
	it := <-s.person.seen
	p, _ := it.Payload.(approval.Prompt)
	if it.Kind != human.KindApproval || it.Session != cccChild || p.Display != display || p.Origin != origin {
		return fmt.Errorf("the person was asked %+v (prompt %+v), want an approval of %q from %s for %s", it, p, display, origin, cccChild)
	}
	return nil
}

func (s *cccState) decisionNoRun(decision string) error {
	rec := codexstandin.Read(cccSuite.t, s.codex)
	if rec.Decision != decision || len(rec.Ran) != 0 {
		return fmt.Errorf("the stand-in got the decision %q and ran %q, want %q and nothing run", rec.Decision, rec.Ran, decision)
	}
	return nil
}

func (s *cccState) settledDeclined(stop, answer string) error {
	if want := answer + "\n\n" + codex.DeniedLine; string(s.res.Stop) != stop || s.res.Output != want {
		return fmt.Errorf("the run settled %+v, want %s with %q", s.res, stop, want)
	}
	return nil
}

// ACP and dsh-sdk children from a layer.

func (s *cccState) sdkHomeRoutes(answer string) error {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: text\ndata: {\"text\":%q}\n\n", answer)
		fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}))
	s.defers = append(s.defers, srv.Close)
	return cccTry("the sdk home", func() {
		h := temphome.New(cccSuite.t)
		s.sdkHome = h.Root()
		temphome.Layer(cccSuite.t, s.sdkHome, profile.SDK,
			"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: "+strconv.Quote(srv.URL)+"\n")
	})
}

func (s *cccState) userLayer(acpAnswer, acpTarget, sdkTarget string) error {
	if s.w.bin == "" {
		return errors.New("dsh is not built")
	}
	s.parent = cccSuite.t.TempDir()
	stub := stubacp.Env + "=" + string(cccMust(json.Marshal(stubacp.Script{Replies: []string{acpAnswer}})))
	return cccTry("the user layer", func() {
		temphome.UserLayer(cccSuite.t, s.parent, "- insert:\n"+
			"    - id: manager\n      name: "+subagent.Name+"\n      config: {maxDepth: 2}\n"+
			"    - id: acp\n      name: "+acp.ComponentName+"\n      config:\n        command: "+strconv.Quote(s.stub)+
			"\n        env: ["+strconv.Quote(stub)+", "+strconv.Quote(cccMarkEnv+"="+s.marks)+"]\n"+
			"    - id: sdk\n      name: "+sdkchild.ComponentName+"\n      config:\n        binary: "+strconv.Quote(s.w.bin)+
			"\n        home: "+strconv.Quote(s.sdkHome)+"\n        stopGrace: 5000000000\n"+
			"    - id: "+acpTarget+"\n      name: "+subagenttools.TargetName+"\n      config: {instance: "+acpTarget+", runner: acp}\n"+
			"    - id: "+sdkTarget+"\n      name: "+subagenttools.TargetName+"\n      config: {instance: "+sdkTarget+", runner: dsh-sdk, routes: [fake]}\n")
	})
}

// boot loads the parent's layer as boot does (profile.Stack under --safe or
// not, the loader over the binary's catalogue) on a fresh host whose lead's
// model calls both targets, then runs lead to its end.
func (s *cccState) boot(safe bool) error {
	before, err := s.marked(s.marks, "acp")
	if err != nil {
		return err
	}
	s.acpBefore = len(before)

	acpCall := `{"description":"acp","prompt":"go","wait":true}`
	sdkCall := `{"description":"sdk","prompt":"go","provider":"fake","wait":true}`
	e, err := s.newEnv(fakemodel.Calls(fakemodel.Tool("c1", "subagent_acpkid", acpCall)),
		fakemodel.Calls(fakemodel.Tool("c2", "subagent_sdkkid", sdkCall)), fakemodel.Reply("done"))
	if err != nil {
		return err
	}
	s.layerEnv, s.seam = e, &cccSeam{}
	routes, err := llm.NewCatalogue("fake", llm.Entry{ID: "fake", Route: "fake", Model: fakemodel.ModelName,
		Wire: llm.WireOpenAIChat, DisplayName: "fake", ContextWindow: 1000})
	if err != nil {
		return err
	}
	// A target starts its child in the caller's directory: a scratch one.
	if s.cwd == "" {
		if s.cwd, err = os.Getwd(); err != nil {
			return err
		}
	}
	if err := os.Chdir(cccSuite.t.TempDir()); err != nil {
		return err
	}
	if err := cccTry("the layer's boot", func() {
		cccMust(launch.DataKey.Provide(e.root, launch.Data{Safe: safe}))
		cccMust(sandbox.ServiceKey.Provide(e.root, sandbox.Service(s.seam)))
		cccMust(llm.CatalogueKey.Provide(e.root, routes))
		cccMust(agent.Agents.Provide(e.root, e.reg))
		cccMust(session.Key.Provide(e.root, e.sess))
		cccMust(human.Key.Provide(e.root, e.humans))
		cccMust(sandbox.ResolverKey.Provide(e.root, sandbox.Resolver(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite})))
	}); err != nil {
		return err
	}
	layers, issues, err := profile.Stack(profile.Definition{Name: "m5-children"}, profile.Sources{Home: s.parent, Safe: safe})
	if err != nil || len(issues) > 0 {
		return fmt.Errorf("the layer did not stack: %v %v", err, issues)
	}
	// The test's tree is not a boot root: the stacked layers load as values
	// in a nested loader.
	for i := range layers {
		layers[i].Path, layers[i].Writable = "", false
	}
	cat, err := builtin.Catalog()
	if err != nil {
		return err
	}
	host, err := loader.New(e.root, loader.Options{Resolver: cat}, layers...)
	if err != nil {
		return fmt.Errorf("the loader: %v", err)
	}
	host.WaitAll()
	var ids []string
	for _, entry := range host.Entries() {
		if !host.Active(entry) {
			var cause error
			if f := host.Fiber(entry); f != nil {
				cause = f.Err()
			}
			return fmt.Errorf("entry %s did not load: %v", entry.ID(), cause)
		}
		ids = append(ids, entry.ID())
	}
	if want := []string{"manager", "acp", "sdk", "acpkid", "sdkkid"}; !slices.Equal(ids, want) {
		return fmt.Errorf("the layer loaded %v, want %v", ids, want)
	}
	var rt subagent.Runtime
	var owner *cordis.Context
	if err := cccTry("the manager", func() {
		cccMust(0, cccMust(e.root.Inject([]string{subagent.Key.Name()}, func(ctx *cordis.Context) (err error) {
			owner = ctx
			rt, err = subagent.Key.Get(ctx)
			return err
		})).Wait())
	}); err != nil {
		return err
	}
	act, err := rt.Start(owner, subagent.Spec{Session: "lead", Prompt: "do it", Model: &agent.ModelSelection{Route: cccRoute}})
	if err != nil {
		return fmt.Errorf("lead's start: %w", err)
	}
	res, err := s.settle(act)
	if err != nil {
		return err
	}
	evs, err := e.events("lead")
	if err != nil {
		return err
	}
	s.layerOut = nil
	for _, ev := range evs {
		if ev.Type() == event.ToolResult.Name() {
			s.layerOut = append(s.layerOut, ev.Raw())
		}
	}
	if res.Stop != subagent.StopCompleted || res.Output != "done" || len(s.layerOut) != 2 {
		return fmt.Errorf("lead settled %+v with the tool results %v", res, s.layerOut)
	}
	l, err := e.ledger("lead")
	if err != nil {
		return err
	}
	s.layerRuns = l.Runs
	return nil
}

func (s *cccState) bootUnsafe() error { return s.boot(false) }
func (s *cccState) bootSafe() error   { return s.boot(true) }

func (s *cccState) bothCompleted(stop, p1, p2 string) error {
	started, err := s.layerEnv.records("lead", subagent.StartedType.Name())
	if err != nil {
		return err
	}
	if len(started) != 2 || started[0]["provider"] != p1 || started[1]["provider"] != p2 {
		return fmt.Errorf("lead's subagent/started records %v, want providers %s then %s", started, p1, p2)
	}
	if len(s.layerRuns) != 2 {
		return fmt.Errorf("lead's ledger %+v, want 2 runs", s.layerRuns)
	}
	for i, r := range s.layerRuns {
		if string(r.Stop) != stop || r.Provider != []string{p1, p2}[i] {
			return fmt.Errorf("run %d settled %+v, want %s under %s", i+1, r, stop, []string{p1, p2}[i])
		}
	}
	return nil
}

func (s *cccState) targetsAnswer(a1, a2 string) error {
	for i, want := range []string{a1, a2} {
		if r := s.layerOut[i]; !strings.Contains(r, `\"kind\":\"settled\"`) || !strings.Contains(r, want) {
			return fmt.Errorf("target %d answered %s, want its child's result %q", i+1, r, want)
		}
	}
	pids, err := s.marked(s.marks, "acp")
	if err != nil || len(pids) <= s.acpBefore {
		return fmt.Errorf("stubacp never ran (marks %v, %v)", pids, err)
	}
	return nil
}

func (s *cccState) seamPlanned(n int) error {
	if got := s.seam.planned(); got != n {
		return fmt.Errorf("the seam planned %d starts (%q), want %d", got, s.seam.argv, n)
	}
	return nil
}

func (s *cccState) bothRefused(code string) error {
	for i, r := range s.layerOut {
		if !strings.Contains(r, code) {
			return fmt.Errorf("under --safe target %d answered %s, want %s", i+1, r, code)
		}
	}
	if code != string(subagent.CodeUnavailable) {
		return fmt.Errorf("the feature names %s, subagent's code is %s", code, subagent.CodeUnavailable)
	}
	return nil
}

func (s *cccState) noChildStarted() error {
	if err := s.seamPlanned(0); err != nil {
		return err
	}
	started, err := s.layerEnv.records("lead", subagent.StartedType.Name())
	if err != nil {
		return err
	}
	if len(started) != 0 || len(s.layerRuns) != 0 {
		return fmt.Errorf("under --safe lead's log holds subagent/started %v and runs %+v", started, s.layerRuns)
	}
	if pids, err := s.marked(s.marks, "acp"); err != nil || len(pids) != s.acpBefore {
		return fmt.Errorf("under --safe stubacp started (marks %v, %d before; %v)", pids, s.acpBefore, err)
	}
	return nil
}

// Confinement.

func (s *cccState) threeRuns() error {
	full := sandbox.Staged(sandboxtest.Policy(sandbox.DangerFullAccess), cccFullStage{}, "test seam: confirmed full")
	for _, tc := range []struct {
		child  string
		launch *sandbox.Launch
	}{{"unconfined", &subprocesstest.Launch}, {"full", &full}, {"local", nil}} {
		spec := subagent.Spec{Session: session.ID(tc.child), Prompt: "do it", Creator: s.lead, Model: &agent.ModelSelection{Route: cccRoute}}
		if tc.launch != nil {
			r, _, err := s.codexRunner(codexstandin.Script{Answer: "done"}, "", *tc.launch)
			if err != nil {
				return err
			}
			spec.Model, spec.Runner = nil, r
		}
		if err := s.run(spec); err != nil {
			return err
		}
		if s.res.Stop != subagent.StopCompleted || s.res.Output != "done" {
			return fmt.Errorf("the %s run settled %+v", tc.child, s.res)
		}
	}
	recs, err := s.env.records(s.lead.Session, subagent.SettledType.Name())
	if err != nil {
		return err
	}
	s.confined = map[string]map[string]any{}
	for _, r := range recs {
		c, _ := r["child"].(string)
		s.confined[c] = r
	}
	if len(recs) != 3 || len(s.confined) != 3 {
		return fmt.Errorf("lead's subagent/settled records %v, want one per run", recs)
	}
	return nil
}

func (s *cccState) confinedIs(child, want string) error {
	r := s.confined[child]
	if got, ok := r["confined"]; !ok || got != want {
		return fmt.Errorf("the %s run's subagent/settled %v holds confined %v, want %q", child, r, got, want)
	}
	return nil
}

func (s *cccState) unconfinedByProduct(want string) error { return s.confinedIs("unconfined", want) }
func (s *cccState) seamFull(want string) error            { return s.confinedIs("full", want) }

func (s *cccState) localNoConfined() error {
	if r := s.confined["local"]; r == nil {
		return errors.New("the local run has no subagent/settled record")
	} else if _, ok := r["confined"]; ok {
		return fmt.Errorf("the local run's subagent/settled %v has a confined field", r)
	}
	return nil
}

func (s *cccState) alleventsPasses(command string) error {
	pkg := "./internal/session/store/allevents"
	if !strings.HasSuffix(command, " "+pkg) {
		return fmt.Errorf("the feature's command %q is not the allevents package run", command)
	}
	cmd, err := cccGoCmd("test", "-count=1", pkg)
	if err != nil {
		return err
	}
	fmt.Printf("    $ %s\n", command)
	out, err := cmd.CombinedOutput()
	fmt.Printf("    | %s\n", strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "\n    | "))
	if err != nil || !strings.Contains(string(out), "ok") {
		return fmt.Errorf("%s: %v\n%s", command, err, out)
	}
	return nil
}

func (s *cccState) notesLine(prefix string) error {
	dir := filepath.Join(cccSuite.mod, "internal", "session", "store", "allevents", "testdata")
	hashOf := func(file, lead string) ([]string, error) {
		f, err := os.Open(filepath.Join(dir, file))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		var hashes []string
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if rest, ok := strings.CutPrefix(sc.Text(), lead); ok {
				hashes = append(hashes, strings.Fields(rest)[0])
			}
		}
		return hashes, sc.Err()
	}
	notes, err := hashOf("persisted.notes", prefix+" ")
	if err != nil {
		return err
	}
	golden, err := hashOf("persisted.golden", "subagent/settled 1 ")
	if err != nil {
		return err
	}
	if len(notes) != 1 || len(golden) != 1 || notes[0] != golden[0] || !strings.HasPrefix(notes[0], "sha256:") {
		return fmt.Errorf("persisted.notes holds %q lines with hashes %v, persisted.golden's subagent/settled hashes %v; want one line, equal", prefix, notes, golden)
	}
	return nil
}

// Step trace.

var cccKW map[string][]string

func cccKeywords() (map[string][]string, error) {
	f, err := os.Open(filepath.Join(cccSuite.mod, "test", "e2e", "harness-DSH-M5", cccFeature))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string][]string{}
	cur := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, sc.Err()
}

type cccTraced struct {
	id, text string
	done     bool
}

// cccTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type cccTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []cccTraced
	start   time.Time
	failed  bool
}

func (tr *cccTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = cccTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(cccKW[tr.name]) {
			kw = cccKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, cccTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := strconv.FormatFloat(time.Since(tr.start).Seconds(), 'f', 3, 64) + "s"
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%s)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%s)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := cccKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_claude_code_and_codex_children(ctx *godog.ScenarioContext) {
	s := &cccState{}
	rs := &cccRS{}
	(&cccTrace{}).register(ctx)
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = cccState{w: newM5World(cccSuite.t)}
		*rs = cccRS{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		rs.dispose()
		return c, err
	})
	cccRepoSteps(ctx, rs)
	// The scenario's own world builds dsh (dshbin caches it per tag set).
	ctx.Step(`^the dsh binary is built with tags "([^"]*)"$`, func(tags string) error { return s.w.buildDsh(m5Tags(tags)...) })

	ctx.Step(`^the stub-children program is built into a temporary directory$`, s.stubBuilt)
	ctx.Step(`^a root agent "([^"]*)" under the real subagent manager on an in-memory session store$`, s.rootAgentPlain)
	ctx.Step(`^a root agent "([^"]*)" under the real subagent manager on an in-memory session store, its fake model answering "([^"]*)"$`, s.rootAgentModel)

	ctx.Step(`^the Codex stand-in scripted to answer "([^"]*)" and emit usage (\d+) in, (\d+) out$`, s.codexUsage)
	ctx.Step(`^lead's token total is (\d+)$`, s.leadTotal)
	ctx.Step(`^lead delegates a task to the Codex stand-in and the delegated task finishes$`, s.delegateCodex)
	ctx.Step(`^the run settles "([^"]*)" with the answer "([^"]*)" under provider "([^"]*)"$`, s.settledWith)
	ctx.Step(`^lead's subagent/settled record carries usage (\d+) in, (\d+) out and (\d+) total$`, s.settledUsage)
	ctx.Step(`^lead's token total rises by (\d+)$`, s.totalRises)
	ctx.Step(`^the stand-in ran one unsaved thread of approval policy "([^"]*)" whose prompt is the task$`, s.unsavedThread)

	ctx.Step(`^claudestandin replaying "([^"]*)" and then sleeping mid-answer$`, s.claudeSleeping)
	ctx.Step(`^lead delegates a task to claudestandin$`, s.delegateClaude)
	ctx.Step(`^claudestandin reports it is sleeping mid-answer$`, s.claudeReportsSleeping)
	ctx.Step(`^the parent cancels the run$`, s.parentCancels)
	ctx.Step(`^the run settles "([^"]*)" with the diagnostic "([^"]*)", no output and cleanup "([^"]*)"$`, s.settledAborted)
	ctx.Step(`^procwait sees no process of the stand-in survive within (\d+) seconds$`, s.noneSurvive)

	ctx.Step(`^lead's person answers each approval on channel "([^"]*)" with "([^"]*)"$`, s.personAnswers)
	ctx.Step(`^the Codex stand-in scripted to ask to run "([^"]*)" and then answer "([^"]*)"$`, s.codexAsks)
	ctx.Step(`^lead delegates a task to the Codex stand-in in mode "([^"]*)"$`, s.delegateCodexIn)
	ctx.Step(`^the person is asked once, for the child's session, to approve "([^"]*)" from origin "([^"]*)"$`, s.askedOnce)
	ctx.Step(`^the stand-in receives the decision "([^"]*)" and records no command run$`, s.decisionNoRun)
	ctx.Step(`^the run settles "([^"]*)" with the answer "([^"]*)" and Codex's declined-request line$`, s.settledDeclined)

	ctx.Step(`^a temporary dsh home whose sdk profile routes the fake model to a loopback server answering "([^"]*)"$`, s.sdkHomeRoutes)
	ctx.Step(`^a user layer that mounts subagent\.acp over stubacp answering "([^"]*)" and subagent\.sdk-child over that dsh behind the tool\.subagent targets "([^"]*)" and "([^"]*)"$`, s.userLayer)
	ctx.Step(`^the layer is booted without --safe and lead's model sends one task to each target$`, s.bootUnsafe)
	ctx.Step(`^the same layer is booted with --safe and lead's model sends one task to each target$`, s.bootSafe)
	ctx.Step(`^both runs settle "([^"]*)" with subagent/started naming providers "([^"]*)" and "([^"]*)" in that order$`, s.bothCompleted)
	ctx.Step(`^the targets answer "([^"]*)" and "([^"]*)"$`, s.targetsAnswer)
	ctx.Step(`^the host's sandbox seam planned (\d+) child starts$`, s.seamPlanned)
	ctx.Step(`^both delegations are refused "([^"]*)"$`, s.bothRefused)
	ctx.Step(`^no child process was started: the seam planned none, lead's log has no subagent/started record and stubacp never ran$`, s.noChildStarted)

	ctx.Step(`^the Codex stand-in runs once under a plan the host confirms unconfined, once under a test sandbox seam whose stage confirms full, and a local child runs, each to its settlement$`, s.threeRuns)
	ctx.Step(`^the unconfined run's subagent/settled record holds confined "([^"]*)"$`, s.unconfinedByProduct)
	ctx.Step(`^the seam's run's subagent/settled record holds confined "([^"]*)"$`, s.seamFull)
	ctx.Step(`^the local run's subagent/settled record has no confined field$`, s.localNoConfined)
	ctx.Step(`^"([^"]*)" passes$`, s.alleventsPasses)
	ctx.Step(`^persisted\.notes holds exactly one "([^"]*)" line, whose hash is persisted\.golden's subagent/settled hash$`, s.notesLine)
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_claude_code_and_codex_children(t *testing.T) {
	cccSuite.t = t
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cccSuite.mod = mod
	if cccKW, err = cccKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_claude_code_and_codex_children",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_claude_code_and_codex_children,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{cccFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	// The crew-fix and fleet rows' package runs and the chain rows' merge
	// checks start now, beside the scenarios, for every row -run selects, so
	// a filtered run gives them the same head start as a full one.
	run := ""
	if f := flag.Lookup("test.run"); f != nil {
		run = f.Value.String()
	}
	if err := cccPrestart(run); err != nil {
		t.Fatal(err)
	}
	defer cccStopAll()
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.2 Claude Code and Codex children scenarios failed")
	}
}
