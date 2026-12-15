//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	ctools "github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/computermcp"
)

// The e2e suite of Stage 6.4, the Cua computer-use adapter (DH-T-XCUA-1,
// DH-T-XCUA-2). service:stub-mcp is the stub-mcp program, built by the test
// and started over stdio as the driver entry of a private fleet. The adapter
// is registered in the real computer.service seam first and then attached
// (computermcp.Attach), in the order x.computer.mcp uses. The model's calls
// run on the real tool pipeline (session.scope, tools/core) with
// computer.tools, the approval service and its session grant table. The
// driver runs under a fixture's trusted launch plan, because only a dsh host
// resolves x.computer.mcp's helper sandbox policy. The desktop lease's lock
// file lives in a temporary runtime directory, so the suite never contends
// with another dsh process of this user.

var cuaSession = agent.Ref{Session: session.ID("cua-adapter-e2e"), Incarnation: 1}

// cuaCallBound bounds each model call through the pipeline.
const cuaCallBound = 2 * time.Minute

// cuaOuterT is the suite's *testing.T: it builds the stub and owns temp dirs.
var cuaOuterT *testing.T

// cuaApprover is the human registry the approval service asks. It records each
// prompt and answers with the next scripted answer, from a person on the "tui"
// channel, which may create grants. An unscripted prompt is denied.
type cuaApprover struct {
	human.Registry
	mu      sync.Mutex
	prompts []approval.Prompt
	answers []human.Answer
}

func (a *cuaApprover) Ask(_ context.Context, it human.Item) (human.Answer, human.Actor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := it.Payload.(approval.Prompt)
	a.prompts = append(a.prompts, p)
	by := human.Actor{Channel: "tui", Name: "e2e-person"}
	if len(a.answers) == 0 {
		return human.Answer{Outcome: human.OutcomeDenied, Text: "no answer scripted"}, by, nil
	}
	ans := a.answers[0]
	a.answers = a.answers[1:]
	return ans, by, nil
}

func (a *cuaApprover) script(ans human.Answer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers = append(a.answers, ans)
}

func (a *cuaApprover) delivered() []approval.Prompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.prompts)
}

// cuaLog is the session log of the calls; it keeps every event's type.
type cuaLog struct {
	mu    sync.Mutex
	types []string
}

func (l *cuaLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.types = append(l.types, d.Type())
	return event.Receipt{Seq: event.Seq(len(l.types))}, nil
}

func (l *cuaLog) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.types)), nil
}

// cuaRPC is one JSON-RPC message the fleet wrote to the driver's stdin.
type cuaRPC struct {
	Method string
	Tool   string
	Args   map[string]any
}

// cuaWire records what the driver was sent (fleet.Entry.Sent).
type cuaWire struct {
	mu   sync.Mutex
	msgs []cuaRPC
}

func (w *cuaWire) record(msg []byte) {
	var m struct {
		Method string `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(msg, &m) != nil || m.Method == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.msgs = append(w.msgs, cuaRPC{Method: m.Method, Tool: m.Params.Name, Args: m.Params.Arguments})
}

func (w *cuaWire) all() []cuaRPC {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.msgs)
}

// toolCalls are the tools/call messages from index from on.
func (w *cuaWire) toolCalls(from int) []cuaRPC {
	var out []cuaRPC
	for _, m := range w.all()[from:] {
		if m.Method == "tools/call" {
			out = append(out, m)
		}
	}
	return out
}

// cuaApp is one application of the model's listing.
type cuaApp struct{ id, name, identity string }

type cuaState struct {
	stub    stubmcp.Options
	allowed []string

	root     *cordis.Context
	svc      tools.Service
	view     tools.StepView
	log      *cuaLog
	approver *cuaApprover
	grants   *approval.Grants
	seam     computer.Service

	fleet    *fleet.Fleet
	wire     *cuaWire
	release  func()
	cancel   context.CancelFunc
	done     <-chan struct{}
	started  bool
	startErr error

	apps    map[string]cuaApp
	windows map[string]string

	last        tools.Result
	calls       int
	promptsSeen int
	wireSeen    int
}

func cuaWait(f *cordis.Fiber, err error) error {
	if err == nil {
		err = f.Wait()
	}
	return err
}

// cuaOmitFor is what the stub drops so that the recipe's capability c, and
// only c, is not served: a driver tool no other capability needs, else one
// argument of it no other capability needs.
func cuaOmitFor(c computermcp.Capability) (string, error) {
	r := computermcp.CuaDriver
	needs, ok := r.Needs[c]
	if !ok {
		return "", fmt.Errorf("the %s recipe has no capability %q", r.Name, c)
	}
	usedElsewhere := func(tool, arg string) bool {
		for other, ns := range r.Needs {
			if other == c {
				continue
			}
			for _, n := range ns {
				if n.Tool == tool && (arg == "" || slices.Contains(n.Args, arg)) {
					return true
				}
			}
		}
		return tool == r.Permissions && arg == ""
	}
	for _, n := range needs {
		if !usedElsewhere(n.Tool, "") {
			return n.Tool, nil
		}
		for _, a := range n.Args {
			if !usedElsewhere(n.Tool, a) {
				return n.Tool + "." + a, nil
			}
		}
	}
	return "", fmt.Errorf("every tool and argument of %q is shared with another capability", c)
}

func (s *cuaState) stubWithout(capability string) error {
	omit, err := cuaOmitFor(computermcp.Capability(capability))
	if err != nil {
		return err
	}
	s.stub = stubmcp.Options{Computer: &stubmcp.Computer{Omit: []string{omit}}}
	return nil
}

func (s *cuaState) stubFull() error {
	s.stub = stubmcp.Options{Computer: &stubmcp.Computer{}}
	return nil
}

func (s *cuaState) allowSensitive(identity string) error {
	s.allowed = append(s.allowed, identity)
	return nil
}

// cuaIsolatedRuntime points the user's runtime directory, where
// computer.DesktopLeaseFile puts the desktop lease, at dir until restore.
func cuaIsolatedRuntime(dir string) (restore func()) {
	key := "XDG_RUNTIME_DIR"
	if runtime.GOOS == "windows" {
		key = "LOCALAPPDATA"
	}
	old, had := os.LookupEnv(key)
	_ = os.Setenv(key, dir)
	return func() {
		if had {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	}
}

// pipeline mounts session.scope, the tool pipeline with the approval service
// over a fresh grant table, tools.prompt, computer.service (the operator's
// allowedSensitiveTargets, the lease in a temporary runtime directory) and
// computer.tools.
func (s *cuaState) pipeline() error {
	s.root = cordis.New()
	s.root.Loggers().ClearExporters()
	s.log = &cuaLog{}
	s.approver = &cuaApprover{}
	s.grants = approval.NewGrants()
	if err := cuaWait(s.root.Use(scope.Component, cordis.None{})); err != nil {
		return err
	}
	var tab scope.Table
	if err := cuaWait(s.root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	})); err != nil {
		return err
	}
	appr := approval.New(approval.Config{Registry: s.approver, Grants: s.grants})
	if _, err := approval.Key.Provide(s.root, appr); err != nil {
		return err
	}
	s.svc = core.NewWith(s.root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}, Approval: appr})
	if _, err := tools.Key.Provide(s.root, s.svc); err != nil {
		return err
	}
	if err := cuaWait(s.root.Use(prompt.Component, prompt.Defaults())); err != nil {
		return fmt.Errorf("tools.prompt: %w", err)
	}
	restore := cuaIsolatedRuntime(cuaOuterT.TempDir())
	err := cuaWait(s.root.Use(computer.Component, computer.Config{AllowedSensitiveTargets: s.allowed}))
	restore()
	if err != nil {
		return fmt.Errorf("computer.service: %w", err)
	}
	if err := cuaWait(s.root.Use(ctools.Component, struct{}{})); err != nil {
		return fmt.Errorf("computer.tools: %w", err)
	}
	svc, ok := computer.Key.Lookup(s.root)
	if !ok || svc == nil {
		return errors.New("computer.service provided no computer.Service")
	}
	s.seam = svc
	return nil
}

// providerStarts registers the adapter in the seam's slot, then starts the
// stub as the driver over stdio and attaches the adapter to it (the start
// check). A failed check is kept for the Then steps.
func (s *cuaState) providerStarts() error {
	if s.stub.Computer == nil {
		return errors.New("no driver: add a stubmcp step first")
	}
	if err := s.pipeline(); err != nil {
		return err
	}
	r := computermcp.CuaDriver
	f := fleet.New(fleet.Options{Version: "dsh-e2e"})
	s.fleet = f
	a := computermcp.New(r, computermcp.Options{Stop: func(c context.Context) error {
		sctx, cancel := context.WithTimeout(c, 30*time.Second)
		defer cancel()
		return f.Close(sctx)
	}})
	release, err := s.seam.Register(a)
	if err != nil {
		return fmt.Errorf("register the adapter: %w", err)
	}
	s.release = release
	prog, err := computermcp.Program(stubmcp.Build(cuaOuterT), r)
	if err != nil {
		return err
	}
	s.wire = &cuaWire{}
	e := fleet.Entry{Name: r.Name, Argv: append([]string{prog}, s.stub.Flags()...),
		Launch: sandbox.Trusted("e2e: the service:stub-mcp computer-use driver built by the test"),
		Sent:   s.wire.record}
	actx, cancel := context.WithCancel(context.Background())
	s.started = true
	s.done, s.startErr = computermcp.Attach(actx, f, a, r, e)
	if s.startErr != nil {
		cancel()
	} else {
		s.cancel = cancel
	}
	v, err := s.svc.Resolve(context.Background(), tools.Target{Agent: cuaSession})
	if err != nil {
		return err
	}
	s.view = v
	for _, n := range computer.ToolNames {
		if _, ok := v.Lookup(n); !ok {
			return fmt.Errorf("the step view does not declare %s", n)
		}
	}
	return nil
}

// requireStarted tells "the provider was never started" (no When step ran, or
// the run stopped before Attach) apart from "its start check failed", which the
// Then steps assert through startErr.
func (s *cuaState) requireStarted() error {
	if !s.started {
		return errors.New("the computer provider was never started: add the start step first")
	}
	return nil
}

func (s *cuaState) statusIs(state string) error {
	if err := s.requireStarted(); err != nil {
		return err
	}
	st := s.seam.Status()
	if string(st.State) != state || st.Provider != computermcp.CuaDriver.Name {
		return fmt.Errorf("the computer status is %+v (start: %v), want %s with provider %s", st, s.startErr, state, computermcp.CuaDriver.Name)
	}
	if state == string(computer.StateAvailable) && (s.startErr != nil || st.Version != stubmcp.ComputerVersion) {
		return fmt.Errorf("the computer status is %+v (start: %v), want the driver's version %s", st, s.startErr, stubmcp.ComputerVersion)
	}
	return nil
}

// namesCapability reports whether text names capability as the one the driver
// cannot serve, in the phrase Recipe.Missing uses. A bare substring match would
// also accept a shared argument such as include_screenshot.
func namesCapability(text, capability string) bool {
	return strings.Contains(text, "lacks what "+capability+" needs")
}

func (s *cuaState) statusNames(word string) error {
	if err := s.requireStarted(); err != nil {
		return err
	}
	st := s.seam.Status()
	if !namesCapability(st.Reason, word) {
		return fmt.Errorf("the status message %q does not name the missing capability %q", st.Reason, word)
	}
	if s.startErr == nil || !namesCapability(s.startErr.Error(), word) {
		return fmt.Errorf("the provider's start returned %v, want a failure naming the missing capability %q", s.startErr, word)
	}
	return nil
}

func (s *cuaState) driverStartedThenStopped() error {
	if err := s.requireStarted(); err != nil {
		return err
	}
	if !slices.ContainsFunc(s.wire.all(), func(m cuaRPC) bool { return m.Method == "tools/list" }) {
		return fmt.Errorf("the start check never read the driver's tools over stdio: it was sent %+v", s.wire.all())
	}
	if names := s.fleet.Names(); len(names) != 0 {
		return fmt.Errorf("the driver failed its start check and is still listed: %v", names)
	}
	if calls := s.wire.toolCalls(0); len(calls) != 0 {
		return fmt.Errorf("the driver that failed the start check was called: %+v", calls)
	}
	return nil
}

// call runs one tool call through the pipeline, as the model would.
func (s *cuaState) call(name, args string) error {
	if s.view == nil {
		return errors.New("no step view: the computer provider was not started")
	}
	s.promptsSeen = len(s.approver.delivered())
	s.wireSeen = len(s.wire.all())
	s.calls++
	ctx, cancel := context.WithTimeout(context.Background(), cuaCallBound)
	defer cancel()
	res, err := s.svc.ExecuteBatch(ctx, tools.Batch{View: s.view, Log: s.log,
		Calls: []tools.CallRequest{{ID: fmt.Sprintf("cua%d", s.calls), Name: name, Arguments: args}}})
	if err != nil {
		return fmt.Errorf("%s %s: %w", name, args, err)
	}
	if len(res.Results) != 1 {
		return fmt.Errorf("%s %s: %d results", name, args, len(res.Results))
	}
	s.last = res.Results[0]
	return nil
}

func (s *cuaState) newPrompts() []approval.Prompt { return s.approver.delivered()[s.promptsSeen:] }

func (s *cuaState) listAppsFails(code, word string) error {
	if err := s.call(computer.ToolListApps, `{}`); err != nil {
		return err
	}
	r := s.last
	if !r.IsError || r.Code != tools.CodeFailed || r.Stage != tools.StageBody {
		return fmt.Errorf("computer_list_apps settled %+v, want its body to fail", r)
	}
	if want := string(tools.CodeFailed) + ": " + code + ": "; !strings.HasPrefix(r.Text, want) || !namesCapability(r.Text, word) {
		return fmt.Errorf("the model read %q, want the prefix %q naming the missing capability %q", r.Text, want, word)
	}
	if calls := s.wire.toolCalls(s.wireSeen); len(calls) != 0 {
		return fmt.Errorf("an unavailable adapter called the driver: %+v", calls)
	}
	return nil
}

// cuaAppLine is one line of computer_list_apps: "<id>: <name> (<identity>)".
var cuaAppLine = regexp.MustCompile(`^([^:]+): (.+?) \(([^)]+)\)`)

func (s *cuaState) listedApps() error {
	if err := s.call(computer.ToolListApps, `{}`); err != nil {
		return err
	}
	if s.last.IsError {
		return fmt.Errorf("computer_list_apps: %+v", s.last)
	}
	if n := len(s.newPrompts()); n != 0 {
		return fmt.Errorf("listing the apps asked %d approvals, want none", n)
	}
	s.apps = map[string]cuaApp{}
	for _, l := range strings.Split(strings.TrimSpace(s.last.Text), "\n") {
		if m := cuaAppLine.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			s.apps[m[2]] = cuaApp{id: m[1], name: m[2], identity: m[3]}
		}
	}
	for _, want := range []string{"Notes", "Terminal"} {
		if _, ok := s.apps[want]; !ok {
			return fmt.Errorf("the listing %q lacks %s", s.last.Text, want)
		}
	}
	return nil
}

func (s *cuaState) app(name string) (cuaApp, error) {
	a, ok := s.apps[name]
	if !ok {
		return cuaApp{}, fmt.Errorf("app %q is not in the model's listing %v", name, s.apps)
	}
	return a, nil
}

func (s *cuaState) window(name string) (string, error) {
	w, ok := s.windows[name]
	if !ok {
		return "", fmt.Errorf("no window of app %q was listed", name)
	}
	return w, nil
}

// allowWindows lists app name's windows; the person answers the approval it
// asks with outcome.
func (s *cuaState) allowWindows(name string, outcome human.Outcome) error {
	a, err := s.app(name)
	if err != nil {
		return err
	}
	s.approver.script(human.Answer{Outcome: outcome})
	if err := s.call(computer.ToolListWindows, fmt.Sprintf(`{"app":%q}`, a.id)); err != nil {
		return err
	}
	if s.last.IsError {
		return fmt.Errorf("computer_list_windows of %s: %+v", name, s.last)
	}
	ps := s.newPrompts()
	if len(ps) != 1 || ps[0].Tool != computer.ToolListWindows || ps[0].Subject == nil || ps[0].Subject.App != a.identity {
		return fmt.Errorf("listing %s's windows asked %+v, want one approval for %s", name, ps, a.identity)
	}
	id, _, ok := strings.Cut(strings.TrimSpace(s.last.Text), ":")
	if !ok || id == "" {
		return fmt.Errorf("no window in %s's listing %q", name, s.last.Text)
	}
	if s.windows == nil {
		s.windows = map[string]string{}
	}
	s.windows[name] = id
	return nil
}

func (s *cuaState) grantOnly(name string) error {
	a, err := s.app(name)
	if err != nil {
		return err
	}
	gs := s.grants.List(cuaSession)
	if len(gs) != 1 {
		return fmt.Errorf("the session holds grants %+v, want exactly one for %s", gs, a.identity)
	}
	g := gs[0].Subject
	if g.Kind != approval.ScopeApplication || g.Provider != computermcp.CuaDriver.Name || g.App != a.identity {
		return fmt.Errorf("the session's grant is %+v, want application %s:%s", g, computermcp.CuaDriver.Name, a.identity)
	}
	return nil
}

func (s *cuaState) clickIn(name string) error {
	a, err := s.app(name)
	if err != nil {
		return err
	}
	w, err := s.window(name)
	if err != nil {
		return err
	}
	s.approver.script(human.Answer{Outcome: human.OutcomeDenied, Text: "not the terminal"})
	return s.call(computer.ToolClick, fmt.Sprintf(`{"app":%q,"window":%q,"x":1,"y":1}`, a.id, w))
}

func (s *cuaState) refusedWith(code, stage string) error {
	r := s.last
	if !r.IsError || string(r.Code) != code || string(r.Stage) != stage {
		return fmt.Errorf("the click settled %+v, want refused with %s at stage %s", r, code, stage)
	}
	if r.Approval != string(approval.OutcomeRejected) || r.Grant != "" {
		return fmt.Errorf("the click's approval is %q with grant %q, want rejected and no grant spent", r.Approval, r.Grant)
	}
	return nil
}

func (s *cuaState) offered(identity string) error {
	ps := s.newPrompts()
	if len(ps) != 1 {
		return fmt.Errorf("the click delivered %d approvals %+v, want one", len(ps), ps)
	}
	p := ps[0]
	if p.Tool != computer.ToolClick || p.Subject == nil {
		return fmt.Errorf("the approval offered is %+v, want one for computer_click naming its application", p)
	}
	want := approval.Subject{Kind: approval.ScopeApplication, Provider: computermcp.CuaDriver.Name, App: identity}
	if got := *p.Subject; got.Kind != want.Kind || got.Provider != want.Provider || got.App != want.App {
		return fmt.Errorf("the approval's subject is %+v, want %+v", got, want)
	}
	if !approval.Grantable(p.Kind, p.Subject) {
		return fmt.Errorf("the approval for %s offers no session choice: %+v", identity, p)
	}
	return nil
}

func (s *cuaState) noClickReached() error {
	if calls := s.wire.toolCalls(s.wireSeen); len(calls) != 0 {
		return fmt.Errorf("the refused click reached the driver: %+v", calls)
	}
	return nil
}

func (s *cuaState) crossWindowRefused(appName, windowOf, code string) error {
	a, err := s.app(appName)
	if err != nil {
		return err
	}
	w, err := s.window(windowOf)
	if err != nil {
		return err
	}
	if err := s.call(computer.ToolClick, fmt.Sprintf(`{"app":%q,"window":%q,"x":1,"y":1}`, a.id, w)); err != nil {
		return err
	}
	r := s.last
	if !r.IsError || string(r.Code) != code || r.Stage != tools.StageGuards {
		return fmt.Errorf("a click naming %s in %s's window settled %+v, want %s at the guards", appName, windowOf, r, code)
	}
	if ps := s.newPrompts(); len(ps) != 0 {
		return fmt.Errorf("a click naming %s in %s's window asked %+v, want no approval", appName, windowOf, ps)
	}
	return s.noClickReached()
}

func (s *cuaState) clickOnGrant(name string) error {
	a, err := s.app(name)
	if err != nil {
		return err
	}
	w, err := s.window(name)
	if err != nil {
		return err
	}
	gs := s.grants.List(cuaSession)
	if len(gs) != 1 {
		return fmt.Errorf("the session holds grants %+v, want one", gs)
	}
	if err := s.call(computer.ToolClick, fmt.Sprintf(`{"app":%q,"window":%q,"x":1,"y":1}`, a.id, w)); err != nil {
		return err
	}
	r := s.last
	if r.IsError || r.Approval != string(approval.OutcomeAllowedByGrant) || r.Grant != gs[0].ID {
		return fmt.Errorf("the click in %s settled %+v, want delivered on grant %s", name, r, gs[0].ID)
	}
	if ps := s.newPrompts(); len(ps) != 0 {
		return fmt.Errorf("the click in %s on its grant asked %+v, want no approval", name, ps)
	}
	calls := s.wire.toolCalls(s.wireSeen)
	if len(calls) != 1 || calls[0].Tool != "click" || fmt.Sprint(calls[0].Args["pid"]) != a.id || fmt.Sprint(calls[0].Args["window_id"]) != w {
		return fmt.Errorf("the driver got %+v, want one click on pid %s window %s", calls, a.id, w)
	}
	return nil
}

// dispose stops following the driver, releases the seam's slot (which closes
// the adapter and stops the driver) and confirms no driver stays listed.
func (s *cuaState) dispose() error {
	var errs []error
	if s.cancel != nil {
		s.cancel()
		select {
		case <-s.done:
		case <-time.After(30 * time.Second):
			errs = append(errs, errors.New("the adapter did not stop following the driver"))
		}
	}
	if s.release != nil {
		s.release()
		if st := s.seam.Status(); st.Reason != computer.NoProvider {
			errs = append(errs, fmt.Errorf("the computer slot is still held after its release: %s", st.Reason))
		}
	}
	if s.fleet != nil {
		if n := s.fleet.Names(); len(n) != 0 {
			errs = append(errs, fmt.Errorf("the driver is still listed after the release: %v", n))
		}
	}
	if s.view != nil {
		s.view.Release()
	}
	if s.root != nil {
		s.root.Dispose()
	}
	return errors.Join(errs...)
}

// ---- the step trace Forge reads ----

const cuaFeature = "browser_use_computer_use_and_voice_cua_computer_use_adapter.feature"

// cuaKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var cuaKW map[string][]string

func cuaKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(cuaFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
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
	return m, nil
}

type cuaTraced struct {
	id, text string
	done     bool
}

// cuaTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type cuaTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []cuaTraced
	start   time.Time
	failed  bool
}

func (tr *cuaTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = cuaTrace{name: sc.Name, ids: map[string]int{}}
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
		if i, ok := tr.ids[st.Id]; ok && i < len(cuaKW[tr.name]) {
			kw = cuaKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, cuaTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			// godog already failed the scenario on its step.
			return c, nil
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := cuaKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_browser_use_computer_use_and_voice_cua_computer_use_adapter(ctx *godog.ScenarioContext) {
	// godog calls the initializer once per scenario: each gets its own state.
	s := &cuaState{}
	(&cuaTrace{}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		if err := s.dispose(); err != nil {
			return c, fmt.Errorf("cleanup: %w", err)
		}
		return c, nil
	})

	ctx.Step(`^stubmcp serves the computer recipe without "([^"]*)" over stdio$`, s.stubWithout)
	ctx.Step(`^stubmcp serves the full computer recipe over stdio$`, s.stubFull)
	ctx.Step(`^the operator allows the sensitive target "([^"]*)"$`, s.allowSensitive)
	ctx.Step(`^the computer provider starts$`, s.providerStarts)
	ctx.Step(`^the computer status is "([^"]*)"$`, s.statusIs)
	ctx.Step(`^the status message names "([^"]*)"$`, s.statusNames)
	ctx.Step(`^the driver process was started, then stopped, and no tool was called on it$`, s.driverStartedThenStopped)
	ctx.Step(`^the model's computer_list_apps call fails with "([^"]*)" naming "([^"]*)"$`, s.listAppsFails)
	ctx.Step(`^the model has listed the running apps$`, s.listedApps)
	ctx.Step(`^the person allows app "([^"]*)" for the session when its windows are listed$`, func(name string) error {
		return s.allowWindows(name, human.OutcomeAllowedSession)
	})
	ctx.Step(`^the person allows app "([^"]*)" once when its windows are listed$`, func(name string) error {
		return s.allowWindows(name, human.OutcomeAllowedOnce)
	})
	ctx.Step(`^the session holds a grant for app "([^"]*)" only$`, s.grantOnly)
	ctx.Step(`^the model clicks in app "([^"]*)"$`, s.clickIn)
	ctx.Step(`^the call is refused with "([^"]*)" at the (\w+) stage$`, s.refusedWith)
	ctx.Step(`^an approval for app "([^"]*)" was offered with a session choice$`, s.offered)
	ctx.Step(`^no click reached the driver$`, s.noClickReached)
	ctx.Step(`^a click naming app "([^"]*)" in the window of app "([^"]*)" is refused as "([^"]*)" before any approval$`, s.crossWindowRefused)
	ctx.Step(`^the model's click in app "([^"]*)" runs on the grant with no approval asked$`, s.clickOnGrant)
}

func TestE2E_browser_use_computer_use_and_voice_cua_computer_use_adapter(t *testing.T) {
	cuaOuterT = t
	var err error
	if cuaKW, err = cuaKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "browser_use_computer_use_and_voice_cua_computer_use_adapter",
		ScenarioInitializer: InitializeScenario_browser_use_computer_use_and_voice_cua_computer_use_adapter,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{cuaFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Cua computer-use adapter scenarios failed")
	}
}
