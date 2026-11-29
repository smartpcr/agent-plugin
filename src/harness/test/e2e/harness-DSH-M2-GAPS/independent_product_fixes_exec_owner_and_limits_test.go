//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	shellenv "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/env"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/pwsh"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// eolStageEnv marks this e2e binary re-executed by the local sandbox seam as
// the launch stage of the real-host scenario's command; it gates the stage so
// other suites sharing this package are not pre-empted.
const eolStageEnv = "EOLE2E_STAGE"

func init() {
	if os.Getenv(eolStageEnv) != "1" {
		return
	}
	if code, ok := launch.ServeIfAsked(os.Args[1:], os.Stderr); ok {
		os.Exit(code)
	}
}

type eolDirs struct{ root string }

func (d eolDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d eolDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d eolDirs) Path() (string, error) { return d.root, nil }
func (d eolDirs) Root() (string, error) { return d.root, nil }

func eolEnv() shellexec.Environment {
	return &shellenv.Builder{Registry: shellenv.NewRegistry(shellenv.Builtins{})}
}

// eolFakeTree stands in for subprocess.Start (shellexec.Options.Start): it
// records each Spec, writes "hi" to the command's stdout, exits 0 and reports
// the configured owner and limits. No OS process starts.
type eolFakeTree struct {
	owner subprocess.Owner
	lim   subprocess.LimitsReport

	mu    sync.Mutex
	specs []subprocess.Spec
}

func (f *eolFakeTree) start(_ context.Context, s subprocess.Spec) (shellexec.Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs = append(f.specs, s)
	return &eolFakeProc{tree: f, spec: s}, nil
}

type eolFakeProc struct {
	tree *eolFakeTree
	spec subprocess.Spec
}

func (p *eolFakeProc) Wait() error {
	if p.spec.Stdout != nil {
		_, _ = io.WriteString(p.spec.Stdout, "hi\n")
	}
	for _, w := range []subprocess.OutputMode{p.spec.Stdout, p.spec.Stderr} {
		if c, ok := w.(io.Closer); ok {
			_ = c.Close()
		}
	}
	return nil
}
func (*eolFakeProc) ExitCode() int { return 0 }
func (*eolFakeProc) Confinement() sandbox.Confinement {
	return sandbox.Confinement{State: sandbox.StateUnconfined, Backend: sandbox.BackendNone}
}
func (*eolFakeProc) StopTree(context.Context, time.Duration) error { return nil }
func (p *eolFakeProc) Owner() subprocess.Owner                     { return p.tree.owner }
func (p *eolFakeProc) Limits() subprocess.LimitsReport             { return p.tree.lim }

// eolWorld is the state of one scenario.
type eolWorld struct {
	cleanups []func()

	res      shellexec.Resources
	tree     *eolFakeTree
	sandbox  *local.Service
	outcome  shellexec.Outcome
	validErr error

	result htools.Result
	logged string
	value  shelltools.Result
}

func (w *eolWorld) defer_(f func()) { w.cleanups = append(w.cleanups, f) }

func (w *eolWorld) cleanup() {
	for i := len(w.cleanups) - 1; i >= 0; i-- {
		w.cleanups[i]()
	}
	w.cleanups = nil
}

func (w *eolWorld) tempDir(prefix string) (string, error) {
	d, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", err
	}
	w.defer_(func() { _ = os.RemoveAll(d) })
	return d, nil
}

func (w *eolWorld) localSandbox() (sandbox.Service, error) {
	if w.sandbox != nil {
		return w.sandbox, nil
	}
	s, err := local.New(context.Background(), local.Config{}, nil)
	if err != nil {
		return nil, fmt.Errorf("the sandbox seam: %w", err)
	}
	w.sandbox = s
	w.defer_(func() { _ = s.Close() })
	return s, nil
}

// parseResources decodes the feature's resources literal through the
// dialect's Config, so the `resources` JSON tags are what is exercised.
func (w *eolWorld) parseResources(doc string) error {
	var cfg bash.Config
	if err := json.Unmarshal([]byte(`{"resources":`+doc+`}`), &cfg); err != nil {
		return fmt.Errorf("resources %s: %w", doc, err)
	}
	w.res = cfg.Resources
	return nil
}

// --- Scenario: configured resources reach the spawn spec ---

func (w *eolWorld) aBashConfigWithResourcesAndTheFake(doc string) error {
	if err := w.parseResources(doc); err != nil {
		return err
	}
	w.tree = &eolFakeTree{
		owner: subprocess.Owner{Kind: subprocess.JobObject, Exact: true},
		lim:   subprocess.LimitsReport{State: subprocess.LimitsNone},
	}
	return nil
}

func (w *eolWorld) theExecutorStartsACommand() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	sb, err := w.localSandbox()
	if err != nil {
		return err
	}
	e, err := bash.New(bash.Config{Path: exe, Resources: w.res}, shellexec.LocalHost(os.Environ()),
		shellexec.Options{Sandbox: sb, Env: eolEnv(), Start: w.tree.start})
	if err != nil {
		return fmt.Errorf("bash executor: %w", err)
	}
	if got := e.Limits().Resources; got != w.res {
		return fmt.Errorf("the executor's resources = %+v, want %+v", got, w.res)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	x, err := e.Start(ctx, shellexec.Request{Command: "echo hi", Policy: sandboxtest.Policy(sandbox.DangerFullAccess)})
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	o, err := x.Wait(ctx)
	if err != nil {
		return fmt.Errorf("wait: %w", err)
	}
	if o.Kind == shellexec.Failed {
		return fmt.Errorf("the run failed: %v", o.Err)
	}
	w.outcome = o
	return nil
}

func (w *eolWorld) theSpecHasLimits(memory int64, processes int) error {
	specs := w.tree.specs
	if len(specs) != 1 {
		return fmt.Errorf("the fake was started %d times, want 1", len(specs))
	}
	want := subprocess.Limits{MemoryBytes: memory, Processes: processes}
	if specs[0].Limits != want {
		return fmt.Errorf("Spec.Limits = %+v, want %+v", specs[0].Limits, want)
	}
	if want == (subprocess.Limits{}) && specs[0].Limits != (subprocess.Limits{}) {
		return fmt.Errorf("a zero resources gave a non-zero Limits %+v", specs[0].Limits)
	}
	return nil
}

func (w *eolWorld) theOutcomeEchoesResources() error {
	if w.outcome.Resources != w.res {
		return fmt.Errorf("Outcome.Resources = %+v, want %+v", w.outcome.Resources, w.res)
	}
	if w.outcome.Owner != w.tree.owner || w.outcome.Limits != w.tree.lim {
		return fmt.Errorf("Outcome owner %+v limits %+v, want the tree's %+v %+v", w.outcome.Owner, w.outcome.Limits, w.tree.owner, w.tree.lim)
	}
	return nil
}

// --- Scenario: negative resources refused ---

func (w *eolWorld) aBashConfigWithResources(doc string) error { return w.parseResources(doc) }

func (w *eolWorld) limitsValidateRuns() error {
	w.validErr = bash.Config{Resources: w.res}.Limits().Validate()
	return nil
}

func eolHasReason(err error, reason string) error {
	if err == nil {
		return fmt.Errorf("no error, want %s", reason)
	}
	if !herr.Has(err, herr.Reason(reason)) {
		r, _ := herr.ReasonOf(err)
		return fmt.Errorf("error %v has reason %q, want %s", err, r, reason)
	}
	return nil
}

func (w *eolWorld) itFailsWith(reason string) error {
	if err := eolHasReason(w.validErr, reason); err != nil {
		return err
	}
	if err := eolHasReason(w.res.Validate(), reason); err != nil {
		return fmt.Errorf("Resources.Validate: %w", err)
	}
	return nil
}

func (w *eolWorld) buildingExecutorsFails(reason string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	h := shellexec.LocalHost(os.Environ())
	opts := shellexec.Options{Env: eolEnv()}
	if _, err := bash.New(bash.Config{Path: exe, Resources: w.res}, h, opts); eolHasReason(err, reason) != nil {
		return fmt.Errorf("bash.New: %w", eolHasReason(err, reason))
	}
	if _, err := pwsh.New(pwsh.Config{Path: exe, Resources: w.res}, h, opts); eolHasReason(err, reason) != nil {
		return fmt.Errorf("pwsh.New: %w", eolHasReason(err, reason))
	}
	return nil
}

// --- Scenario: result reports owner and limits per rung ---

func (w *eolWorld) theFakeReporting(owner, state string) error {
	o := subprocess.Owner{Kind: subprocess.OwnerKind(owner)}
	switch o.Kind {
	case subprocess.JobObject, subprocess.ControlGroup:
		o.Exact = true
	case subprocess.ProcessGroup:
		o.Fallback = "no delegated control group"
	default:
		return fmt.Errorf("unknown owner kind %q", owner)
	}
	lim := subprocess.LimitsReport{State: subprocess.LimitsState(state)}
	switch lim.State {
	case subprocess.LimitsNone:
	case subprocess.LimitsEnforced:
		lim.Detail = "memory=268435456, processes=64"
	case subprocess.LimitsPartial:
		lim.Detail = "memory.max=268435456; pids not delegated"
	case subprocess.LimitsUnavailable:
		lim.Detail = "the process-group rung applies no limits"
	default:
		return fmt.Errorf("unknown limits state %q", state)
	}
	w.tree = &eolFakeTree{owner: o, lim: lim}
	return nil
}

func (w *eolWorld) theDialectConfiguredWith(doc string) error { return w.parseResources(doc) }

func (w *eolWorld) theToolBuildsItsResult(tool string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	sb, err := w.localSandbox()
	if err != nil {
		return err
	}
	h := shellexec.LocalHost(os.Environ())
	opts := shellexec.Options{Sandbox: sb, Env: eolEnv(), Start: w.tree.start}
	var e *shellexec.Executor
	var name string
	switch tool {
	case "bash":
		e, err = bash.New(bash.Config{Path: exe, Resources: w.res}, h, opts)
		name = shelltools.BashName
	case "pwsh":
		e, err = pwsh.New(pwsh.Config{Path: exe, Resources: w.res}, h, opts)
		name = shelltools.PwshName
	default:
		return fmt.Errorf("unknown tool %q", tool)
	}
	if err != nil {
		return fmt.Errorf("%s executor: %w", tool, err)
	}
	if err := w.runTool(e, name, "echo hi"); err != nil {
		return err
	}
	if len(w.tree.specs) != 1 || w.tree.specs[0].Limits != w.res.Spec() {
		return fmt.Errorf("specs = %+v, want one with Limits %+v", w.tree.specs, w.res.Spec())
	}
	return nil
}

// textJSON is the first JSON value of the model's text.
func (w *eolWorld) textJSON() (map[string]any, error) {
	var m map[string]any
	if err := json.NewDecoder(strings.NewReader(w.result.Text)).Decode(&m); err != nil {
		return nil, fmt.Errorf("the text does not start with the result's JSON: %w (%s)", err, w.result.Text)
	}
	return m, nil
}

func eolField(m map[string]any, obj, key string) (any, error) {
	o, ok := m[obj].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the JSON has no %s object: %v", obj, m)
	}
	v, ok := o[key]
	if !ok {
		return nil, fmt.Errorf("the JSON %s has no %s: %v", obj, key, o)
	}
	return v, nil
}

func (w *eolWorld) theJSONOwnerKindIs(kind string) error {
	m, err := w.textJSON()
	if err != nil {
		return err
	}
	v, err := eolField(m, "owner", "kind")
	if err != nil {
		return err
	}
	if v != kind || w.value.Owner.Kind != kind {
		return fmt.Errorf("owner.kind = %v (value %q), want %q", v, w.value.Owner.Kind, kind)
	}
	if w.value.Owner.Exact != w.tree.owner.Exact || w.value.Owner.Fallback != w.tree.owner.Fallback {
		return fmt.Errorf("owner = %+v, want exact %v fallback %q", w.value.Owner, w.tree.owner.Exact, w.tree.owner.Fallback)
	}
	if !strings.Contains(w.logged, fmt.Sprintf(`\"owner\":{\"kind\":\"%s\"`, kind)) {
		return fmt.Errorf("the logged tool/result lacks owner.kind %s: %s", kind, w.logged)
	}
	return nil
}

func (w *eolWorld) theJSONLimitsStateIs(state string) error {
	m, err := w.textJSON()
	if err != nil {
		return err
	}
	for key, want := range map[string]any{"state": state, "memoryBytes": float64(w.res.MemoryBytes), "processes": float64(w.res.Processes)} {
		v, err := eolField(m, "limits", key)
		if err != nil {
			return err
		}
		if v != want {
			return fmt.Errorf("limits.%s = %v, want %v", key, v, want)
		}
	}
	want := shelltools.ResultLimits{State: state, Detail: w.tree.lim.Detail, MemoryBytes: w.res.MemoryBytes, Processes: w.res.Processes}
	if w.value.Limits != want {
		return fmt.Errorf("limits = %+v, want %+v", w.value.Limits, want)
	}
	return nil
}

func (w *eolWorld) theTextHasLines(owner, limits, confinement string) error {
	raw, err := json.Marshal(w.value)
	if err != nil {
		return err
	}
	tail := fmt.Sprintf("\n%s %s\n%s\n%s", confinement, w.value.Confinement.State, owner, limits)
	if w.result.Text != string(raw)+tail {
		return fmt.Errorf("text = %q, want the JSON then %q", w.result.Text, tail)
	}
	return nil
}

// --- Scenario: real owner rung on the gate host ---

func (w *eolWorld) aRealShellOnTheGateHost(doc string) error {
	if err := w.parseResources(doc); err != nil {
		return err
	}
	old, had := os.LookupEnv(eolStageEnv)
	w.defer_(func() {
		if had {
			_ = os.Setenv(eolStageEnv, old)
		} else {
			_ = os.Unsetenv(eolStageEnv)
		}
	})
	return os.Setenv(eolStageEnv, "1")
}

func (w *eolWorld) theCommandFinishes() error {
	sb, err := w.localSandbox()
	if err != nil {
		return err
	}
	h := shellexec.LocalHost(os.Environ())
	opts := shellexec.Options{Sandbox: sb, Env: eolEnv()}
	var (
		e             *shellexec.Executor
		name, command string
	)
	if runtime.GOOS == "windows" {
		p, ferr := pwsh.Find("", false, h)
		if ferr != nil {
			return fmt.Errorf("pwsh is required on a Windows gate host: %w", ferr)
		}
		e, err = pwsh.New(pwsh.Config{Path: p.Path, Timeout: 60 * time.Second, Resources: w.res}, h, opts)
		name, command = shelltools.PwshName, "Write-Output hi"
	} else {
		if _, ferr := bash.Find("", h); ferr != nil {
			return fmt.Errorf("bash is required on a %s gate host: %w", runtime.GOOS, ferr)
		}
		e, err = bash.New(bash.Config{Timeout: 60 * time.Second, Resources: w.res}, h, opts)
		name, command = shelltools.BashName, "echo hi"
	}
	if err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	return w.runTool(e, name, command)
}

func (w *eolWorld) theResultReportsTheHostRung() error {
	out := w.value
	if out.Outcome != string(shellexec.Exited) || out.ExitCode != 0 || !strings.Contains(out.Stdout.Tail, "hi") {
		return fmt.Errorf("the real command did not run cleanly: %+v", out)
	}
	if out.Limits.MemoryBytes != w.res.MemoryBytes || out.Limits.Processes != w.res.Processes {
		return fmt.Errorf("limits = %+v, want the caps %+v echoed", out.Limits, w.res)
	}
	switch kind := shelltools.OwnerKind(subprocess.TreeOwner().Kind); {
	case runtime.GOOS == "windows":
		if out.Owner.Kind != shelltools.OwnerJobObject || !out.Owner.Exact || out.Limits.State != string(subprocess.LimitsEnforced) {
			return fmt.Errorf("owner %+v, limits %+v; want an exact job-object with the caps enforced", out.Owner, out.Limits)
		}
	case kind == shelltools.OwnerCgroup:
		if out.Owner.Kind != kind || !out.Owner.Exact ||
			(out.Limits.State != string(subprocess.LimitsEnforced) && out.Limits.State != string(subprocess.LimitsPartial)) {
			return fmt.Errorf("owner %+v, limits %+v; want an exact cgroup that took the caps", out.Owner, out.Limits)
		}
	default:
		if out.Owner.Kind != shelltools.OwnerProcessGroup || out.Owner.Exact || out.Limits.State != string(subprocess.LimitsUnavailable) {
			return fmt.Errorf("owner %+v, limits %+v; want the process group with the caps unavailable", out.Owner, out.Limits)
		}
	}
	return nil
}

func (w *eolWorld) theTextEndsWithOwnerAndLimits() error {
	want := fmt.Sprintf("\nconfinement: %s\nowner: %s\nlimits: %s", w.value.Confinement.State, w.value.Owner.Kind, w.value.Limits.State)
	if !strings.HasSuffix(w.result.Text, want) {
		return fmt.Errorf("the model's text lacks %q: %s", want, w.result.Text)
	}
	for _, s := range []string{
		fmt.Sprintf(`\"owner\":{\"kind\":\"%s\"`, w.value.Owner.Kind),
		fmt.Sprintf(`\"limits\":{\"state\":\"%s\"`, w.value.Limits.State),
	} {
		if !strings.Contains(w.logged, s) {
			return fmt.Errorf("the logged result lacks %s: %s", s, w.logged)
		}
	}
	return nil
}

// runTool mounts the shell tools over e in the real tool pipeline, runs one
// call in a fresh session step of a real SQLite log, and keeps its result and
// the raw tool/result event logged for it.
func (w *eolWorld) runTool(e *shellexec.Executor, name, command string) error {
	shells := shellexec.NewRegistry()
	if _, err := shells.Register(e); err != nil {
		return err
	}
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	w.defer_(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		return fmt.Errorf("session scope: %w", err)
	}
	var tab scope.Table
	g, err := root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) error {
		var err error
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		return fmt.Errorf("scope table: %w", err)
	}
	svc := core.NewWith(root, tab, core.Config{Checkpoint: checkpoint.Default{}})
	hd, err := w.tempDir("eol-home-")
	if err != nil {
		return err
	}
	l := home.New(hd)
	if err := home.Ensure(l); err != nil {
		return err
	}
	st, err := sqlite.OpenHome(ctx, l)
	if err != nil {
		return fmt.Errorf("session store: %w", err)
	}
	w.defer_(func() { _ = st.Close(context.Background()) })
	wdir, err := w.tempDir("eol-wd-")
	if err != nil {
		return err
	}
	wd := eolDirs{wdir}
	deps := shelltools.Deps{Shells: shells, Resolver: &sandboxtest.Resolver{Default: sandbox.DangerFullAccess, Workdir: wd}, Workdir: wd}
	if _, err := shelltools.Mount(root, svc, deps, shelltools.OneShotConfig{}); err != nil {
		return fmt.Errorf("mount the shell tools: %w", err)
	}

	raw, err := json.Marshal(map[string]any{"command": command, "description": "e2e probe"})
	if err != nil {
		return err
	}
	id := session.ID("s-eol-e2e")
	c := htools.CallRequest{ID: "c1", Name: name, Arguments: string(raw)}
	hdl, err := session.NewService(root, st, session.Config{}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: string(id)}})
	if err != nil {
		return fmt.Errorf("create the session: %w", err)
	}
	w.defer_(func() { _ = hdl.Close(context.Background()) })
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err != nil {
		return err
	}
	asked, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ToolUseBlock(c.ID, c.Name, json.RawMessage(c.Arguments)))
	if err != nil {
		return err
	}
	for _, mk := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}) },
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
		},
		func() (event.Draft, error) {
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked})
		},
	} {
		d, err := mk()
		if err != nil {
			return err
		}
		if _, err := hdl.Append(ctx, d); err != nil {
			return fmt.Errorf("append the step: %w", err)
		}
	}
	v, err := svc.Resolve(ctx, htools.Target{Agent: agent.Ref{Session: id, Incarnation: 1}})
	if err != nil {
		return fmt.Errorf("resolve the tool view: %w", err)
	}
	defer v.Release()
	bctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	res, err := svc.ExecuteBatch(bctx, htools.Batch{View: v, Log: hdl, Calls: []htools.CallRequest{c}})
	if err != nil {
		return fmt.Errorf("ExecuteBatch: %w", err)
	}
	if len(res.Results) != 1 {
		return fmt.Errorf("the batch returned %d results, want 1", len(res.Results))
	}
	w.result = res.Results[0]
	if w.result.IsError {
		return fmt.Errorf("the %s tool failed: %s (%s)", name, w.result.Text, w.result.Code)
	}
	r, ok := w.result.Value.(shelltools.Result)
	if !ok {
		return fmt.Errorf("the result value is %T, want shelltools.Result", w.result.Value)
	}
	w.value = r
	evs, err := hdl.Read(ctx, 0, 0)
	if err != nil {
		return fmt.Errorf("read the log: %w", err)
	}
	for _, ev := range evs {
		if ev.Type() == "tool/result" {
			w.logged = ev.Raw()
			return nil
		}
	}
	return errors.New("no tool/result event was logged for the call")
}

func InitializeScenario_independent_product_fixes_exec_owner_and_limits(ctx *godog.ScenarioContext) {
	w := &eolWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = eolWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		w.cleanup()
		return c, nil
	})
	ctx.Step(`^a bash\.Config with resources (\{.*\}) and the fake process$`, w.aBashConfigWithResourcesAndTheFake)
	ctx.Step(`^the executor starts a command$`, w.theExecutorStartsACommand)
	ctx.Step(`^the subprocess\.Spec the fake receives has Limits MemoryBytes (\d+) and Processes (\d+)$`, w.theSpecHasLimits)
	ctx.Step(`^the outcome echoes the requested resources$`, w.theOutcomeEchoesResources)

	ctx.Step(`^a bash\.Config with resources (\{.*\})$`, w.aBashConfigWithResources)
	ctx.Step(`^Limits\.Validate runs$`, w.limitsValidateRuns)
	ctx.Step(`^it fails with "([^"]*)"$`, w.itFailsWith)
	ctx.Step(`^building the bash and pwsh executors from that config fails with "([^"]*)"$`, w.buildingExecutorsFails)

	ctx.Step(`^the fake process reporting owner "([^"]*)" and limits state "([^"]*)"$`, w.theFakeReporting)
	ctx.Step(`^the dialect configured with resources (\{.*\})$`, w.theDialectConfiguredWith)
	ctx.Step(`^the (bash|pwsh) tool builds its result through the tool pipeline$`, w.theToolBuildsItsResult)
	ctx.Step(`^the JSON owner\.kind is "([^"]*)"$`, w.theJSONOwnerKindIs)
	ctx.Step(`^the JSON limits\.state is "([^"]*)" with the requested values$`, w.theJSONLimitsStateIs)
	ctx.Step(`^the text has "([^"]*)" and "([^"]*)" lines after "([^"]*)"$`, w.theTextHasLines)

	ctx.Step(`^a real shell on the gate host started through world/subprocess with resources (\{.*\})$`, w.aRealShellOnTheGateHost)
	ctx.Step(`^the command finishes$`, w.theCommandFinishes)
	ctx.Step(`^the result reports the gate host's owner rung and limit state$`, w.theResultReportsTheHostRung)
	ctx.Step(`^the text ends with the owner and limits lines$`, w.theTextEndsWithOwnerAndLimits)
}

func TestE2E_independent_product_fixes_exec_owner_and_limits(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_independent_product_fixes_exec_owner_and_limits,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"independent_product_fixes_exec_owner_and_limits.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the exec owner and limits scenarios failed")
	}
}
