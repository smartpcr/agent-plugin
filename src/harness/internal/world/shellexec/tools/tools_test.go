package tools_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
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

var bg = context.Background()

func TestMain(m *testing.M) {
	if code, ok := launch.ServeIfAsked(os.Args[1:], os.Stderr); ok {
		os.Exit(code)
	}
	handleCtrlC()
	os.Exit(dshbin.Run(m))
}

// dirs is every session's working directory.
type dirs struct{ root string }

func (d dirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d dirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d dirs) Path() (string, error) { return d.root, nil }
func (d dirs) Root() (string, error) { return d.root, nil }

// countingSeam is a sandbox seam that counts the plans asked of it and grants
// none: a command that reaches it is a command the tool tried to start.
type countingSeam struct{ prepared atomic.Int32 }

func (*countingSeam) Describe(context.Context) []sandbox.Status { return nil }
func (*countingSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *countingSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	s.prepared.Add(1)
	return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "the counting seam grants no plan")
}

// fakeShell is a bash dialect whose program is the test binary; it is never
// started by the tests that use it.
type fakeShell struct{ path string }

func (*fakeShell) Dialect() shellexec.Dialect { return shellexec.Bash }
func (s *fakeShell) Program() shellexec.Program {
	return shellexec.Program{Path: s.path, Edition: "fake", Source: shellexec.SourceConfig}
}
func (*fakeShell) Limits() shellexec.Limits { return shellexec.Limits{} }
func (s *fakeShell) Argv(command string, _ func() (string, error)) ([]string, error) {
	return []string{s.path, command}, nil
}
func (*fakeShell) Defaults() []string { return nil }
func (*fakeShell) Unset() []string    { return nil }

func builder() shellexec.Environment {
	return &shellenv.Builder{Registry: shellenv.NewRegistry(shellenv.Builtins{})}
}

// rig is the real tool pipeline with the shell tools mounted, and a SQLite
// session log in a temp home.
type rig struct {
	t       *testing.T
	root    *cordis.Context
	svc     htools.Service
	st      *sqlite.Store
	logs    *cordis.MemoryExporter
	handles []session.Handle
	last    []string // the last run's session events, each "type raw"
	n       int
}

func newRig(t *testing.T, shells *shellexec.Registry, mode sandbox.Mode) *rig {
	t.Helper()
	return newRigMounted(t, shells, mode, func(root *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		_, err := shelltools.Mount(root, svc, deps, shelltools.OneShotConfig{})
		return err
	})
}

// newRigMounted is newRig with the tools registered by mount.
func newRigMounted(t *testing.T, shells *shellexec.Registry, mode sandbox.Mode, mount func(*cordis.Context, htools.Service, shelltools.Deps) error) *rig {
	t.Helper()
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	return newRigAt(t, l, shells, mode, mount)
}

// newRigAt is newRigMounted with its session store in the home l.
func newRigAt(t *testing.T, l home.Layout, shells *shellexec.Registry, mode sandbox.Mode, mount func(*cordis.Context, htools.Service, shelltools.Deps) error) *rig {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	logs := &cordis.MemoryExporter{}
	root.Loggers().AddExporter(logs)
	t.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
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
		t.Fatal(err)
	}
	svc := core.NewWith(root, tab, core.Config{Checkpoint: checkpoint.Default{}})
	st, err := sqlite.OpenHome(bg, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	wd := dirs{t.TempDir()}
	deps := shelltools.Deps{Shells: shells, Resolver: &sandboxtest.Resolver{Default: mode, Workdir: wd}, Workdir: wd}
	if err := mount(root, svc, deps); err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, root: root, svc: svc, st: st, logs: logs}
}

// run executes one call in a new session step and returns its result and the
// raw tool/result event the log holds for it.
func (r *rig) run(name string, args map[string]any) (htools.Result, string) {
	r.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		r.t.Fatal(err)
	}
	r.n++
	id := session.ID(fmt.Sprintf("s-shell-tools-%d", r.n))
	c := htools.CallRequest{ID: "c1", Name: name, Arguments: string(raw)}
	h := r.openStep(id, c)
	v, err := r.svc.Resolve(bg, htools.Target{Agent: agent.Ref{Session: id, Incarnation: 1}})
	if err != nil {
		r.t.Fatal(err)
	}
	defer v.Release()
	res, err := r.svc.ExecuteBatch(bg, htools.Batch{View: v, Log: h, Calls: []htools.CallRequest{c}})
	if err != nil {
		r.t.Fatal(err)
	}
	if len(res.Results) != 1 {
		r.t.Fatalf("%d results", len(res.Results))
	}
	evs, err := h.Read(bg, 0, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	r.last = r.last[:0]
	for _, ev := range evs {
		r.last = append(r.last, ev.Type()+" "+ev.Raw())
	}
	for _, ev := range evs {
		if ev.Type() == "tool/result" {
			return res.Results[0], ev.Raw()
		}
	}
	r.t.Fatal("no tool/result was logged")
	return htools.Result{}, ""
}

func (r *rig) openStep(id session.ID, c htools.CallRequest) session.Handle {
	r.t.Helper()
	h, err := session.NewService(r.root, r.st, session.Config{}).Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(id)}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = h.Close(context.Background()) })
	r.handles = append(r.handles, h)
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err != nil {
		r.t.Fatal(err)
	}
	asked, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ToolUseBlock(c.ID, c.Name, json.RawMessage(c.Arguments)))
	if err != nil {
		r.t.Fatal(err)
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
			r.t.Fatal(err)
		}
		if _, err := h.Append(bg, d); err != nil {
			r.t.Fatal(err)
		}
	}
	return h
}

// fakeRegistry mounts a bash executor over the counting seam.
func fakeRegistry(t *testing.T) (*shellexec.Registry, *countingSeam) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	seam := &countingSeam{}
	e, err := shellexec.New(&fakeShell{path: exe}, shellexec.Options{Sandbox: seam, Env: builder()})
	if err != nil {
		t.Fatal(err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	return reg, seam
}

// Scenario: Unknown argument rejected (TC-06b logic). Given a tool call with
// arguments {command, stdin}, When the tool validates input, Then it returns a
// validation error naming stdin and nothing is started. The environment is
// refused the same way: the model names neither.
//
//dsh:test DH-T-EXEC-15
func TestUnknownArgumentRejected(t *testing.T) {
	reg, seam := fakeRegistry(t)
	r := newRig(t, reg, sandbox.DangerFullAccess)
	for _, extra := range []string{"stdin", "env"} {
		res, logged := r.run(shelltools.BashName, map[string]any{"command": "echo hi", extra: "x"})
		if !res.IsError || res.Code != htools.CodeInvalidArguments {
			t.Fatalf("%s: result = %+v, want %s", extra, res, htools.CodeInvalidArguments)
		}
		if !strings.Contains(res.Text, extra) || !strings.Contains(logged, extra) {
			t.Fatalf("%s: the error does not name the argument: %q", extra, res.Text)
		}
	}
	if n := seam.prepared.Load(); n != 0 {
		t.Fatalf("the seam was asked for %d plans: a command was started", n)
	}
}

// TestArgumentsAreNamedOnly: the model-facing schema of both tools has exactly
// command, timeout, description and the two escalation arguments
// sandbox_permissions and justification (execution.md, the shell tools row),
// never stdin or env, and command is required.
//
//dsh:test DH-T-EXEC-15
func TestArgumentsAreNamedOnly(t *testing.T) {
	reg, _ := fakeRegistry(t)
	ds, err := shelltools.Declarations(shelltools.Deps{Shells: reg, Resolver: &sandboxtest.Resolver{}}, shelltools.OneShotConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range ds {
		names = append(names, d.Name())
		var doc struct {
			Properties           map[string]json.RawMessage `json:"properties"`
			Required             []string                   `json:"required"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
		}
		if err := json.Unmarshal(d.Schema().Parameters, &doc); err != nil {
			t.Fatal(err)
		}
		want := []string{"command", "timeout", "description", "sandbox_permissions", "justification"}
		ok := len(doc.Properties) == len(want)
		for _, p := range want {
			ok = ok && doc.Properties[p] != nil
		}
		if !ok {
			t.Fatalf("%s: properties = %v, want %v", d.Name(), doc.Properties, want)
		}
		if len(doc.Required) != 1 || doc.Required[0] != "command" {
			t.Fatalf("%s: required = %v, want [command]", d.Name(), doc.Required)
		}
	}
	if strings.Join(names, " ") != "bash pwsh" {
		t.Fatalf("tools = %v, want bash pwsh", names)
	}
}

// TestNoExecutorIsNotFound: pwsh with no pwsh executor mounted fails with
// shellexec/not-found and nothing is started.
func TestNoExecutorIsNotFound(t *testing.T) {
	reg, seam := fakeRegistry(t)
	r := newRig(t, reg, sandbox.DangerFullAccess)
	res, _ := r.run(shelltools.PwshName, map[string]any{"command": "Write-Output hi"})
	if !res.IsError || !strings.Contains(res.Text, string(shellexec.ReasonNotFound)) {
		t.Fatalf("result = %+v, want %s", res, shellexec.ReasonNotFound)
	}
	if n := seam.prepared.Load(); n != 0 {
		t.Fatalf("the seam was asked for %d plans", n)
	}
}

// TestRefusedPlanIsAnError: a command whose plan is refused never ran; the
// call fails with the seam's reason, not a result with an exit code.
func TestRefusedPlanIsAnError(t *testing.T) {
	reg, seam := fakeRegistry(t)
	r := newRig(t, reg, sandbox.WorkspaceWrite)
	res, logged := r.run(shelltools.BashName, map[string]any{"command": "echo hi"})
	if !res.IsError || !strings.Contains(res.Text, string(sandbox.CodeUnavailable)) {
		t.Fatalf("result = %+v, want %s", res, sandbox.CodeUnavailable)
	}
	if strings.Contains(logged, `"exit_code"`) {
		t.Fatalf("a command that never ran has an exit code: %s", logged)
	}
	if n := seam.prepared.Load(); n != 1 {
		t.Fatalf("the seam was asked for %d plans, want 1", n)
	}
}

// Scenario: Tool result carries confinement (TC-06b). Given the Linux lane and
// a danger-full-access layer, When the bash tool runs `true` through the tool
// pipeline, Then the logged result contains exit_code 0 and confinement.state
// Unconfined. The row fails, never skips, on Linux when bash is missing;
// elsewhere it runs when a bash is found.
//
//dsh:test DH-T-EXEC-15
func TestToolResultCarriesConfinement(t *testing.T) {
	h := shellexec.LocalHost(os.Environ())
	if _, err := bash.Find("", h); err != nil {
		if runtime.GOOS == "linux" {
			t.Fatalf("bash is required on the Linux lane: %v", err)
		}
		t.Skipf("no bash on this lane: %v", err)
	}
	s := localSandbox(t)
	e, err := bash.New(bash.Config{Timeout: 60 * time.Second}, h, shellexec.Options{Sandbox: s, Env: builder()})
	if err != nil {
		t.Fatal(err)
	}
	runReal(t, e, shelltools.BashName, []realCase{{"true", 0, ""}, {"echo hi; exit 3", 3, "hi"}})
}

// The pwsh tool on the Windows lane (TC-06b): Write-Output hi; exit 3 through
// the pipeline gives exit 3 and tail hi. The row fails, never skips, on
// Windows when PowerShell 7 is missing; elsewhere it runs when one is found.
//
//dsh:test DH-T-EXEC-15
func TestPwshToolThroughThePipeline(t *testing.T) {
	h := shellexec.LocalHost(os.Environ())
	p, err := pwsh.Find("", false, h)
	if err != nil {
		if runtime.GOOS == "windows" {
			t.Fatalf("pwsh is required on the Windows lane: %v", err)
		}
		t.Skipf("no pwsh on this lane: %v", err)
	}
	s := localSandbox(t)
	e, err := pwsh.New(pwsh.Config{Path: p.Path}, h, shellexec.Options{Sandbox: s, Env: builder()})
	if err != nil {
		t.Fatal(err)
	}
	runReal(t, e, shelltools.PwshName, []realCase{{"Write-Output hi; exit 3", 3, "hi"}})
}

// stageLaunchLimit is the launch limit of the sandbox service these tests share
// (localSandbox). It only bounds a stage that hangs: none of these tests is
// about how fast a stage starts. The stage here is this test binary started
// again, and it reports ready only once the binary has loaded and every package
// it links has initialised: 0.04-0.06 s on an idle host, 0.2-0.7 s under -race.
// During a full `go test -race ./...` on a busy host that start once outlasted
// the product's 5 s default (local.DefaultLaunchTimeout), and the first call of
// a persistent-shell test failed with "sandbox/launch-failed: wait for the
// stage: context deadline exceeded" before any shell ran. With this limit a
// start that is slow but alive is left to its caller's bound (the persistent
// tool allows 30 s for opening a shell), and a stage that never reports still
// fails its test within a minute.
const stageLaunchLimit = time.Minute

// localSandbox is a sandbox service with no confining backend, whose launch
// limit is stageLaunchLimit.
func localSandbox(t *testing.T) sandbox.Service {
	t.Helper()
	s, err := local.New(bg, local.Config{LaunchTimeout: stageLaunchLimit}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

type realCase struct {
	command string
	code    int
	tail    string
}

// runReal runs each case through the pipeline with e mounted under a
// danger-full-access policy and checks the structured and the logged result.
func runReal(t *testing.T, e *shellexec.Executor, name string, cases []realCase) {
	t.Helper()
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, reg, sandbox.DangerFullAccess)
	for _, c := range cases {
		res, logged := r.run(name, map[string]any{"command": c.command, "description": "probe"})
		if res.IsError {
			t.Fatalf("%q: %s", c.command, res.Text)
		}
		out, ok := res.Value.(shelltools.Result)
		if !ok {
			t.Fatalf("%q: value = %T", c.command, res.Value)
		}
		if out.Outcome != string(shellexec.Exited) || out.ExitCode != c.code || strings.TrimSpace(out.Stdout.Tail) != c.tail {
			t.Fatalf("%q: result = %+v, want exited %d with tail %q", c.command, out, c.code, c.tail)
		}
		if out.Confinement.State != string(sandbox.StateUnconfined) || out.Confinement.Backend != string(sandbox.BackendNone) ||
			out.Confinement.Mode != string(sandbox.DangerFullAccess) {
			t.Fatalf("%q: confinement = %+v, want unconfined under danger-full-access", c.command, out.Confinement)
		}
		for _, want := range []string{
			fmt.Sprintf(`\"exit_code\":%d`, c.code),
			`\"confinement\":{\"mode\":\"danger-full-access\",\"state\":\"unconfined\",\"backend\":\"none\"`,
		} {
			if !strings.Contains(logged, want) {
				t.Fatalf("%q: the logged result lacks %s: %s", c.command, want, logged)
			}
		}
	}
}

// TestTailIsBoundedWithSpill: a stream longer than the bound shows its last
// bytes, marked truncated, with its size; the whole stream's spill reference
// is carried when the executor saved one; and invalid bytes are repaired
// without lengthening the tail past the bound or cutting it.
//
//dsh:test DH-T-EXEC-15
func TestTailIsBoundedWithSpill(t *testing.T) {
	got := shelltools.StreamOf(subprocess.Collected{Tail: []byte("aaaa\u00e9bbb"), Written: 1 << 20}, 4)
	if got.Tail != "bbb" || !got.Truncated || got.Bytes != 1<<20 {
		t.Fatalf("stream = %+v, want tail bbb (cut on a whole character), truncated, 1 MiB", got)
	}
	got = shelltools.StreamOf(subprocess.Collected{Tail: []byte("ok"), Written: 9, Truncated: true, Spill: &event.Spill{Path: "s/x.txt", Bytes: 9}}, 10)
	if got.Tail != "ok" || !got.Truncated || got.Spill == nil || got.Spill.ID != "s/x.txt" || got.Spill.Bytes != 9 {
		t.Fatalf("stream = %+v, want the spill reference carried", got)
	}
	bad := []byte{0xff, 'a', 0xff}
	for _, c := range []struct {
		limit int
		tail  string
	}{
		{3, "?a?"},
		{6, "?a?"},
		{7, "\uFFFDa\uFFFD"},
	} {
		got = shelltools.StreamOf(subprocess.Collected{Tail: bad, Written: 3}, c.limit)
		if len(got.Tail) > c.limit || !utf8.ValidString(got.Tail) || got.Tail != c.tail || got.Truncated || !got.Replaced {
			t.Fatalf("limit %d: stream = %+v (%d bytes), want %q, whole, replaced", c.limit, got, len(got.Tail), c.tail)
		}
	}
	if got = shelltools.StreamOf(subprocess.Collected{Tail: []byte("ok"), Written: 2}, 2); got.Replaced {
		t.Fatalf("valid text marked replaced: %+v", got)
	}
}

// TestTimeoutIsCutBeforeConversion: a timeout in milliseconds too large for a
// time.Duration (one that would overflow negative, one that would wrap to a
// few microseconds, the largest int64) resolves to the executor's cap, not to
// a refusal or an instant timeout.
//
//dsh:test DH-T-EXEC-15
func TestTimeoutIsCutBeforeConversion(t *testing.T) {
	reg, _ := fakeRegistry(t)
	e, err := reg.Get(shellexec.Bash)
	if err != nil {
		t.Fatal(err)
	}
	lim := e.Limits()
	for _, ms := range []int64{lim.MaxTimeout.Milliseconds() + 1, 9223372036855, 18446744073710, math.MaxInt64} {
		d := shelltools.Budget(ms, lim)
		req, err := e.Resolve(shellexec.Request{Shell: shellexec.Bash, Command: "true", Timeout: d, Policy: sandboxtest.Policy(sandbox.DangerFullAccess)})
		if err != nil || req.Timeout != lim.MaxTimeout {
			t.Fatalf("timeout %d ms: budget %v resolved to %v, %v; want the cap %v", ms, d, req.Timeout, err, lim.MaxTimeout)
		}
	}
	if d := shelltools.Budget(1500, lim); d != 1500*time.Millisecond {
		t.Fatalf("budget(1500) = %v", d)
	}
	if d := shelltools.Budget(0, lim); d != 0 {
		t.Fatalf("budget(0) = %v, want 0 (the shell's default)", d)
	}
	if d := shelltools.Budget(-1, lim); d >= 0 {
		t.Fatalf("budget(-1) = %v, want negative for Resolve to refuse", d)
	}
}

// TestOutputPastTheRingIsSpilled: the tool shows what the executor's ring
// holds and cuts nothing more, from collector to result with a spill store
// mounted. Output that fits the ring is shown whole: 40 000 bytes under the
// default 64 000-byte ring (a regression for a tool bound of its own below
// the ring, which cut output nothing saved), and three non-UTF-8 bytes under a
// 3-byte ring, whose repair would lengthen them. Output past the ring is cut
// only where the collector spilled the whole stream.
//
//dsh:test DH-T-EXEC-15
func TestOutputPastTheRingIsSpilled(t *testing.T) {
	h := shellexec.LocalHost(os.Environ())
	if _, err := bash.Find("", h); err != nil {
		if runtime.GOOS == "linux" {
			t.Fatalf("bash is required on the Linux lane: %v", err)
		}
		t.Skipf("no bash on this lane: %v", err)
	}
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	as := func(n int) string { return fmt.Sprintf("head -c %d /dev/zero | tr '\\0' a", n) }
	for _, c := range []struct {
		ring     int // 0 is the default
		command  string
		bytes    int
		tail     string
		replaced bool
	}{
		{0, as(40_000), 40_000, strings.Repeat("a", 40_000), false},
		{0, as(70_000), 70_000, strings.Repeat("a", shellexec.DefaultTailBytes), false},
		{1000, as(900), 900, strings.Repeat("a", 900), false},
		{1000, as(1500), 1500, strings.Repeat("a", 1000), false},
		{3, `printf '\377a\377'`, 3, "?a?", true},
	} {
		e, err := bash.New(bash.Config{Timeout: 60 * time.Second, TailBytes: c.ring}, h,
			shellexec.Options{Sandbox: localSandbox(t), Env: builder(), Spill: sp})
		if err != nil {
			t.Fatal(err)
		}
		reg := shellexec.NewRegistry()
		if _, err := reg.Register(e); err != nil {
			t.Fatal(err)
		}
		ring := e.Limits().TailBytes
		res, _ := newRig(t, reg, sandbox.DangerFullAccess).run(shelltools.BashName, map[string]any{"command": c.command})
		if res.IsError {
			t.Fatalf("%q: %s", c.command, res.Text)
		}
		out := res.Value.(shelltools.Result).Stdout
		past := c.bytes > ring
		if out.Bytes != int64(c.bytes) || out.Tail != c.tail || out.Replaced != c.replaced || out.Truncated != past {
			t.Fatalf("%q under a %d-byte ring: bytes=%d tail %d bytes %q... truncated=%v replaced=%v; want %d bytes, the tail whole unless past the ring",
				c.command, ring, out.Bytes, len(out.Tail), out.Tail[:min(len(out.Tail), 8)], out.Truncated, out.Replaced, c.bytes)
		}
		if past != (out.Spill != nil) || past && out.Spill.Bytes != int64(c.bytes) {
			t.Fatalf("%q under a %d-byte ring: spill = %+v; want the whole stream spilled exactly when cut", c.command, ring, out.Spill)
		}
	}
}

// fakeTree stands in for subprocess.Start (shellexec.Options.Start): it records
// each Spec, writes "hi" to the command's stdout and exits 0, reporting owner
// and lim. No OS process runs.
type fakeTree struct {
	owner subprocess.Owner
	lim   subprocess.LimitsReport
	specs []subprocess.Spec
	// write, when set, replaces the "hi" the command prints.
	write func(stdout, stderr io.Writer)
	// settle, when set, makes the command run until its run context ends;
	// it then runs the stop plan's revoke rung, calls settle while the command
	// is still running, and exits.
	settle func()
}

func (f *fakeTree) start(ctx context.Context, s subprocess.Spec) (shellexec.Process, error) {
	f.specs = append(f.specs, s)
	return &fakeProc{tree: f, spec: s, ctx: ctx}, nil
}

type fakeProc struct {
	tree *fakeTree
	spec subprocess.Spec
	ctx  context.Context
}

func (p *fakeProc) Wait() error {
	// Like subprocess.Start, the streams are closed once drained, which
	// makes a spill reference valid.
	defer func() {
		for _, w := range []io.Writer{p.spec.Stdout, p.spec.Stderr} {
			if c, ok := w.(io.Closer); ok {
				_ = c.Close()
			}
		}
	}()
	if p.tree.settle != nil {
		<-p.ctx.Done()
		if p.spec.Stop.Revoke != nil {
			_ = p.spec.Stop.Revoke(context.Background())
		}
		p.tree.settle()
		return nil
	}
	if p.tree.write != nil {
		p.tree.write(p.spec.Stdout, p.spec.Stderr)
		return nil
	}
	_, _ = p.spec.Stdout.Write([]byte("hi\n"))
	return nil
}
func (*fakeProc) ExitCode() int { return 0 }
func (*fakeProc) Confinement() sandbox.Confinement {
	return sandbox.Confinement{State: sandbox.StateUnconfined, Backend: sandbox.BackendNone}
}
func (*fakeProc) StopTree(context.Context, time.Duration) error { return nil }
func (p *fakeProc) Owner() subprocess.Owner                     { return p.tree.owner }
func (p *fakeProc) Limits() subprocess.LimitsReport             { return p.tree.lim }

// TestResultReportsOwnerAndLimits (E2E-G5-03): for each owner rung and limit
// state the started tree reports, a bash and a pwsh call through the tool
// pipeline and the dialect's executor (its starter the in-process fake) carry
// the configured caps to the Spec, and its result names the owner by the
// area's vocabulary with exact and fallback and echoes the limit state, its
// detail and the caps, in the value, in the JSON and in the model's text,
// where "owner: <kind>" and "limits: <state>" follow "confinement: <state>".
func TestResultReportsOwnerAndLimits(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := shellexec.LocalHost(os.Environ())
	asked := shellexec.Resources{MemoryBytes: 268435456, Processes: 64}
	for _, c := range []struct {
		owner subprocess.Owner
		lim   subprocess.LimitsReport
		res   shellexec.Resources
		kind  string
	}{
		{subprocess.Owner{Kind: subprocess.JobObject, Exact: true}, subprocess.LimitsReport{State: subprocess.LimitsEnforced, Detail: "memory=268435456, processes=64"}, asked, "job-object"},
		{subprocess.Owner{Kind: subprocess.ControlGroup, Exact: true}, subprocess.LimitsReport{State: subprocess.LimitsPartial, Detail: "memory.max=268435456; pids not delegated"}, asked, "cgroup"},
		{subprocess.Owner{Kind: subprocess.ProcessGroup, Fallback: "no delegated control group"}, subprocess.LimitsReport{State: subprocess.LimitsUnavailable, Detail: "a process group has no limits"}, asked, "process-group"},
		{subprocess.Owner{Kind: subprocess.JobObject, Exact: true}, subprocess.LimitsReport{State: subprocess.LimitsNone}, shellexec.Resources{}, "job-object"},
	} {
		for _, d := range []shellexec.Dialect{shellexec.Bash, shellexec.Pwsh} {
			name := fmt.Sprintf("%s/%s/%s", d, c.kind, c.lim.State)
			tree := &fakeTree{owner: c.owner, lim: c.lim}
			opts := shellexec.Options{Sandbox: localSandbox(t), Env: builder(), Start: tree.start}
			var e *shellexec.Executor
			tool := shelltools.BashName
			if d == shellexec.Pwsh {
				e, err = pwsh.New(pwsh.Config{Path: exe, Resources: c.res}, h, opts)
				tool = shelltools.PwshName
			} else {
				e, err = bash.New(bash.Config{Path: exe, Resources: c.res}, h, opts)
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			reg := shellexec.NewRegistry()
			if _, err := reg.Register(e); err != nil {
				t.Fatal(err)
			}
			got, logged := newRig(t, reg, sandbox.DangerFullAccess).run(tool, map[string]any{"command": "echo hi"})
			if got.IsError {
				t.Fatalf("%s: %s", name, got.Text)
			}
			if len(tree.specs) != 1 || tree.specs[0].Limits != c.res.Spec() {
				t.Fatalf("%s: specs = %+v, want one with Limits %+v", name, tree.specs, c.res.Spec())
			}
			r := got.Value.(shelltools.Result)
			want := shelltools.ResultOwner{Kind: c.kind, Exact: c.owner.Exact, Fallback: c.owner.Fallback}
			wantLim := shelltools.ResultLimits{State: string(c.lim.State), Detail: c.lim.Detail, MemoryBytes: c.res.MemoryBytes, Processes: c.res.Processes}
			if r.Owner != want || r.Limits != wantLim {
				t.Errorf("%s: owner %+v, limits %+v; want %+v, %+v", name, r.Owner, r.Limits, want, wantLim)
			}
			if r.Outcome != string(shellexec.Exited) || r.Stdout.Tail != "hi\n" || r.Confinement.State != string(sandbox.StateUnconfined) {
				t.Errorf("%s: the other fields are not the run's: %+v", name, r)
			}
			// The model's text: the result's JSON as its first value, then the
			// three lines.
			dec := json.NewDecoder(strings.NewReader(got.Text))
			var first shelltools.Result
			if err := dec.Decode(&first); err != nil || !reflect.DeepEqual(first, r) {
				t.Errorf("%s: the text's JSON = %+v (%v), want the value %+v", name, first, err, r)
			}
			lines := fmt.Sprintf("\nconfinement: %s\nowner: %s\nlimits: %s", sandbox.StateUnconfined, c.kind, c.lim.State)
			raw, _ := json.Marshal(r)
			if got.Text != string(raw)+lines {
				t.Errorf("%s: text = %q, want the JSON then %q", name, got.Text, lines)
			}
			if conf, own, lim := strings.Index(string(raw), `"confinement":`), strings.Index(string(raw), `"owner":`), strings.Index(string(raw), `"limits":`); conf < 0 || conf > own || own > lim {
				t.Errorf("%s: the JSON does not hold confinement, owner, limits in order: %s", name, raw)
			}
			if !strings.Contains(logged, fmt.Sprintf(`\nowner: %s\nlimits: %s`, c.kind, c.lim.State)) {
				t.Errorf("%s: the logged tool/result lacks the owner and limits lines: %s", name, logged)
			}
		}
	}
	for k, want := range map[subprocess.OwnerKind]string{
		subprocess.JobObject: "job-object", subprocess.ControlGroup: "cgroup", subprocess.ProcessGroup: "process-group", subprocess.Detached: "detached",
	} {
		if got := shelltools.OwnerKind(k); got != want {
			t.Errorf("OwnerKind(%s) = %q, want %q", k, got, want)
		}
	}
}

// TestRealOwnerRungOnTheGateHost (E2E-G5-04): a real command with resources
// set reports the owner rung and the limit state of the host it ran on: a
// job object with the caps enforced on Windows; on Linux a control group
// that took caps, else the process group with the caps unavailable. The row
// fails, never skips, where its shell is required.
func TestRealOwnerRungOnTheGateHost(t *testing.T) {
	h := shellexec.LocalHost(os.Environ())
	res := shellexec.Resources{MemoryBytes: 1 << 30, Processes: 64}
	opts := shellexec.Options{Sandbox: localSandbox(t), Env: builder()}
	var (
		e       *shellexec.Executor
		name    string
		command string
		err     error
	)
	if runtime.GOOS == "windows" {
		p, ferr := pwsh.Find("", false, h)
		if ferr != nil {
			t.Fatalf("pwsh is required on the Windows lane: %v", ferr)
		}
		e, err = pwsh.New(pwsh.Config{Path: p.Path, Resources: res}, h, opts)
		name, command = shelltools.PwshName, "Write-Output hi"
	} else {
		if _, ferr := bash.Find("", h); ferr != nil {
			if runtime.GOOS == "linux" {
				t.Fatalf("bash is required on the Linux lane: %v", ferr)
			}
			t.Skipf("no bash on this lane: %v", ferr)
		}
		e, err = bash.New(bash.Config{Timeout: 60 * time.Second, Resources: res}, h, opts)
		name, command = shelltools.BashName, "echo hi"
	}
	if err != nil {
		t.Fatal(err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	got, logged := newRig(t, reg, sandbox.DangerFullAccess).run(name, map[string]any{"command": command})
	if got.IsError {
		t.Fatalf("%q: %s", command, got.Text)
	}
	out := got.Value.(shelltools.Result)
	if out.Limits.MemoryBytes != res.MemoryBytes || out.Limits.Processes != res.Processes {
		t.Fatalf("limits = %+v, want the caps %+v echoed", out.Limits, res)
	}
	switch kind := shelltools.OwnerKind(subprocess.TreeOwner().Kind); {
	case runtime.GOOS == "windows":
		if out.Owner.Kind != shelltools.OwnerJobObject || !out.Owner.Exact || out.Limits.State != string(subprocess.LimitsEnforced) {
			t.Fatalf("owner %+v, limits %+v; want an exact job-object with the caps enforced", out.Owner, out.Limits)
		}
	case kind == shelltools.OwnerCgroup:
		if out.Owner.Kind != kind || !out.Owner.Exact ||
			(out.Limits.State != string(subprocess.LimitsEnforced) && out.Limits.State != string(subprocess.LimitsPartial)) {
			t.Fatalf("owner %+v, limits %+v; want an exact cgroup that took the caps", out.Owner, out.Limits)
		}
	default:
		if out.Owner.Kind != shelltools.OwnerProcessGroup || out.Owner.Exact || out.Limits.State != string(subprocess.LimitsUnavailable) {
			t.Fatalf("owner %+v, limits %+v; want the process group with the caps unavailable", out.Owner, out.Limits)
		}
	}
	if !strings.HasSuffix(got.Text, fmt.Sprintf("\nowner: %s\nlimits: %s", out.Owner.Kind, out.Limits.State)) {
		t.Fatalf("the model's text lacks the owner and limits lines: %s", got.Text)
	}
	for _, want := range []string{
		fmt.Sprintf(`\"owner\":{\"kind\":\"%s\"`, out.Owner.Kind),
		fmt.Sprintf(`\"limits\":{\"state\":\"%s\"`, out.Limits.State),
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("the logged result lacks %s: %s", want, logged)
		}
	}
}

type fakeLease struct {
	revoked *atomic.Int32
	revokes chan<- struct{}
}

func (fakeLease) Env() []string {
	return []string{"DSH_TOOL_ENDPOINT=/run/dsh/ep.sock", "DSH_TOOL_TOKEN=tok-under-test"}
}
func (l fakeLease) Revoke() {
	l.revoked.Add(1)
	select {
	case l.revokes <- struct{}{}:
	default:
	}
}

type fakeHost struct {
	opened, revoked atomic.Int32
	// revokes receives one value per revoke (dropped when full).
	revokes chan struct{}
}

func (h *fakeHost) Open(htools.ScriptGrant) (htools.ScriptLease, error) {
	h.opened.Add(1)
	return fakeLease{&h.revoked, h.revokes}, nil
}
func (*fakeHost) Limits() htools.ScriptLimits { return htools.ScriptLimits{} }
func (*fakeHost) Dir() string                 { return fakeEndpointDir }

// fakeEndpointDir is the script hosts' endpoint directory: absolute on every
// system, as a policy admits only an absolute endpoint.
var fakeEndpointDir = filepath.Join(os.TempDir(), "dsh-endpoint")

// scriptRig is a rig whose bash executor starts tree, with a spill store of
// its own under a ring of ring bytes, and whose script host is a fakeHost;
// allow says whether script calls are allowed for the bash tool.
func scriptRig(t *testing.T, tree *fakeTree, allow bool, ring int) (*rig, *fakeHost, home.Layout) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	e, err := bash.New(bash.Config{Path: exe, TailBytes: ring}, shellexec.LocalHost(os.Environ()),
		shellexec.Options{Sandbox: localSandbox(t), Env: builder(), Spill: sp, Start: tree.start})
	if err != nil {
		t.Fatal(err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{revokes: make(chan struct{}, 8)}
	r := newRigMounted(t, reg, sandbox.DangerFullAccess, func(root *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		if _, err := shelltools.Mount(root, svc, deps, shelltools.OneShotConfig{}); err != nil {
			return err
		}
		if _, err := svc.SetScriptHost(root, "test", host); err != nil {
			return err
		}
		if allow {
			_, err := svc.AllowScriptCalls(root, shelltools.BashName)
			return err
		}
		return nil
	})
	return r, host, l
}

// TestShellHandsScriptEnvironment (DH-D-PTC-1, DH-D-TOOLS-4): a shell is a
// hosting tool; when script calling is allowed for it, its command's
// environment carries exactly the call's DSH_TOOL_ENDPOINT and DSH_TOOL_TOKEN,
// and the token is revoked when the call ends. Not allowed, neither is set.
func TestShellHandsScriptEnvironment(t *testing.T) {
	for _, allow := range []bool{true, false} {
		tree := &fakeTree{}
		r, host, _ := scriptRig(t, tree, allow, 0)
		got, _ := r.run(shelltools.BashName, map[string]any{"command": "echo hi"})
		if got.IsError {
			t.Fatalf("allow=%v: %s", allow, got.Text)
		}
		if len(tree.specs) != 1 {
			t.Fatalf("allow=%v: %d specs", allow, len(tree.specs))
		}
		env := tree.specs[0].Env
		ep, tok := env.Get("DSH_TOOL_ENDPOINT"), env.Get("DSH_TOOL_TOKEN")
		if allow && (ep != "/run/dsh/ep.sock" || tok != "tok-under-test" || host.opened.Load() != 1 || host.revoked.Load() != 1) {
			t.Errorf("allowed: endpoint %q token %q opened %d revoked %d", ep, tok, host.opened.Load(), host.revoked.Load())
		}
		if got, want := tree.specs[0].Launch.Policy().Endpoint(), map[bool]string{true: fakeEndpointDir}[allow]; got != want {
			t.Errorf("allow=%v: the command's policy admits endpoint %q, want %q", allow, got, want)
		}
		if !allow && (env.Has("DSH_TOOL_ENDPOINT") || env.Has("DSH_TOOL_TOKEN") || host.opened.Load() != 0) {
			t.Errorf("not allowed: endpoint %q token %q opened %d", ep, tok, host.opened.Load())
		}
		if strings.Contains(got.Text, "tok-under-test") {
			t.Error("the result's text carries the token")
		}
	}
}

// TestShellMasksTheTokenInCapturedOutput (DH-ADR-TOOLS-6): a command that
// prints its DSH_TOOL_TOKEN, whole or split across writes, on stdout and
// stderr, past its ring, leaves the value in neither the result, the logged
// tool/result nor the spill files; the masked text stands in its place.
//
//dsh:test DH-T-TOOLS-10
func TestShellMasksTheTokenInCapturedOutput(t *testing.T) {
	const tok = "tok-under-test"
	tree := &fakeTree{write: func(stdout, stderr io.Writer) {
		for _, w := range []string{"t=" + tok[:5], tok[5:] + "\n", strings.Repeat("x", 200), "\n" + tok + "\n"} {
			_, _ = stdout.Write([]byte(w))
		}
		_, _ = stderr.Write([]byte("err " + tok[:1]))
		_, _ = stderr.Write([]byte(tok[1:] + "\n"))
	}}
	r, _, l := scriptRig(t, tree, true, 64)
	got, logged := r.run(shelltools.BashName, map[string]any{"command": "env"})
	out, ok := got.Value.(shelltools.Result)
	if got.IsError || !ok {
		t.Fatalf("result = %+v", got)
	}
	if out.Stdout.Spill == nil || !strings.Contains(out.Stdout.Tail, subprocess.MaskText) || !strings.Contains(out.Stderr.Tail, subprocess.MaskText) {
		t.Fatalf("stdout %+v stderr %+v: want a spilled stdout and both tails masked", out.Stdout, out.Stderr)
	}
	for what, s := range map[string]string{"result text": got.Text, "logged result": logged, "stdout tail": out.Stdout.Tail, "stderr tail": out.Stderr.Tail} {
		if strings.Contains(s, tok) {
			t.Errorf("the %s carries the token: %s", what, s)
		}
	}
	spilled := 0
	err := filepath.WalkDir(l.Spill(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		spilled++
		if strings.Contains(string(b), tok) || !strings.Contains(string(b), subprocess.MaskText) {
			t.Errorf("spill %s: %q", p, b)
		}
		return nil
	})
	if err != nil || spilled == 0 {
		t.Fatalf("spill walk: %d files, %v", spilled, err)
	}
}

// TestShellStopRevokesTheTokenFirst (DH-ADR-TOOLS-6, DH-T-TOOLS-12): when a
// hosting shell's timeout stops it, the token is revoked by the stop ladder's
// first rung, while the command is still settling, not only when the call
// returns.
//
//dsh:test DH-T-TOOLS-12
func TestShellStopRevokesTheTokenFirst(t *testing.T) {
	var host *fakeHost
	revokedWhileRunning := int32(-1)
	tree := &fakeTree{settle: func() {
		revokedWhileRunning = host.revoked.Load()
		for range revokedWhileRunning {
			<-host.revokes
		}
		// The command keeps settling for 50ms; a further revoke in that
		// window is counted by the check below.
		select {
		case <-host.revokes:
		case <-time.After(50 * time.Millisecond):
		}
	}}
	r, h, _ := scriptRig(t, tree, true, 0)
	host = h
	got, _ := r.run(shelltools.BashName, map[string]any{"command": "sleep 60", "timeout": 100})
	out, ok := got.Value.(shelltools.Result)
	if !ok || out.Outcome != string(shellexec.TimedOut) {
		t.Fatalf("result = %+v; want timed out", got)
	}
	if tree.specs[0].Stop.Revoke == nil {
		t.Fatal("the hosting shell's stop plan has no revoke rung")
	}
	if revokedWhileRunning != 1 || host.revoked.Load() != 1 {
		t.Fatalf("revoked %d times while the command settled, %d in all; want 1 and 1", revokedWhileRunning, host.revoked.Load())
	}
}
