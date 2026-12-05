package engine_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/engine"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// envHelper turns the test binary into the interpreter: it reads the script
// it was given and does what each line says.
const envHelper = "WORKFLOW_ENGINE_TEST_INTERPRETER"

func TestMain(m *testing.M) {
	if os.Getenv(envHelper) == "1" {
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
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		verb, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch verb {
		case "out":
			fmt.Fprint(os.Stdout, arg)
		case "err":
			fmt.Fprintln(os.Stderr, arg)
		case "env":
			fmt.Fprint(os.Stdout, os.Getenv(arg))
		case "exit":
			n, _ := strconv.Atoi(arg)
			return n
		case "hang":
			time.Sleep(time.Hour)
		case "ignore-stop":
			signal.Ignore(os.Interrupt, syscall.SIGTERM)
		}
	}
	return 0
}

// trustedSandbox plans every launch unconfined, as a host with no backend
// would for danger-full-access.
type trustedSandbox struct{ sandbox.Service }

func (trustedSandbox) Prepare(_ context.Context, _ sandbox.Policy, _ []string) (sandbox.Launch, error) {
	return sandbox.Trusted("workflow engine test"), nil
}

type narration struct {
	mu    sync.Mutex
	lines []string
}

func (n *narration) add(_ workflow.RunID, line string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lines = append(n.lines, line)
}

func (n *narration) get() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.lines)
}

func processEngine(t *testing.T, n *narration) (*engine.Engine, *fakeLog, *calls) {
	t.Helper()
	return processEngineWith(t, n, 200*time.Millisecond)
}

// processEngineWith leaves Processes.Grace zero: the engine's grace, passed
// with each launch, is the only one in force.
func processEngineWith(t *testing.T, n *narration, grace time.Duration) (*engine.Engine, *fakeLog, *calls) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(engine.Config{Grace: grace, SettleTimeout: 10 * time.Second, MaxStdoutBytes: 8},
		engine.Options{Supervisor: &engine.Processes{Sandbox: trustedSandbox{},
			Settle: 10 * time.Second, Drain: time.Second},
			RunRoot: t.TempDir(), OnNarrate: n.add,
			Interpreters: []engine.Interpreter{{Name: "test", Argv: []string{self}, Ext: ".txt"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close(context.Background()) })
	return e, &fakeLog{}, &calls{}
}

func processReq(log *fakeLog, rec *calls, script string) workflow.Request {
	return workflow.Request{Owner: owner, Hosting: "call-1",
		Meta:      workflow.Meta{Name: "real", Description: "a real process"},
		Script:    workflow.Script{Text: script, Interpreter: "test"},
		Env:       append(os.Environ(), envHelper+"=1"),
		ScriptEnv: []string{"DSH_TOOL_TOKEN=tok-1"},
		Revoke:    func() { rec.add("revoke") }, Log: log}
}

func TestProcessRunCompletes(t *testing.T) {
	n := &narration{}
	e, log, rec := processEngine(t, n)
	run, err := e.Start(context.Background(), processReq(log, rec, "env DSH_TOOL_TOKEN\nout -and-more\nerr first\nerr second\nexit 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	res := settled(t, run)
	if res.Stop != workflow.StopCompleted || res.ExitCode != 0 || res.Cleanup.State != workflow.CleanupComplete {
		t.Fatalf("result %+v", res)
	}
	if string(res.Stdout) != "tok-1-an" || res.Total != int64(len("tok-1-and-more")) || !res.Truncated {
		t.Fatalf("stdout %q total %d truncated %v", res.Stdout, res.Total, res.Truncated)
	}
	if got := n.get(); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("narration %v", got)
	}
	if res.Sandbox.Enforcement == "" || res.RecordError != "" {
		t.Fatalf("sandbox %+v record %q", res.Sandbox, res.RecordError)
	}
	if got := rec.get(); !slices.Equal(got, []string{"revoke"}) {
		t.Fatalf("revokes %v", got)
	}
}

func TestProcessRunFailsOnExitCode(t *testing.T) {
	e, log, rec := processEngine(t, &narration{})
	run, err := e.Start(context.Background(), processReq(log, rec, "exit 3\n"))
	if err != nil {
		t.Fatal(err)
	}
	if res := settled(t, run); res.Stop != workflow.StopFailed || res.ExitCode != 3 {
		t.Fatalf("result %+v", res)
	}
}

func TestProcessCancelStopsTheTree(t *testing.T) {
	e, log, rec := processEngine(t, &narration{})
	run, err := e.Start(context.Background(), processReq(log, rec, "err up\nhang\n"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the script running", func() bool { return run.Info().State == workflow.StateRunning })
	if err := e.Cancel(context.Background(), owner, run.Info().ID, errors.New("the user stopped it")); err != nil {
		t.Fatal(err)
	}
	res := settled(t, run)
	if res.Stop != workflow.StopCancelled || res.Cleanup.State != workflow.CleanupComplete {
		t.Fatalf("result %+v", res)
	}
	if got := rec.get(); len(got) == 0 || got[0] != "revoke" {
		t.Fatalf("the token was not revoked first: %v", got)
	}
}

// TestProcessStopKeepsTheEngineGrace is the regression for the two ladders: a
// script that ignores the polite stop is not killed before the engine's grace,
// although Processes was given no grace of its own.
func TestProcessStopKeepsTheEngineGrace(t *testing.T) {
	const grace = 800 * time.Millisecond
	n := &narration{}
	e, log, rec := processEngineWith(t, n, grace)
	run, err := e.Start(context.Background(), processReq(log, rec, "ignore-stop\nerr up\nhang\n"))
	if err != nil {
		t.Fatal(err)
	}
	// The script writes "up" only after it ignores the polite signals: a stop
	// sent before that ends it at once (a race build starts slowly).
	waitFor(t, "the script ignoring the polite stop", func() bool { return slices.Contains(n.get(), "up") })
	began := time.Now()
	if err := e.Cancel(context.Background(), owner, run.Info().ID, errors.New("the user stopped it")); err != nil {
		t.Fatal(err)
	}
	res := settled(t, run)
	if took := time.Since(began); took < grace {
		t.Fatalf("the tree was gone %s after the interrupt, before the %s grace", took, grace)
	}
	if res.Stop != workflow.StopCancelled || res.Cleanup.State != workflow.CleanupComplete {
		t.Fatalf("result %+v", res)
	}
}
