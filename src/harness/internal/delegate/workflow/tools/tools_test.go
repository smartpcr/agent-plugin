package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/engine"
	wtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// interpreterFlag makes the test binary the workflow interpreter: it reads the
// script it was given and does what each line says.
const interpreterFlag = "-workflow-tools-test-interpreter"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == interpreterFlag {
		os.Exit(interpret(os.Args[len(os.Args)-1]))
	}
	os.Exit(m.Run())
}

func interpret(path string) int {
	text, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var dshBin, dshHome string
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		verb, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch verb {
		case "dshbin":
			dshBin = arg
		case "dshhome":
			dshHome = arg
		case "dsh":
			// The built dsh binary on a temp home, called as a script calls
			// it: the endpoint and token come from the inherited environment.
			name, args, _ := strings.Cut(arg, " ")
			cmd := exec.Command(dshBin, "tool", "call", name, "--args", args)
			cmd.Env = append(os.Environ(), "DSH_HOME="+dshHome)
			var out, errOut strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &errOut
			if err := cmd.Run(); err != nil {
				fmt.Fprintln(os.Stderr, "dsh failed:", err, errOut.String())
				return 5
			}
			fmt.Fprint(os.Stdout, out.String())
		case "out":
			fmt.Fprint(os.Stdout, arg)
		case "err":
			fmt.Fprintln(os.Stderr, arg)
		case "exit":
			n, _ := strconv.Atoi(arg)
			return n
		case "hang":
			time.Sleep(time.Hour)
		case "await":
			// Waits until the test creates the file arg.
			if !awaitFile(arg) {
				fmt.Fprintln(os.Stderr, "never released:", arg)
				return 6
			}
		case "keep":
			// The endpoint and the token, for the test to try after the run.
			kept := os.Getenv(tools.EnvEndpoint) + "\n" + os.Getenv(tools.EnvToken)
			if err := os.WriteFile(arg, []byte(kept), 0o600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		case "call":
			name, args, _ := strings.Cut(arg, " ")
			r, err := scriptwire.Send(context.Background(), os.Getenv(tools.EnvEndpoint), scriptwire.MethodCall,
				scriptwire.Request{Token: os.Getenv(tools.EnvToken), Name: name, Args: json.RawMessage(args)})
			if err != nil || r.Outcome != scriptwire.OK {
				fmt.Fprintln(os.Stderr, "call failed:", err, r.Outcome)
				return 4
			}
			fmt.Fprint(os.Stdout, string(r.Value))
		}
	}
	return 0
}

// awaitFile reports whether path exists within a minute.
func awaitFile(path string) bool {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(time.Minute)
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		select {
		case <-deadline:
			return false
		case <-tick.C:
		}
	}
}

type trustedSandbox struct{ sandbox.Service }

func (trustedSandbox) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("workflow tools test"), nil
}

// recLog is the hosting session: the pipeline's and the run's drafts.
type recLog struct {
	mu     sync.Mutex
	drafts []event.Draft
	// failEnd, "append" or "flush", fails that step for workflow/run-end.
	failEnd string
	// failType fails every append of that event type.
	failType string
	// flushed is how many drafts the last successful flush made durable.
	flushed int
	// next, when set, is a real session every draft is also appended to.
	next workflow.Log
}

func (l *recLog) Append(ctx context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if (l.failEnd == "append" && d.Type() == "workflow/run-end") || (l.failType != "" && d.Type() == l.failType) {
		return event.Receipt{}, errors.New("disk full")
	}
	if l.next != nil {
		if _, err := l.next.Append(ctx, d); err != nil {
			return event.Receipt{}, err
		}
	}
	l.drafts = append(l.drafts, d)
	return event.Receipt{}, nil
}

func (l *recLog) Flush(ctx context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := len(l.drafts); l.failEnd == "flush" && n > 0 && l.drafts[n-1].Type() == "workflow/run-end" {
		return 0, errors.New("disk full")
	}
	if l.next != nil {
		if _, err := l.next.Flush(ctx); err != nil {
			return 0, err
		}
	}
	l.flushed = len(l.drafts)
	return 0, nil
}

func (l *recLog) types() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, d := range l.drafts {
		out = append(out, d.Type())
	}
	return out
}

type readIn struct {
	Path string `json:"path" dsh:"required"`
}

type readOut struct {
	Text string `json:"text"`
}

type rig struct {
	svc  tools.Service
	log  *recLog
	root *cordis.Context
}

var owner = agent.Ref{Session: "s-wf", Incarnation: 1}

// newRig is the tool registry with the endpoint mounted, the workflow tool over
// a real engine whose interpreter is this test binary, and read_file for the
// script to call.
func newRig(t *testing.T, cfg wtools.Config, allow bool, members ...subagent.Runtime) *rig {
	t.Helper()
	return newJobRig(t, cfg, allow, nil, members...)
}

// newJobRig is newRig whose workflow tool has the jobs registry jr, so it
// declares the job form when jr is not nil.
func newJobRig(t *testing.T, cfg wtools.Config, allow bool, jr func(root *cordis.Context) jobs.Registry, members ...subagent.Runtime) *rig {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	use := func(c *cordis.Component, config any) {
		f, err := root.Use(c, config)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatalf("%s: %v", c.Name(), err)
		}
	}
	use(scope.Component, cordis.None{})
	use(cordis.Define(core.Name, func(ctx *cordis.Context, _ cordis.None) error {
		tab, err := scope.TableKey.Get(ctx)
		if err != nil {
			return err
		}
		tab.Declare(tools.Key.Name(), scope.Layered)
		_, err = tools.Key.Provide(ctx, core.New(ctx, tab))
		return err
	}, cordis.WithInject(scope.TableKey.Name())), cordis.None{})
	use(endpoint.Component, endpoint.Config{})
	r := &rig{log: &recLog{}, root: root}
	g, err := root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) error {
		var err error
		r.svc, err = tools.Key.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(engine.Config{Grace: 200 * time.Millisecond, SettleTimeout: 10 * time.Second},
		engine.Options{Supervisor: &engine.Processes{Sandbox: trustedSandbox{}, Settle: 10 * time.Second, Drain: time.Second},
			RunRoot:      t.TempDir(),
			Interpreters: []engine.Interpreter{{Name: "test", Argv: []string{self, interpreterFlag}, Ext: ".txt"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close(context.Background()) })
	deps := wtools.Deps{Engine: eng, Resolver: &sandboxtest.Resolver{Default: sandbox.DangerFullAccess},
		Log: func(session.ID) (workflow.Log, bool) { return r.log, true }}
	if jr != nil {
		deps.Jobs = jr(root)
	}
	d := wtools.Declare(deps, cfg)
	read := tools.Define(tools.Spec[readIn, readOut]{Name: "read_file", Description: "Reads a file.",
		Run: func(_ context.Context, in readIn, _ tools.Run) (readOut, error) {
			return readOut{Text: "contents of " + in.Path}, nil
		}})
	set := []*tools.Declaration{d, read}
	for _, rt := range members {
		set = append(set, wtools.NewMember(eng, rt, root).Declaration())
	}
	if _, err := r.svc.RegisterSet(root, set); err != nil {
		t.Fatal(err)
	}
	if allow {
		if _, err := r.svc.AllowScriptCalls(root, d.Name()); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *rig) call(t *testing.T, ctx context.Context, script string) tools.Result {
	t.Helper()
	return r.callArgs(t, ctx, map[string]any{"meta": map[string]string{"name": "demo", "description": "a test run"},
		"script": script, "interpreter": "test"})
}

func (r *rig) callArgs(t *testing.T, ctx context.Context, in map[string]any) tools.Result {
	t.Helper()
	v, err := r.svc.Resolve(context.Background(), tools.Target{Agent: owner})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	args, _ := json.Marshal(in)
	res, err := r.svc.ExecuteBatch(ctx, tools.Batch{View: v, Log: r.log,
		Calls: []tools.CallRequest{{ID: "wf-call-1", Name: wtools.ToolName, Arguments: string(args)}}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Results[0]
}

// rejected says whether the kept token is refused by the endpoint now.
func rejected(t *testing.T, keep string) bool {
	t.Helper()
	b, err := os.ReadFile(keep)
	if err != nil {
		t.Fatal(err)
	}
	address, token, _ := strings.Cut(string(b), "\n")
	if address == "" || token == "" {
		t.Fatalf("the script had no script environment: %q", b)
	}
	r, err := scriptwire.Send(context.Background(), address, scriptwire.MethodCall,
		scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`{"path":"late"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return r.Outcome == scriptwire.TokenRejected
}

func TestSchemaGolden(t *testing.T) {
	d := wtools.Declare(wtools.Deps{}, wtools.Config{})
	if err := d.Err(); err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(d.Schema(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "run_in_background") {
		t.Fatal("the foreground tool offers run_in_background")
	}
	golden.Assert(t, "workflow/schema", append(got, '\n'))
}

// A run whose script calls a tool through the endpoint completes; its single
// JSON document is the value, and the call's token is rejected once the call
// has returned.
func TestWorkflowCompletesAndTheTokenDiesWithTheCall(t *testing.T) {
	r := newRig(t, wtools.Config{}, true)
	keep := filepath.Join(t.TempDir(), "kept")
	res := r.call(t, context.Background(), "keep "+keep+"\nerr reading\ncall read_file {\"path\":\"a.txt\"}\n")
	if res.IsError || !strings.Contains(res.Text, "workflow \"demo\" completed (0 agents).\nResult:\n{\"text\":\"contents of a.txt\"}") {
		t.Fatalf("result %+v", res)
	}
	out, ok := res.Value.(wtools.Result)
	if !ok || out.Stop != string(workflow.StopCompleted) || string(out.Value) != `{"text":"contents of a.txt"}` || out.Cleanup.State != workflow.CleanupComplete {
		t.Fatalf("value %#v", res.Value)
	}
	if !rejected(t, keep) {
		t.Fatal("the token outlived the workflow call")
	}
	types := strings.Join(r.log.types(), ",")
	if !strings.Contains(types, workflow.RunStartType.Name()) || !strings.Contains(types, workflow.RunEndType.Name()) {
		t.Fatalf("logged %s", types)
	}
}

// Stopping the call stops the run: the result is workflow/cancelled and the
// script's token is rejected.
func TestStoppedCallCancelsTheRunAndRevokesTheToken(t *testing.T) {
	r := newRig(t, wtools.Config{}, true)
	keep := filepath.Join(t.TempDir(), "kept")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan tools.Result, 1)
	go func() { done <- r.call(t, ctx, "keep "+keep+"\nhang\n") }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if b, err := os.ReadFile(keep); err == nil && strings.Contains(string(b), "\n") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the script never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	var res tools.Result
	select {
	case res = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the call did not settle")
	}
	if !res.IsError || res.Code != tools.Code(workflow.CodeCancelled) {
		t.Fatalf("result %+v", res)
	}
	if !rejected(t, keep) {
		t.Fatal("the token outlived the stopped run")
	}
}

func TestFailedRunIsAnErrorResult(t *testing.T) {
	r := newRig(t, wtools.Config{}, true)
	res := r.call(t, context.Background(), "err boom\nexit 3\n")
	if !res.IsError || res.Code != tools.Code(workflow.CodeFailed) || !strings.Contains(res.Text, "boom") || !strings.Contains(res.Text, "exit 3") {
		t.Fatalf("result %+v", res)
	}
}

func TestResultIsBounded(t *testing.T) {
	r := newRig(t, wtools.Config{MaxResultBytes: 5}, true)
	res := r.call(t, context.Background(), "out hello world\n")
	if res.IsError || !strings.Contains(res.Text, "Result:\nhello\n[output cut: 5 of 11 bytes shown]") {
		t.Fatalf("result %+v", res)
	}
	if out := res.Value.(wtools.Result); !out.Truncated || out.Value != nil {
		t.Fatalf("value %#v", out)
	}
	// Valid JSON the cut makes partial is not a structured value either.
	res = r.call(t, context.Background(), "out \"hello\"\n")
	if out := res.Value.(wtools.Result); res.IsError || !out.Truncated || out.Value != nil {
		t.Fatalf("result %+v value %#v", res, out)
	}
	r = newRig(t, wtools.Config{MaxResultBytes: 7}, true)
	res = r.call(t, context.Background(), "out \"hello\"\n")
	if out := res.Value.(wtools.Result); res.IsError || out.Truncated || string(out.Value) != `"hello"` {
		t.Fatalf("result %+v value %#v", res, out)
	}
}

// A completed run whose end is not durable is workflow/record-failed.
func TestUnrecordedEndIsAnErrorResult(t *testing.T) {
	for _, step := range []string{"append", "flush"} {
		t.Run(step, func(t *testing.T) {
			r := newRig(t, wtools.Config{}, true)
			r.log.failEnd = step
			res := r.call(t, context.Background(), "out done\n")
			if !res.IsError || res.Code != tools.Code(workflow.CodeRecordFailed) || !strings.Contains(res.Text, "run-end "+step) ||
				!strings.Contains(res.Text, "disk full") {
				t.Fatalf("result %+v", res)
			}
		})
	}
}

// Without a script environment for the call nothing starts.
func TestNoScriptEnvironmentIsUnavailable(t *testing.T) {
	r := newRig(t, wtools.Config{}, false)
	res := r.call(t, context.Background(), "out never\n")
	if !res.IsError || res.Code != tools.Code(workflow.CodeUnavailable) {
		t.Fatalf("result %+v", res)
	}
	for _, typ := range r.log.types() {
		if strings.HasPrefix(typ, "workflow/") {
			t.Fatalf("a refused call logged %s", typ)
		}
	}
}

// Every meta violation is listed as workflow/invalid-meta and nothing runs.
func TestInvalidMetaIsRefused(t *testing.T) {
	r := newRig(t, wtools.Config{}, true)
	res := r.callArgs(t, context.Background(), map[string]any{"meta": map[string]any{"phases": []map[string]string{{"detail": "x"}}},
		"script": "out never\n", "interpreter": "test"})
	if !res.IsError || res.Code != tools.Code(workflow.CodeInvalidMeta) || !strings.Contains(res.Text, "meta.name is required") ||
		!strings.Contains(res.Text, "meta.phases[0].title is required") {
		t.Fatalf("result %+v", res)
	}
	res = r.callArgs(t, context.Background(), map[string]any{"meta": map[string]any{"name": "n", "description": "d", "phases": "one"},
		"script": "out never\n", "interpreter": "test"})
	if !res.IsError || res.Code != tools.Code(workflow.CodeInvalidMeta) {
		t.Fatalf("result %+v", res)
	}
}
