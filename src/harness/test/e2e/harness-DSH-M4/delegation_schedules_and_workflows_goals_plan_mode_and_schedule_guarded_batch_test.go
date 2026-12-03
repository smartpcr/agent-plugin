//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/rounds"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/sdkserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc/jsonrpctest"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// gpmOuterT is the suite's *testing.T; each scenario runs on an sllTB over it.
var gpmOuterT *testing.T

const gpmRoute vocab.RouteID = "r/gpm"

// gpmWakeCap is the wake cap dsdLayer gives jobs.schedule: the survivor must
// deliver within two of them of the deliverer's death.
const gpmWakeCap = time.Second

func gpmWithin(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

func gpmUse(root *cordis.Context, c *cordis.Component, cfg any) {
	sllMust(0, sllMust(root.Use(c, cfg)).Wait())
}

// ---------------------------------------------------------------------------
// Plan mode in the executor: a live agent on the real driver, the endpoint and
// jobs.plan-mode, over a sandbox resolver that is a fake and cannot clamp.
// ---------------------------------------------------------------------------

// gpmResolver is the fake sandbox resolver: it refuses every clamp, so a
// command in plan mode has no read-only sandbox to run under.
type gpmResolver struct {
	sandbox.Resolver
	clamps atomic.Int32
}

func (r *gpmResolver) Clamp(session.ID, sandbox.Mode) (func(), error) {
	r.clamps.Add(1)
	return nil, errors.New("the fake resolver has no confinement backend")
}

type gpmIn struct {
	Path    string `json:"path,omitempty"`
	Command string `json:"command,omitempty"`
}

type gpmOut struct {
	Text string `json:"text"`
}

// gpmLog is a tools.Log keeping the drafts in memory.
type gpmLog struct {
	mu     sync.Mutex
	drafts []event.Draft
}

func (l *gpmLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drafts = append(l.drafts, d)
	return event.Receipt{}, nil
}

func (l *gpmLog) Flush(context.Context) (event.Offset, error) { var o event.Offset; return o, nil }

type gpmPlanWorld struct {
	root     *cordis.Context
	reg      agent.Registry
	sess     session.Service
	tsvc     tools.Service
	tr       *fakemodel.Transport
	ctl      *plan.Controller
	resolver *gpmResolver
	wrote    atomic.Int32
	ran      atomic.Int32
	script   scriptwire.Reply
	parent   agent.Ref
	kid      agent.Ref
	results  map[string]string // tool/result payload by call id
	calls    []string          // endpoint call payloads
}

func gpmNewPlanWorld(tb *sllTB, enforcement string, turns ...fakemodel.Turn) *gpmPlanWorld {
	w := &gpmPlanWorld{resolver: &gpmResolver{}}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	tb.Cleanup(root.Dispose)
	w.root = root
	gpmUse(root, scope.Component, cordis.None{})
	gpmUse(root, core.Component, cordis.None{})
	gpmUse(root, prompt.Component, prompt.Defaults())
	gpmUse(root, endpoint.Component, endpoint.Config{})
	w.sess = session.NewService(root, memstore.New(), session.Config{})
	sllMust(views.Key.Provide(root, views.New()))
	sllMust(session.Key.Provide(root, w.sess))
	sllMust(sandbox.ResolverKey.Provide(root, sandbox.Resolver(w.resolver)))
	cfg := plan.DefaultConfig()
	cfg.Enforcement = enforcement
	cfg.AllowTools = []string{"host"}
	gpmUse(root, plan.Component, cfg)
	var ps *prompt.Service
	sllMust(0, sllMust(root.Inject([]string{tools.Key.Name(), prompt.Key.Name(), plan.Key.Name()}, func(c *cordis.Context) (err error) {
		if w.tsvc, err = tools.Key.Get(c); err != nil {
			return err
		}
		if ps, err = prompt.Key.Get(c); err != nil {
			return err
		}
		w.ctl, err = plan.Key.Get(c)
		return err
	})).Wait())
	sllMust(w.tsvc.RegisterSet(root, []*tools.Declaration{
		tools.Define(tools.Spec[gpmIn, gpmOut]{Name: "write_file", Description: "Writes a file.",
			Effects: []tools.Effect{tools.EffectFiles},
			Run: func(context.Context, gpmIn, tools.Run) (gpmOut, error) {
				w.wrote.Add(1)
				return gpmOut{Text: "wrote"}, nil
			}}),
		tools.Define(tools.Spec[gpmIn, gpmOut]{Name: "shell", Description: "Runs a command.",
			Effects: []tools.Effect{tools.EffectProcess},
			Run: func(context.Context, gpmIn, tools.Run) (gpmOut, error) {
				w.ran.Add(1)
				return gpmOut{Text: "ran"}, nil
			}}),
		tools.Define(tools.Spec[gpmIn, gpmOut]{Name: "host", Description: "Runs a script.", HostsScripts: tools.HostsCall,
			Run: w.host}),
	}))
	sllMust(w.tsvc.AllowScriptCalls(root, "host"))
	models := llm.New()
	w.tr = fakemodel.NewTransport(tb, turns...)
	fakemodel.Register(tb, models, gpmRoute, w.tr)
	w.reg = agent.NewRegistry(root)
	f := sllMust(driver.NewFactory(driver.FactoryOptions{Context: root, Scopes: scope.NewTable(root), Models: models,
		Tools: w.tsvc, Prompt: ps, Sessions: w.sess}))
	sllMust(w.reg.SetFactory(root, f))
	return w
}

// host is the script host's body: the script runs `dsh tool call write_file`,
// which reaches the endpoint with the call's token.
func (w *gpmPlanWorld) host(ctx context.Context, _ gpmIn, run tools.Run) (gpmOut, error) {
	env, err := run.ScriptEnv()
	if err != nil {
		return gpmOut{}, err
	}
	var addr, token string
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case tools.EnvEndpoint:
			addr = v
		case tools.EnvToken:
			token = v
		}
	}
	w.script, err = scriptwire.Send(ctx, addr, scriptwire.MethodCall,
		scriptwire.Request{Token: token, Name: "write_file", Args: json.RawMessage(`{"path":"plan.md"}`)})
	if err != nil {
		return gpmOut{}, err
	}
	return gpmOut{Text: "dsh tool call write_file: " + string(w.script.Outcome)}, nil
}

// gpmThreeCalls is the model's turn: write_file directly, a hosted script
// calling write_file, and a command that writes.
var gpmThreeCalls = []fakemodel.Turn{
	fakemodel.Calls(
		fakemodel.Tool("c-write", "write_file", `{"path":"plan.md"}`),
		fakemodel.Tool("c-host", "host", `{"command":"dsh tool call write_file --path plan.md"}`),
		fakemodel.Tool("c-shell", "shell", `{"command":"echo planned > plan.md"}`)),
	fakemodel.Reply("done"),
}

// turn creates the root agent in plan mode, sends it a prompt and reads the
// tool results and endpoint calls its log holds once the turn ends.
func (w *gpmPlanWorld) turn() error {
	ctx, cancel := gpmWithin(time.Minute)
	defer cancel()
	h, err := w.reg.Create(w.root, agent.CreateOptions{Session: "plan-root", Model: agent.ModelSelection{Route: gpmRoute}})
	if err != nil {
		return err
	}
	w.parent = h.Agent().Ref()
	if st, err := w.ctl.Set(ctx, w.parent.Session, plan.Mode{Active: true, By: plan.ByCommand}); err != nil || !st.Active {
		return fmt.Errorf("plan mode on: %+v, %v", st, err)
	}
	if _, err := agent.Send(ctx, h.Agent(), agent.ListNextTurn, agent.InboxMessage{ID: "m1", Source: agent.SourceUser, Text: "make the change"}); err != nil {
		return err
	}
	if err := w.tr.WaitRequests(ctx, len(gpmThreeCalls)); err != nil {
		return fmt.Errorf("the model was asked %d times, want %d: %w", len(w.tr.Requests()), len(gpmThreeCalls), err)
	}
	if err := agent.WaitIdle(ctx, h.Agent()); err != nil {
		return err
	}
	r, done, err := w.sess.OpenRead(ctx, w.parent.Session)
	if err != nil {
		return err
	}
	defer done()
	evs, err := r.Read(ctx, 0, 0)
	if err != nil {
		return err
	}
	w.results = map[string]string{}
	for _, e := range evs {
		switch e.Type() {
		case event.ToolResult.Name():
			var p event.ToolResultPayload
			if err := json.Unmarshal([]byte(e.Raw()), &p); err != nil {
				return err
			}
			w.results[p.CallID] = e.Raw()
		case tools.EndpointCallType.Name():
			w.calls = append(w.calls, e.Raw())
		}
	}
	return nil
}

func gpmDenied(raw, code string) bool {
	var p event.ToolResultPayload
	return json.Unmarshal([]byte(raw), &p) == nil && p.IsError && strings.Contains(raw, code+": ")
}

type gpmState struct {
	tb  *sllTB
	ctx context.Context

	// plan mode
	plan *gpmPlanWorld

	// real backends
	lane string
	out  string
	err  error

	// goal
	goal *gpmGoalWorld

	// guarded batch
	bin    string
	shared *launcher.Shared
	dir    string
	a, b   *launcher.Host
	root   string
	db     *sqlite.Store
	sch    schedule.Schedule
	died   time.Time
	after  gpmListing
	sent   []string
}

func (s *gpmState) do(f func() error) error { return sllTry(s.tb, f) }

func gpmMode(name string) (string, error) {
	switch name {
	case "enforced":
		return plan.EnforceReadOnly, nil
	case "guidance":
		return plan.EnforceGuidance, nil
	}
	return "", fmt.Errorf("unknown plan mode %q", name)
}

func (s *gpmState) planModeOnLiveAgent(mode string) error {
	return s.do(func() error {
		m, err := gpmMode(mode)
		if err != nil {
			return err
		}
		s.plan = gpmNewPlanWorld(s.tb, m, gpmThreeCalls...)
		return nil
	})
}

func (s *gpmState) modelCallsThree(string) error { return s.do(s.plan.turn) }

func (s *gpmState) allThreeDenied(code string) error {
	w := s.plan
	for _, id := range []string{"c-write", "c-shell"} {
		if !gpmDenied(w.results[id], code) {
			return fmt.Errorf("the model's call %s: %s; want denied %s", id, w.results[id], code)
		}
	}
	if w.script.Error == nil || w.script.Error.Code != code {
		return fmt.Errorf("`dsh tool call write_file` = %+v; want denied %s", w.script, code)
	}
	if len(w.calls) != 1 || !strings.Contains(w.calls[0], `"code":"`+code+`"`) {
		return fmt.Errorf("endpoint calls logged = %v; want one with code %s", w.calls, code)
	}
	if w.resolver.clamps.Load() == 0 {
		return errors.New("the command was denied without asking the resolver for the read-only clamp")
	}
	return nil
}

func (s *gpmState) neitherRan(string) error {
	if n, m := s.plan.wrote.Load(), s.plan.ran.Load(); n != 0 || m != 0 {
		return fmt.Errorf("in plan mode write_file ran %d times and the command %d", n, m)
	}
	return nil
}

func (s *gpmState) childInherits(mode string) error {
	return s.do(func() error {
		w := s.plan
		h, err := w.reg.Create(w.root, agent.CreateOptions{Session: "plan-kid", Parent: w.parent, Depth: 1,
			Model: agent.ModelSelection{Route: gpmRoute}})
		if err != nil {
			return err
		}
		w.kid = h.Agent().Ref()
		st, err := w.ctl.State(sllBG, w.kid.Session)
		if err != nil || !st.Active || st.By != plan.ByInherited {
			return fmt.Errorf("the child's plan state = %+v, %v; want active, by inherited", st, err)
		}
		if mode != "enforced" {
			return fmt.Errorf("a child inherits its parent's mode, enforced here, not %q", mode)
		}
		return nil
	})
}

func (s *gpmState) childDenied(code, name string) error {
	return s.do(func() error {
		w := s.plan
		v, err := w.tsvc.Resolve(sllBG, tools.Target{Agent: w.kid})
		if err != nil {
			return err
		}
		defer v.Release()
		res, err := w.tsvc.ExecuteBatch(sllBG, tools.Batch{View: v, Log: &gpmLog{},
			Calls: []tools.CallRequest{{ID: "k1", Name: name, Arguments: `{"path":"plan.md"}`}}})
		if err != nil {
			return err
		}
		if r := res.Results[0]; string(r.Code) != code || r.Stage != tools.StageGuards {
			return fmt.Errorf("the child's %s = %+v; want denied %s by the guards", name, r, code)
		}
		if n := w.wrote.Load(); n != 0 {
			return fmt.Errorf("the child's write_file ran %d times", n)
		}
		return nil
	})
}

func (s *gpmState) childHasNoExitTool() error {
	return s.do(func() error {
		w := s.plan
		offered := func(ref agent.Ref) bool {
			v := sllMust(w.tsvc.Resolve(sllBG, tools.Target{Agent: ref}))
			defer v.Release()
			_, ok := v.Lookup(plan.ExitTool)
			return ok
		}
		if !offered(w.parent) {
			return fmt.Errorf("the parent in plan mode is not offered %s", plan.ExitTool)
		}
		if offered(w.kid) {
			return fmt.Errorf("the child with inherited plan mode is offered %s", plan.ExitTool)
		}
		return nil
	})
}

func (s *gpmState) sameCallsUnder(mode string) error {
	if err := s.planModeOnLiveAgent(mode); err != nil {
		return err
	}
	return s.do(s.plan.turn)
}

func (s *gpmState) noneDenied() error {
	w := s.plan
	for _, id := range []string{"c-write", "c-host", "c-shell"} {
		raw, ok := w.results[id]
		if !ok || strings.Contains(raw, string(plan.CodeReadOnly)) || strings.Contains(raw, `"is_error":true`) {
			return fmt.Errorf("under guidance the call %s = %q; want it to run", id, raw)
		}
	}
	if w.script.Outcome != scriptwire.OK || w.script.Error != nil {
		return fmt.Errorf("under guidance `dsh tool call write_file` = %+v; want ok", w.script)
	}
	return nil
}

func (s *gpmState) ranUnderGuidance(_ string) error {
	if n, m := s.plan.wrote.Load(), s.plan.ran.Load(); n != 2 || m != 1 {
		return fmt.Errorf("under guidance write_file ran %d times and the command %d; want 2 and 1", n, m)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Read-only ceiling on real backends: the shellexec plan-mode proofs, each run
// on its lane against the production backend (bubblewrap in WSL or natively on
// Linux, the restricted token on Windows). A skip fails the row.
// ---------------------------------------------------------------------------

const gpmShellPkg = "./internal/world/shellexec/tools"

var gpmBackendTest = map[string]string{
	"bwrap":            "TestPlanModeWriteFailsUnderBubblewrap",
	"restricted-token": "TestPlanModeWriteFailsUnderTheRestrictedToken",
}

func (s *gpmState) theLane(lane string) error {
	s.lane = lane
	switch {
	case lane == "win.ps1" && runtime.GOOS == "windows":
		return sbwNonElevated()
	case lane == "wsl.sh" && runtime.GOOS == "linux":
		out, err := exec.Command("bwrap", "--version").CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "bubblewrap ") {
			return fmt.Errorf("preflight `bwrap --version` failed: %v: %q", err, out)
		}
		return nil
	case lane == "wsl.sh" && runtime.GOOS == "windows":
		if out, err := sbwWSL(time.Minute, "bwrap", "--version"); err != nil || !strings.HasPrefix(out, "bubblewrap ") {
			return fmt.Errorf("the wsl.sh lane is unreachable: `bwrap --version` in WSL: %v: %q", err, out)
		}
		return nil
	}
	return fmt.Errorf("the %s lane is not reachable from a %s host", lane, runtime.GOOS)
}

func gpmGo(ctx context.Context, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir, cmd.Env = sbwModRoot, append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *gpmState) commandWrites(backend string) error {
	name := gpmBackendTest[backend]
	ctx, cancel := gpmWithin(10 * time.Minute)
	defer cancel()
	run := "^" + name + "$"
	if s.lane == "wsl.sh" && runtime.GOOS == "windows" {
		dir, err := os.MkdirTemp("", "gpm-wsl-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		bin := filepath.Join(dir, "shellexec-tools.linux.test")
		if out, err := gpmGo(ctx, []string{"GOOS=linux", "GOARCH=" + runtime.GOARCH, "CGO_ENABLED=0"},
			"test", "-c", "-o", bin, gpmShellPkg); err != nil {
			return fmt.Errorf("cross-compile %s for the wsl.sh lane: %v\n%s", gpmShellPkg, err, out)
		}
		wbin, err := sbwWSL(30*time.Second, "wslpath", "-a", bin)
		if err != nil {
			return fmt.Errorf("wslpath %s: %v", bin, err)
		}
		pkg, err := filepath.Abs(filepath.Join(sbwModRoot, gpmShellPkg))
		if err != nil {
			return err
		}
		out, err := exec.CommandContext(ctx, "wsl.exe", "--cd", pkg, "-e", strings.TrimSpace(wbin),
			"-test.run", run, "-test.v", "-test.count=1").CombinedOutput()
		s.out, s.err = string(out), err
	} else {
		s.out, s.err = gpmGo(ctx, nil, "test", "-run", run, "-v", gpmShellPkg)
	}
	fmt.Printf("    [%s lane, %s]\n%s\n", s.lane, name, s.out)
	return nil
}

func (s *gpmState) writeFails(backend string) error {
	name := gpmBackendTest[backend]
	switch {
	case s.err != nil:
		return fmt.Errorf("%s on the %s lane failed: %v\n%s", name, s.lane, s.err, s.out)
	case strings.Contains(s.out, "--- SKIP"):
		return fmt.Errorf("%s was skipped on the %s lane: the backend cannot confine here\n%s", name, s.lane, s.out)
	case !strings.Contains(s.out, "--- PASS: "+name):
		return fmt.Errorf("%s did not pass on the %s lane\n%s", name, s.lane, s.out)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Goal stops for a recorded reason: the real SDK server over a driven agent,
// jobs.goal's service and the round driver on a still clock.
// ---------------------------------------------------------------------------

type gpmStillClock struct{ now time.Time }

func (c gpmStillClock) Now() time.Time                         { return c.now }
func (c gpmStillClock) AfterFunc(time.Duration, func()) func() { return func() {} }

type gpmGoalWorld struct {
	tb    *sllTB
	sess  session.Service
	tr    *fakemodel.Transport
	peer  *jsonrpctest.Peer
	next  int64
	notes []*jsonrpc.Notification
	id    string
	runs  []protocol.RunCompletedNotification

	mu       sync.Mutex
	idleErrs []error
}

func gpmNewGoalWorld(tb *sllTB, turns ...fakemodel.Turn) *gpmGoalWorld {
	w := &gpmGoalWorld{tb: tb}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	tb.Cleanup(root.Dispose)
	gpmUse(root, scope.Component, cordis.None{})
	gpmUse(root, core.Component, cordis.None{})
	gpmUse(root, prompt.Component, prompt.Defaults())
	var tsvc tools.Service
	var ps *prompt.Service
	sllMust(0, sllMust(root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
		if tsvc, err = tools.Key.Get(c); err != nil {
			return err
		}
		ps, err = prompt.Key.Get(c)
		return err
	})).Wait())
	w.sess = session.NewService(root, memstore.New(), session.Config{})
	gsvc := sllMust(goal.New(goal.DefaultConfig(), views.New(), w.sess))
	gsvc.Bind(root)
	sllMust(tsvc.Register(root, tools.Define(tools.Spec[gpmIn, gpmOut]{Name: "arm_goal", Description: "Arms a goal.",
		Run: func(ctx context.Context, _ gpmIn, run tools.Run) (gpmOut, error) {
			v, err := gsvc.Create(ctx, run.Agent, goal.Authority{Person: true, Principal: "op"},
				goal.CreateRequest{Objective: "ship the release", MaxRounds: 3})
			return gpmOut{Text: "armed " + v.ID}, err
		}})))
	reg := agent.NewRegistry(root)
	models := llm.New()
	w.tr = fakemodel.NewTransport(tb, turns...)
	fakemodel.Register(tb, models, gpmRoute, w.tr)
	f := sllMust(driver.NewFactory(driver.FactoryOptions{Context: root, Scopes: scope.NewTable(root), Models: models,
		Tools: tsvc, Prompt: ps, Sessions: w.sess}))
	sllMust(reg.SetFactory(root, f))

	// The round driver as jobs.goal-rounds wires it, on a clock that never moves.
	life := root.Lifetime()
	d := rounds.New(rounds.DefaultConfig(), gsvc, func(ref agent.Ref) *agent.Inbox {
		a, err := reg.Resolve(ref)
		if err != nil {
			return nil
		}
		in, _ := agent.InboxOf(a)
		return in
	}, gpmStillClock{time.Unix(1_700_000_000, 0)})
	tb.Cleanup(func() { _ = d.Close() })
	d.Busy = func(ref agent.Ref) bool {
		a, err := reg.Resolve(ref)
		return err == nil && a.Status() != agent.StatusIdle
	}
	idle := func(ref agent.Ref) {
		if _, err := d.Idle(life, ref); err != nil && life.Err() == nil {
			w.mu.Lock()
			w.idleErrs = append(w.idleErrs, err)
			w.mu.Unlock()
		}
	}
	d.Kick = func(ref agent.Ref) {
		go func() {
			if a, err := reg.Resolve(ref); err == nil && agent.WaitIdle(life, a) == nil {
				idle(ref)
			}
		}()
	}
	sllMust(agent.PreStep.On(root, d.Fence))
	sllMust(agent.Created.On(root, func(_ *cordis.Context, n agent.CreatedNotice) error {
		if in, ok := agent.InboxOf(n.Agent); ok && in != nil {
			d.Watch(n.Agent.Ref(), in)
		}
		return nil
	}))
	sllMust(agent.StatusChanged.On(root, func(_ *cordis.Context, n agent.StatusNotice) error {
		if n.Status == agent.StatusIdle {
			go idle(n.Agent)
		}
		return nil
	}))

	srv := sllMust(sdkserver.New(sdkserver.Options{Owner: root, Agents: reg, Sessions: w.sess, Routes: models,
		Info: protocol.Implementation{Name: "dsh", Version: "test"}, Limits: protocol.Limits{MaxFrameBytes: 1 << 20}}))
	c := sllMust(srv.Connect())
	tb.Cleanup(func() { _ = c.Close(context.Background()) })
	conn, peer := jsonrpctest.NewPeer(tb, jsonrpc.Options{Methods: c.Methods()})
	sllMust(0, c.Attach(conn))
	w.peer = peer
	return w
}

// call sends one request and decodes its response, keeping the notifications
// read while waiting.
func (w *gpmGoalWorld) call(method string, params, result any) {
	w.next++
	id := jsonrpc.Int64ID(w.next)
	w.peer.Request(id, method, params)
	for {
		switch f := w.peer.Expect().(type) {
		case *jsonrpc.Notification:
			w.notes = append(w.notes, f)
		case *jsonrpc.Response:
			if f.ID != id || f.Error != nil {
				w.tb.Fatalf("%s: response %+v", method, f)
			}
			sllMust(0, json.Unmarshal(f.Result, result))
			return
		default:
			w.tb.Fatalf("%s: unexpected frame %T", method, f)
		}
	}
}

func (w *gpmGoalWorld) completed() []protocol.RunCompletedNotification {
	var out []protocol.RunCompletedNotification
	for _, n := range w.notes {
		if n.Method == sdkserver.RunCompletedNotification {
			var rc protocol.RunCompletedNotification
			sllMust(0, json.Unmarshal(n.Params, &rc))
			out = append(out, rc)
		}
	}
	return out
}

func (s *gpmState) sdkHostArmsGoal() error {
	return s.do(func() error {
		s.goal = gpmNewGoalWorld(s.tb,
			fakemodel.Calls(fakemodel.Tool("c-arm", "arm_goal", `{}`)),
			fakemodel.Reply("armed"),
			fakemodel.Reply("round"), fakemodel.Reply("round"), fakemodel.Reply("round"))
		return nil
	})
}

func (s *gpmState) promptRunsRounds() error {
	return s.do(func() error {
		w := s.goal
		var init protocol.InitializeResult
		w.call("initialize", protocol.InitializeParams{ProtocolVersions: []int{protocol.Version},
			ClientInfo: protocol.Implementation{Name: "e2e", Version: "0"}}, &init)
		var cr protocol.SessionCreateResult
		w.call("session/create", protocol.SessionCreateParams{Model: &protocol.ModelRoute{Provider: string(gpmRoute), Model: fakemodel.ModelName}}, &cr)
		w.id = cr.SessionID
		var pr protocol.SessionPromptResult
		w.call("session/prompt", protocol.SessionPromptParams{SessionID: w.id,
			Content: []protocol.ContentBlock{{Type: "text", Text: "ship the release"}}, MessageID: "m1"}, &pr)
		// The prompt's run completes only when its goal stops.
		for len(w.completed()) == 0 {
			if n, ok := w.peer.Expect().(*jsonrpc.Notification); ok {
				w.notes = append(w.notes, n)
			}
		}
		// Anything more the driver would start shows up as a request the
		// script does not hold, which fails the transport.
		var wr protocol.LastSeqResult
		w.call("session/wait", protocol.SessionRef{SessionID: w.id}, &wr)
		time.Sleep(200 * time.Millisecond)
		w.runs = w.completed()
		w.mu.Lock()
		defer w.mu.Unlock()
		return errors.Join(w.idleErrs...)
	})
}

func (s *gpmState) exactlyRounds(n int) error {
	return s.do(func() error {
		w := s.goal
		if got := len(w.tr.Requests()); got != 2+n {
			return fmt.Errorf("the model was asked %d times; want the prompt's 2 and %d rounds", got, n)
		}
		r, done, err := w.sess.OpenRead(sllBG, session.ID(w.id))
		if err != nil {
			return err
		}
		defer done()
		evs, err := r.Read(sllBG, 0, 0)
		if err != nil {
			return err
		}
		ends, stops := 0, 0
		var turnEnds []string
		for _, e := range evs {
			switch e.Type() {
			case event.TurnEndType.Name():
				ends++
				turnEnds = append(turnEnds, e.Raw())
			case goal.ChangeType():
				if c, err := goal.ChangeOf(e); err == nil {
					if _, ok := c.StopReason(); ok {
						stops++
					}
				}
			}
		}
		if ends != 1+n || stops != 1 {
			return fmt.Errorf("the log holds %d turns and %d goal stops; want the prompt's turn, %d rounds and one stop; turn ends: %s", ends, stops, n, strings.Join(turnEnds, ", "))
		}
		return nil
	})
}

func (s *gpmState) runResultStopReason(reason string) error {
	runs := s.goal.runs
	if len(runs) != 1 {
		return fmt.Errorf("run results %+v; want the prompt's alone", runs)
	}
	if r := runs[0]; r.Run.MessageID != "m1" || fmt.Sprint(r.FinishReason) != reason || fmt.Sprint(event.ReasonBudget) != reason {
		return fmt.Errorf("run result %+v; want prompt m1 stopped with %q", r, reason)
	}
	return nil
}

func (s *gpmState) runResultIsLastRound() error {
	if r := s.goal.runs[0]; r.Turn != 4 || r.FinalResponse != "round" || r.SessionID != s.goal.id {
		return fmt.Errorf("run result %+v; want turn 4 answering %q", r, "round")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Guarded DH-E-JOBS-2: two real dsh processes on one scratch home.
// ---------------------------------------------------------------------------

// gpmListing is the home's schedule tables as text, for the before-and-after
// record.
type gpmListing struct {
	schedules  []string
	deliveries []string
	claim      string
	messages   []string
}

func (l gpmListing) String() string {
	return fmt.Sprintf("schedules: %q; deliveries: %q", l.schedules, l.deliveries)
}

func (s *gpmState) list() (gpmListing, error) {
	var l gpmListing
	err := s.db.ReadTx(s.ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(s.ctx, `SELECT id, status, target_session, claim_instance, claim_epoch FROM schedules ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, status, target, claim string
			var epoch int64
			if err := rows.Scan(&id, &status, &target, &claim, &epoch); err != nil {
				return err
			}
			l.claim = claim
			l.schedules = append(l.schedules, fmt.Sprintf("%s status=%s target=%s claim=%q epoch=%d", id, status, target, claim, epoch))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		drows, err := tx.QueryContext(s.ctx, `SELECT schedule_id, occurrence, message_id, state FROM schedule_deliveries ORDER BY delivered_at`)
		if err != nil {
			return err
		}
		defer drows.Close()
		for drows.Next() {
			var id, occ, msg, state string
			if err := drows.Scan(&id, &occ, &msg, &state); err != nil {
				return err
			}
			l.messages = append(l.messages, msg)
			l.deliveries = append(l.deliveries, fmt.Sprintf("%s %s %s %s", id, occ, msg, state))
		}
		return drows.Err()
	})
	return l, err
}

func (s *gpmState) record(when string) (gpmListing, error) {
	l, err := s.list()
	if err == nil {
		fmt.Printf("    evidence: DH-E-JOBS-2 listing %s: %s\n", when, l)
	}
	return l, err
}

func (s *gpmState) spawn(env ...string) *launcher.Host {
	return s.shared.Spawn(s.tb, launcher.Program{Argv: []string{s.bin, "headless", "hold"}, Env: env, Dir: s.tb.TempDir()})
}

func (s *gpmState) waitFor(what string, h *launcher.Host, ok func() bool) {
	for !ok() {
		select {
		case <-s.ctx.Done():
			s.tb.Fatalf("%s never happened:\n%s", what, h.Stderr.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *gpmState) holding(name string, h *launcher.Host) {
	s.waitFor(name+"'s held turn", h, func() bool { return strings.Contains(h.Stderr.String(), "testkit_sleep: running") })
}

func (s *gpmState) twoDshOnScratchHome() error {
	return s.do(func() error {
		s.bin = launcher.Build(s.tb, sbwModRoot, "./cmd/dsh", "testhook")
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Minute)
		s.ctx = ctx
		s.tb.Cleanup(cancel)
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			amsSSE(w, amsTool(fmt.Sprintf("s%d", time.Now().UnixNano()), "testkit_sleep", map[string]any{}), amsCalls)
		}))
		s.tb.Cleanup(model.Close)
		s.shared = launcher.SharedHome(s.tb)
		s.dir = s.shared.Home.Root()
		temphome.Layer(s.tb, s.dir, profile.Headless, dsdLayer(model.URL))
		s.a = s.spawn(schedule.CrashAfterSendEnv + "=1")
		s.holding("the first dsh", s.a)
		run := amsRunLine.FindStringSubmatch(s.a.Stderr.String())
		if run == nil {
			return fmt.Errorf("no run line:\n%s", s.a.Stderr.String())
		}
		s.root = run[1]
		s.b = s.spawn()
		s.holding("the second dsh", s.b)
		if strings.Contains(s.b.Stderr.String(), s.root) {
			return fmt.Errorf("the second dsh runs the first one's root %s:\n%s", s.root, s.b.Stderr.String())
		}
		return nil
	})
}

func (s *gpmState) oneShotTargetsFirstRoot() error {
	return s.do(func() error {
		var err error
		if s.db, err = sqlite.Open(s.ctx, home.New(s.dir).DB()); err != nil {
			return err
		}
		db := s.db
		s.tb.Cleanup(func() { _ = db.Close(context.Background()) })
		st := dsdOpenStore(s.tb, s.ctx, s.db)
		s.sch, err = st.Create(s.ctx, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Title: "ping", Prompt: "ping",
			Timing: schedule.Timing{Kind: schedule.KindAfter, Ms: 2000},
			Target: schedule.Target{Kind: schedule.TargetSession, Session: s.root}})
		return err
	})
}

func (s *gpmState) listedBeforeFire() error {
	return s.do(func() error {
		l, err := s.record("before the fire")
		if err != nil {
			return err
		}
		if len(l.schedules) != 1 || !strings.Contains(l.schedules[0], "target="+s.root) || len(l.deliveries) != 0 || l.claim != "" {
			return fmt.Errorf("before the fire: want one unclaimed schedule on %s and no delivery: %s", s.root, l)
		}
		return nil
	})
}

func (s *gpmState) fallsDueFirstStops() error {
	return s.do(func() error {
		s.waitFor("the first dsh's send", s.a, func() bool {
			return strings.Contains(s.a.Stderr.String(), "testhook crash after send")
		})
		if s.b.Await(0) {
			return fmt.Errorf("the second dsh exited before the schedule fell due:\n%s", s.b.Stderr.String())
		}
		return nil
	})
}

func (s *gpmState) listedAfterSend() error {
	return s.do(func() error {
		l, err := s.record("after the first dsh's send, before its death")
		if err != nil {
			return err
		}
		if len(l.deliveries) != 0 || l.claim == "" {
			return fmt.Errorf("after the send: want no delivery row and the first dsh's claim: %s", l)
		}
		if ids := dsdSent(s.ctx, s.tb, s.dir, s.root, s.sch.ID); len(ids) != 1 {
			return fmt.Errorf("the target admitted %v at the send, want one message", ids)
		}
		return nil
	})
}

func (s *gpmState) firstKilled() error {
	return s.do(func() error {
		if err := s.a.Process.Kill(); err != nil {
			return err
		}
		if !s.a.Await(time.Minute) {
			return fmt.Errorf("the first dsh outlived its kill:\n%s", s.a.Stderr.String())
		}
		s.died = time.Now()
		return nil
	})
}

func (s *gpmState) secondDeliversInTime() error {
	return s.do(func() error {
		deadline := s.died.Add(2 * gpmWakeCap)
		for {
			l, err := s.list()
			now := time.Now()
			if err == nil {
				s.after = l
				if len(l.deliveries) == 1 && l.claim == "" {
					if now.After(deadline) {
						return fmt.Errorf("the second dsh delivered %s after the first one's death, past two wake caps (%s): %s",
							now.Sub(s.died).Round(time.Millisecond), 2*gpmWakeCap, l)
					}
					fmt.Printf("    evidence: DH-E-JOBS-2 delivered %s after the first dsh's death (bound %s)\n",
						now.Sub(s.died).Round(time.Millisecond), 2*gpmWakeCap)
					return nil
				}
			}
			if now.After(deadline) {
				return fmt.Errorf("the second dsh did not deliver within two wake caps (%s) of the first one's death: %s (%v)\n%s",
					2*gpmWakeCap, s.after, err, s.b.Stderr.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
}

func (s *gpmState) listedAfterDelivery() error {
	return s.do(func() error {
		l, err := s.record("after the delivery")
		if err != nil {
			return err
		}
		s.after = l
		if len(l.deliveries) != 1 || l.claim != "" {
			return fmt.Errorf("after the delivery: want one row and no claim: %s", l)
		}
		return nil
	})
}

func (s *gpmState) targetHasOneMessage() error {
	return s.do(func() error {
		s.sent = dsdSent(s.ctx, s.tb, s.dir, s.root, s.sch.ID)
		if len(s.sent) != 1 {
			return fmt.Errorf("the target admitted %v, want exactly one message", s.sent)
		}
		return nil
	})
}

func (s *gpmState) oneDeliveryRow() error {
	if m := s.after.messages; len(m) != 1 || !slices.Equal(m, s.sent) {
		return fmt.Errorf("the delivery rows are for %v; want exactly the admitted %v", m, s.sent)
	}
	return nil
}

func InitializeScenario_delegation_schedules_and_workflows_goals_plan_mode_and_schedule_guarded_batch(ctx *godog.ScenarioContext) {
	s := &gpmState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = gpmState{tb: &sllTB{TB: gpmOuterT}, ctx: context.Background()}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if err := s.tb.finish(); err != nil && stepErr == nil {
			return c, fmt.Errorf("scenario cleanup: %w", err)
		}
		return c, nil
	})

	ctx.Step(`^plan mode "([^"]+)" on a live agent whose sandbox resolver is a fake that cannot clamp$`, s.planModeOnLiveAgent)
	ctx.Step("^the model calls \"([^\"]+)\" directly, through `dsh tool call` from a hosted script, and a command that needs write access$", s.modelCallsThree)
	ctx.Step(`^all three calls are denied "([^"]+)"$`, s.allThreeDenied)
	ctx.Step(`^neither "([^"]+)" nor the command ran$`, s.neitherRan)
	ctx.Step(`^a child the agent creates inherits plan mode "([^"]+)"$`, s.childInherits)
	ctx.Step(`^the child is denied "([^"]+)" for "([^"]+)"$`, s.childDenied)
	ctx.Step(`^the child has no exit tool while its parent has one$`, s.childHasNoExitTool)
	ctx.Step(`^the same calls run under plan mode "([^"]+)"$`, s.sameCallsUnder)
	ctx.Step(`^none of the three calls is denied$`, s.noneDenied)
	ctx.Step(`^"([^"]+)" ran twice and the command once$`, s.ranUnderGuidance)

	ctx.Step(`^the (wsl\.sh|win\.ps1) lane with plan mode on$`, s.theLane)
	ctx.Step(`^a command writes into the workspace under the (bwrap|restricted-token) backend$`, s.commandWrites)
	ctx.Step(`^the write fails on (bwrap|restricted-token)$`, s.writeFails)

	ctx.Step(`^an SDK host whose agent arms a goal with a budget of 3 rounds on a fake clock$`, s.sdkHostArmsGoal)
	ctx.Step(`^the prompt runs and the rounds run without meeting the goal$`, s.promptRunsRounds)
	ctx.Step(`^exactly (\d+) rounds run$`, s.exactlyRounds)
	ctx.Step(`^the SDK run result for the prompt carries stop reason "([^"]+)"$`, s.runResultStopReason)
	ctx.Step(`^the run result is the last round's turn and answer$`, s.runResultIsLastRound)

	ctx.Step(`^a scratch home and two real dsh processes on it, the first armed to stop after a schedule send$`, s.twoDshOnScratchHome)
	ctx.Step(`^a one-shot schedule targets the first process's root session$`, s.oneShotTargetsFirstRoot)
	ctx.Step(`^the schedule tables are listed before the fire$`, s.listedBeforeFire)
	ctx.Step(`^the schedule falls due and the first process stops after its send$`, s.fallsDueFirstStops)
	ctx.Step(`^the schedule tables are listed after the send$`, s.listedAfterSend)
	ctx.Step(`^the first process is killed$`, s.firstKilled)
	ctx.Step(`^the second process delivers within two wake caps of the first one's death$`, s.secondDeliversInTime)
	ctx.Step(`^the schedule tables are listed after the delivery$`, s.listedAfterDelivery)
	ctx.Step(`^the target session's log contains exactly one message from the schedule$`, s.targetHasOneMessage)
	ctx.Step(`^the delivery table holds exactly one row, the receipt for that message$`, s.oneDeliveryRow)
}

// gpmTags keeps the real-backend rows of the lanes this host reaches: Windows
// reaches both (Linux through WSL); Linux reaches its own. SBW_LANES narrows
// them, as for the sibling backend suite.
func gpmTags() (string, error) {
	lanes := []string{"windows", "linux"}
	if v := os.Getenv(sbwLanesEnv); v != "" {
		lanes = nil
		for _, l := range strings.Split(v, ",") {
			l = strings.TrimSpace(l)
			if l != "linux" && l != "windows" {
				return "", fmt.Errorf("%s: unknown lane %q", sbwLanesEnv, l)
			}
			lanes = append(lanes, l)
		}
	} else if runtime.GOOS != "windows" {
		lanes = []string{runtime.GOOS}
	}
	var not []string
	for _, l := range []string{"windows", "linux"} {
		if !slices.Contains(lanes, l) {
			not = append(not, "~@lane-"+l)
		}
	}
	return strings.Join(not, " && "), nil
}

//dsh:test DH-T-JOBS-26, DH-T-JOBS-27, DH-T-JOBS-28, DH-T-SDK-11
func TestE2E_delegation_schedules_and_workflows_goals_plan_mode_and_schedule_guarded_batch(t *testing.T) {
	gpmOuterT = t
	tags, err := gpmTags()
	if err != nil {
		t.Fatal(err)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_delegation_schedules_and_workflows_goals_plan_mode_and_schedule_guarded_batch,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"delegation_schedules_and_workflows_goals_plan_mode_and_schedule_guarded_batch.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("goals, plan mode and schedule guarded batch scenarios failed")
	}
}
