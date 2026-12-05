package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/engine"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// calls is the ordered record of what the stop ladder did.
type calls struct {
	mu sync.Mutex
	l  []string
}

func (c *calls) add(s string) { c.mu.Lock(); c.l = append(c.l, s); c.mu.Unlock() }
func (c *calls) get() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.l)
}

// fakeClock fires an After when Advance passes its deadline.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
	ws  []waiter
}

type waiter struct {
	at time.Time
	d  time.Duration
	c  chan time.Time
}

func newClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (k *fakeClock) Now() time.Time { k.mu.Lock(); defer k.mu.Unlock(); return k.now }

func (k *fakeClock) After(d time.Duration) <-chan time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	c := make(chan time.Time, 1)
	k.ws = append(k.ws, waiter{at: k.now.Add(d), d: d, c: c})
	return c
}

// waiting reports whether some After(d) is pending.
func (k *fakeClock) waiting(d time.Duration) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.ws, func(w waiter) bool { return w.d == d })
}

func (k *fakeClock) Advance(d time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.now = k.now.Add(d)
	keep := k.ws[:0]
	for _, w := range k.ws {
		if !w.at.After(k.now) {
			w.c <- k.now
			continue
		}
		keep = append(keep, w)
	}
	k.ws = keep
}

// fakeTree is a process tree that does what its test says.
type fakeTree struct {
	rec        *calls
	exited     chan struct{}
	gone       chan struct{}
	once, gOne sync.Once
	mu         sync.Mutex
	code       int
	// exitOnInterrupt and goneOnKill say how the tree answers each rung.
	exitOnInterrupt, goneOnKill bool
	stdout                      string
	launch                      engine.Launch
}

// exit ends the whole tree: the interpreter exits with code and no process is
// left. Gone closes before Exited, so whoever sees the exit also sees the tree
// gone, as a tree whose interpreter left nothing behind is; closing Exited
// first let the run's loop wake on the exit and find the tree not yet gone, and
// interrupt it.
func (f *fakeTree) exit(code int) {
	f.gOne.Do(func() { close(f.gone) })
	f.exitLeaving(code)
}

// exitLeaving ends the interpreter alone: Exited closes with code, and the
// tree is not gone (a descendant is left) until a rung or exit ends it.
func (f *fakeTree) exitLeaving(code int) {
	f.once.Do(func() {
		f.mu.Lock()
		f.code = code
		f.mu.Unlock()
		close(f.exited)
	})
}

func (f *fakeTree) Exited() <-chan struct{} { return f.exited }
func (f *fakeTree) ExitCode() int           { f.mu.Lock(); defer f.mu.Unlock(); return f.code }
func (f *fakeTree) Gone() <-chan struct{}   { return f.gone }
func (f *fakeTree) Interrupt() error {
	f.rec.add("interrupt")
	if f.exitOnInterrupt {
		f.exit(130)
	}
	return nil
}
func (f *fakeTree) Kill() error {
	f.rec.add("kill")
	if f.goneOnKill {
		f.exit(137)
	}
	return nil
}
func (f *fakeTree) Survivors() []string { return []string{"pid 4242"} }
func (f *fakeTree) Sandbox() workflow.Sandbox {
	return workflow.Sandbox{Mode: "workspace-write", Backend: "fake", Enforcement: "full"}
}
func (f *fakeTree) Close() { f.rec.add("close") }
func (f *fakeTree) Stdout() ([]byte, int64, bool) {
	return []byte(f.stdout), int64(len(f.stdout)), false
}

type fakeSup struct {
	// entered and release, when set, hold Launch until the test lets it go.
	entered, release chan struct{}
	tree             *fakeTree
	err              error
	n                int
}

func (s *fakeSup) Launch(_ context.Context, l engine.Launch) (engine.Tree, error) {
	if s.entered != nil {
		close(s.entered)
		<-s.release
	}
	s.n++
	if s.err != nil {
		return nil, s.err
	}
	s.tree.launch = l
	return s.tree, nil
}

// fakeLog is a session that stamps what it is given.
type fakeLog struct {
	mu         sync.Mutex
	evs        []event.Event
	failFlush  bool
	failAppend bool
	// failType fails appends of that event type.
	failType string
	// holdType holds an append of that type: held is closed when one waits,
	// release lets it through.
	holdType      string
	held, release chan struct{}
}

func (l *fakeLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	if l.holdType != "" && d.Type() == l.holdType {
		held, release := l.held, l.release
		l.holdType = ""
		l.mu.Unlock()
		close(held)
		<-release
		l.mu.Lock()
	}
	defer l.mu.Unlock()
	if l.failAppend || (l.failType != "" && d.Type() == l.failType) {
		return event.Receipt{}, errors.New("log closed")
	}
	seq := event.Seq(len(l.evs) + 1)
	r, err := d.Stamp(seq, int64(seq))
	if err != nil {
		return event.Receipt{}, err
	}
	l.evs = append(l.evs, event.Of(r))
	return event.Receipt{Seq: seq, Time: int64(seq)}, nil
}

func (l *fakeLog) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failFlush {
		return 0, errors.New("disk full")
	}
	return event.Offset(len(l.evs)), nil
}

func (l *fakeLog) types() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, e := range l.evs {
		out = append(out, e.Type())
	}
	return out
}

func (l *fakeLog) events() []event.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.evs)
}

type rig struct {
	e    *engine.Engine
	clk  *fakeClock
	sup  *fakeSup
	tree *fakeTree
	log  *fakeLog
	rec  *calls
	root string
}

const grace = 5 * time.Second

func newRig(t *testing.T) *rig {
	t.Helper()
	rec := &calls{}
	tree := &fakeTree{rec: rec, exited: make(chan struct{}), gone: make(chan struct{}), goneOnKill: true}
	r := &rig{clk: newClock(), tree: tree, sup: &fakeSup{tree: tree}, log: &fakeLog{}, rec: rec, root: t.TempDir()}
	e, err := engine.New(engine.Config{Grace: grace, SettleTimeout: 30 * time.Second, MaxConcurrentAgents: 3},
		engine.Options{Supervisor: r.sup, RunRoot: r.root, Clock: r.clk,
			Interpreters: []engine.Interpreter{{Name: "bash", Argv: []string{"/bin/bash"}, Ext: ".sh"}}})
	if err != nil {
		t.Fatal(err)
	}
	r.e = e
	t.Cleanup(func() { _ = e.Close(context.Background()) })
	return r
}

var owner = agent.Ref{Session: "s-owner", Incarnation: 1}

func (r *rig) req() workflow.Request {
	return workflow.Request{Owner: owner, Hosting: "call-1",
		Meta:      workflow.Meta{Name: "fanout", Description: "fan out"},
		Script:    workflow.Script{Text: "dsh tool call read_file '{}'\n"},
		ScriptEnv: []string{"DSH_TOOL_ENDPOINT=pipe", "DSH_TOOL_TOKEN=tok"},
		Revoke:    func() { r.rec.add("revoke") }, Log: r.log}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func settled(t *testing.T, run workflow.Run) workflow.Result {
	t.Helper()
	select {
	case <-run.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not settle")
	}
	return run.Result()
}

func code(err error) workflow.Code {
	var we *workflow.Error
	if errors.As(err, &we) {
		return we.Code
	}
	return ""
}

// TestStopLadderOrder is the stop-ladder scenario: a cancel revokes the token,
// interrupts, waits the grace, then kills the tree; the run ends cancelled.
func TestStopLadderOrder(t *testing.T) {
	r := newRig(t)
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	run.Cancel(errors.New("operator stop"))
	waitFor(t, "the grace wait", func() bool { return r.clk.waiting(grace) })
	if got := r.rec.get(); !slices.Equal(got, []string{"revoke", "interrupt"}) {
		t.Fatalf("before the grace passed: %v, want [revoke interrupt]", got)
	}
	r.clk.Advance(grace - time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	if slices.Contains(r.rec.get(), "kill") {
		t.Fatal("killed before the grace passed")
	}
	r.clk.Advance(time.Millisecond)
	res := settled(t, run)
	if got := r.rec.get(); !slices.Equal(got, []string{"revoke", "interrupt", "kill", "close"}) {
		t.Fatalf("ladder %v, want [revoke interrupt kill close]", got)
	}
	if res.Stop != workflow.StopCancelled || res.Code != workflow.CodeCancelled || res.Cause != "operator stop" {
		t.Fatalf("result %+v, want cancelled by operator stop", res)
	}
	if res.Cleanup.State != workflow.CleanupComplete || res.ExitCode != -1 {
		t.Fatalf("cleanup %+v exit %d", res.Cleanup, res.ExitCode)
	}
	if got := r.log.types(); !slices.Equal(got, []string{"workflow/run-start", "workflow/run-end"}) {
		t.Fatalf("events %v", got)
	}
	if _, ok := r.e.Lookup(run.Info().ID); ok {
		t.Fatal("a settled run is still held")
	}
}

func TestExitEndsRunAndRevokes(t *testing.T) {
	for _, tc := range []struct {
		exit int
		stop workflow.StopReason
		code workflow.Code
	}{{0, workflow.StopCompleted, ""}, {3, workflow.StopFailed, workflow.CodeFailed}} {
		r := newRig(t)
		r.tree.stdout = "{\"ok\":true}"
		run, err := r.e.Start(context.Background(), r.req())
		if err != nil {
			t.Fatal(err)
		}
		r.tree.exit(tc.exit)
		res := settled(t, run)
		if res.Stop != tc.stop || res.Code != tc.code || res.ExitCode != tc.exit || string(res.Stdout) != r.tree.stdout {
			t.Fatalf("exit %d: result %+v", tc.exit, res)
		}
		// The token dies with the run even when the script ended by itself (INV-11).
		if got := r.rec.get(); !slices.Equal(got, []string{"revoke", "close"}) {
			t.Fatalf("exit %d: ladder %v, want only the revoke and the release", tc.exit, got)
		}
	}
}

// An interpreter that exits by itself while the tree is not gone (a descendant
// is left, or the gone watch has not seen the tree empty yet) still has its
// tree stopped: the ladder interrupts it, and the run ends completed with the
// interpreter's own status. This is the window TestExitEndsRunAndRevokes's fake
// once opened by closing Exited before Gone.
func TestExitLeavingTreeInterruptsIt(t *testing.T) {
	r := newRig(t)
	r.tree.stdout = "{\"ok\":true}"
	r.tree.exitOnInterrupt = true
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	r.tree.exitLeaving(0)
	res := settled(t, run)
	if res.Stop != workflow.StopCompleted || res.ExitCode != 0 || res.Cleanup.State != workflow.CleanupComplete {
		t.Fatalf("result %+v, want completed with exit 0 and the tree cleaned up", res)
	}
	if got := r.rec.get(); !slices.Equal(got, []string{"revoke", "interrupt", "close"}) {
		t.Fatalf("ladder %v, want [revoke interrupt close]", got)
	}
}

func TestBudgetEndsRunTimeout(t *testing.T) {
	r := newRig(t)
	r.tree.exitOnInterrupt = true
	q := r.req()
	q.Budget = time.Minute
	run, err := r.e.Start(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the budget wait", func() bool { return r.clk.waiting(time.Minute) })
	r.clk.Advance(time.Minute)
	res := settled(t, run)
	if res.Stop != workflow.StopTimeout || res.Code != workflow.CodeTimeout || res.ExitCode != -1 {
		t.Fatalf("result %+v", res)
	}
	if got := r.rec.get(); !slices.Equal(got, []string{"revoke", "interrupt", "close"}) {
		t.Fatalf("ladder %v: a tree gone at the interrupt is not killed", got)
	}
}

func TestHostingCallEndCancelsRun(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	run, err := r.e.Start(ctx, r.req())
	if err != nil {
		t.Fatal(err)
	}
	r.tree.exitOnInterrupt = true
	cancel(errors.New("the call left execution"))
	res := settled(t, run)
	if res.Stop != workflow.StopCancelled || res.Cause != "the call left execution" {
		t.Fatalf("result %+v", res)
	}
	if got := r.log.types(); len(got) != 2 || got[1] != "workflow/run-end" {
		t.Fatalf("run-end not appended after the hosting context ended: %v", got)
	}
}

// TestStopAndFailingExitTogetherEndCancelled: a stop that makes the tree
// exit nonzero ends the run cancelled even when the loop sees both at once.
func TestStopAndFailingExitTogetherEndCancelled(t *testing.T) {
	for i := 0; i < 32; i++ {
		r := newRig(t)
		r.sup.entered, r.sup.release = make(chan struct{}), make(chan struct{})
		ctx, cancel := context.WithCancelCause(context.Background())
		started := make(chan workflow.Run, 1)
		// release lets the held launch go, now or when the test ends early,
		// so the starting goroutine never outlives the test.
		var once sync.Once
		release := func() { once.Do(func() { close(r.sup.release) }) }
		t.Cleanup(release)
		go func() {
			run, err := r.e.Start(ctx, r.req())
			if err != nil {
				t.Error(err)
			}
			started <- run
		}()
		<-r.sup.entered
		cancel(errors.New("user stop"))
		r.tree.exit(1)
		release()
		res := settled(t, <-started)
		if res.Stop != workflow.StopCancelled || res.Code != workflow.CodeCancelled || res.Cause != "user stop" {
			t.Fatalf("try %d: result %+v, want cancelled by the user stop", i, res)
		}
	}
}

func TestSurvivorsMakeCleanupIncomplete(t *testing.T) {
	r := newRig(t)
	r.tree.goneOnKill = false
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	run.Cancel(nil)
	waitFor(t, "the grace wait", func() bool { return r.clk.waiting(grace) })
	r.clk.Advance(grace)
	waitFor(t, "the settle wait", func() bool { return r.clk.waiting(30 * time.Second) })
	r.clk.Advance(30 * time.Second)
	res := settled(t, run)
	if res.Cleanup.State != workflow.CleanupIncomplete || !slices.Equal(res.Cleanup.Survivors, []string{"pid 4242"}) {
		t.Fatalf("cleanup %+v", res.Cleanup)
	}
}

func TestStartRefusalsLeaveNothing(t *testing.T) {
	r := newRig(t)
	for name, tc := range map[string]struct {
		edit func(*workflow.Request)
		code workflow.Code
	}{
		"no name":      {func(q *workflow.Request) { q.Meta.Name = "" }, workflow.CodeInvalidMeta},
		"empty script": {func(q *workflow.Request) { q.Script.Text = "  \n" }, workflow.CodeInvalidScript},
		"big script":   {func(q *workflow.Request) { q.Script.Text = strings.Repeat("x", engine.DefaultMaxScriptBytes+1) }, workflow.CodeInvalidScript},
		"big args":     {func(q *workflow.Request) { q.Args = make([]byte, engine.DefaultMaxArgsBytes+1) }, workflow.CodeInvalidScript},
		"budget":       {func(q *workflow.Request) { q.Budget = engine.DefaultMaxRuntime + time.Second }, workflow.CodeInvalidScript},
		"interpreter":  {func(q *workflow.Request) { q.Script.Interpreter = "cobol" }, workflow.CodeUnknownInterpreter},
	} {
		q := r.req()
		tc.edit(&q)
		if _, err := r.e.Start(context.Background(), q); code(err) != tc.code {
			t.Errorf("%s: err %v, want %s", name, err, tc.code)
		}
	}
	if r.sup.n != 0 || len(r.log.types()) != 0 || len(r.rec.get()) != 0 {
		t.Fatalf("a refusal launched %d, logged %v, did %v", r.sup.n, r.log.types(), r.rec.get())
	}
	if left, _ := os.ReadDir(r.root); len(left) != 0 {
		t.Fatalf("a refusal left %d run directories", len(left))
	}
}

func TestRunStartFlushFailureIsRecordFailed(t *testing.T) {
	r := newRig(t)
	r.log.failFlush = true
	if _, err := r.e.Start(context.Background(), r.req()); code(err) != workflow.CodeRecordFailed {
		t.Fatalf("err %v", err)
	}
	if r.sup.n != 0 {
		t.Fatal("launched a run whose start was not durable")
	}
	if left, _ := os.ReadDir(r.root); len(left) != 0 {
		t.Fatal("left a run directory")
	}
}

func TestLaunchFailureSettlesFailed(t *testing.T) {
	r := newRig(t)
	r.sup.err = errors.New("sandbox refused")
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	res := settled(t, run)
	if res.Stop != workflow.StopFailed || res.Code != workflow.CodeStartFailed || !slices.Equal(r.rec.get(), []string{"revoke"}) {
		t.Fatalf("result %+v ladder %v", res, r.rec.get())
	}
	if got := r.log.types(); !slices.Equal(got, []string{"workflow/run-start", "workflow/run-end"}) {
		t.Fatalf("events %v", got)
	}
}

// TestStopDuringLaunchSettlesCancelled: a launch cut short because the
// hosting call was stopped ends the run cancelled, not start-failed.
func TestStopDuringLaunchSettlesCancelled(t *testing.T) {
	r := newRig(t)
	r.sup.entered, r.sup.release = make(chan struct{}), make(chan struct{})
	r.sup.err = context.Canceled
	ctx, cancel := context.WithCancelCause(context.Background())
	started := make(chan workflow.Run, 1)
	// release lets the held launch go, now or when the test ends early, so
	// the starting goroutine never outlives the test.
	var once sync.Once
	release := func() { once.Do(func() { close(r.sup.release) }) }
	t.Cleanup(release)
	go func() {
		run, err := r.e.Start(ctx, r.req())
		if err != nil {
			t.Error(err)
		}
		started <- run
	}()
	<-r.sup.entered
	cancel(errors.New("user stop"))
	release()
	res := settled(t, <-started)
	if res.Stop != workflow.StopCancelled || res.Code != workflow.CodeCancelled || res.Cause != "user stop" {
		t.Fatalf("result %+v, want cancelled by the user stop", res)
	}
}

func TestLaunchCarriesScriptArgsAndEnv(t *testing.T) {
	r := newRig(t)
	q := r.req()
	q.Args = []byte(`{"files":["a.go"]}`)
	q.Env = []string{"PATH=/usr/bin"}
	run, err := r.e.Start(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	l := r.tree.launch
	script := l.Argv[len(l.Argv)-1]
	if l.Argv[0] != "/bin/bash" || filepath.Ext(script) != ".sh" {
		t.Fatalf("argv %v", l.Argv)
	}
	if b, _ := os.ReadFile(script); string(b) != q.Script.Text {
		t.Fatalf("script file holds %q", b)
	}
	env := map[string]string{}
	for _, kv := range l.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	if env["DSH_TOOL_TOKEN"] != "tok" || env["PATH"] != "/usr/bin" || env[engine.EnvRun] != string(run.Info().ID) || env[engine.EnvMaxParallel] != "3" {
		t.Fatalf("env %v", l.Env)
	}
	if b, _ := os.ReadFile(env[engine.EnvArgs]); string(b) != string(q.Args) {
		t.Fatalf("args file holds %q", b)
	}
	l.Narrate("phase 1")
	r.tree.exit(0)
	res := settled(t, run)
	if !slices.Equal(res.StderrTail, []string{"phase 1"}) {
		t.Fatalf("stderr tail %v", res.StderrTail)
	}
	if _, err := os.Stat(filepath.Dir(script)); !os.IsNotExist(err) {
		t.Fatal("the run directory outlived the run")
	}
}

func TestCancelByOtherSessionRefused(t *testing.T) {
	r := newRig(t)
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	id := run.Info().ID
	if err := r.e.Cancel(context.Background(), agent.Ref{Session: "s-other"}, id, nil); code(err) != workflow.CodeNotOwner {
		t.Fatalf("err %v", err)
	}
	if got := r.e.List(owner); len(got) != 1 || got[0].ID != id {
		t.Fatalf("list %v", got)
	}
	r.tree.exitOnInterrupt = true
	if err := r.e.Cancel(context.Background(), owner, id, nil); err != nil {
		t.Fatal(err)
	}
	if res := settled(t, run); res.Stop != workflow.StopCancelled {
		t.Fatalf("result %+v", res)
	}
	if err := r.e.Cancel(context.Background(), owner, id, nil); code(err) != workflow.CodeNoRun {
		t.Fatalf("cancel of a settled run: %v", err)
	}
}

// TestEventsFoldToSettledRow folds what a run appended: the row ends settled
// with the run's honest end reason.
func TestEventsFoldToSettledRow(t *testing.T) {
	r := newRig(t)
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	r.tree.exit(2)
	settled(t, run)
	var s workflow.Runs
	for _, ev := range r.log.events() {
		s, _ = workflow.ApplyRuns(s, ev)
	}
	row, ok := s.Run(run.Info().ID)
	if !ok || row.State != workflow.StateSettled || row.Stop != workflow.StopFailed || row.HostingCall != "call-1" || row.Limits.MaxConcurrent != 3 {
		t.Fatalf("row %+v", row)
	}
	if len(s.Open()) != 0 {
		t.Fatal("a settled run is open in the fold")
	}
}

// TestRunEndRecordFailureIsReported: a run whose run-end cannot be made
// durable says so in its result instead of reporting a clean settlement.
func TestRunEndRecordFailureIsReported(t *testing.T) {
	for name, fail := range map[string]func(*fakeLog){
		"append": func(l *fakeLog) { l.mu.Lock(); l.failAppend = true; l.mu.Unlock() },
		"flush":  func(l *fakeLog) { l.mu.Lock(); l.failFlush = true; l.mu.Unlock() },
	} {
		r := newRig(t)
		run, err := r.e.Start(context.Background(), r.req())
		if err != nil {
			t.Fatal(err)
		}
		fail(r.log)
		r.tree.exit(0)
		res := settled(t, run)
		if !strings.Contains(res.RecordError, "workflow/run-end "+name) {
			t.Fatalf("%s: record error %q", name, res.RecordError)
		}
		if res.Stop != workflow.StopCompleted {
			t.Fatalf("%s: the stop reason changed: %+v", name, res)
		}
	}
}

// TestCloseWaitsForAdmittedStart: a Start admitted before Close is either
// refused or registered and stopped by Close; it never outlives the engine.
func TestCloseWaitsForAdmittedStart(t *testing.T) {
	r := newRig(t)
	r.tree.exitOnInterrupt = true
	r.sup.entered, r.sup.release = make(chan struct{}), make(chan struct{})
	started := make(chan workflow.Run, 1)
	go func() {
		run, err := r.e.Start(context.Background(), r.req())
		if err != nil {
			t.Error(err)
		}
		started <- run
	}()
	<-r.sup.entered
	closed := make(chan error, 1)
	go func() { closed <- r.e.Close(context.Background()) }()
	select {
	case err := <-closed:
		t.Fatalf("Close returned %v while an admitted start was launching", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := r.e.Start(context.Background(), r.req()); code(err) != workflow.CodeUnavailable {
		t.Fatalf("a start after Close: %v", err)
	}
	close(r.sup.release)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	run := <-started
	select {
	case <-run.Done():
	default:
		t.Fatal("Close returned before the admitted run settled")
	}
	if res := run.Result(); res.Stop != workflow.StopCancelled || res.Cause != engine.ErrUnload.Error() {
		t.Fatalf("result %+v", res)
	}
}

// TestPolicyNarrowingCancelsTheRun: a committed sandbox mode narrower than the
// run's captured mode cancels it with policy-changed; a widening, the same mode
// and another session's change do not reach it (DH-T-PTC-10).
func TestPolicyNarrowingCancelsTheRun(t *testing.T) {
	r := newRig(t)
	r.tree.exitOnInterrupt = true
	req := r.req()
	req.Policy = sandboxtest.Policy(sandbox.WorkspaceWrite)
	run, err := r.e.Start(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range []sandbox.Mode{sandbox.DangerFullAccess, sandbox.WorkspaceWrite} {
		if n := r.e.PolicyNarrowed(string(owner.Session), to); n != 0 {
			t.Fatalf("a change to %s cancelled %d runs", to, n)
		}
	}
	if n := r.e.PolicyNarrowed("s-other", sandbox.ReadOnly); n != 0 {
		t.Fatalf("another session's change cancelled %d runs", n)
	}
	select {
	case <-run.Done():
		t.Fatalf("the run ended without a narrowing: %+v", run.Result())
	default:
	}
	if n := r.e.PolicyNarrowed(string(owner.Session), sandbox.ReadOnly); n != 1 {
		t.Fatalf("narrowing cancelled %d runs, want 1", n)
	}
	res := settled(t, run)
	if res.Stop != workflow.StopCancelled || res.Cause != engine.ErrPolicyChanged.Error() {
		t.Fatalf("result %+v", res)
	}
}

func (l *fakeLog) Len() event.Offset {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Offset(len(l.evs))
}

func (l *fakeLog) Read(_ context.Context, from event.Offset, limit int, _ ...session.ReadOption) ([]event.Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.evs[from:min(int(from)+limit, len(l.evs))]), nil
}

// TestCloseOnResumeEndsRunsLeftOpen: a log holding a run no engine holds (its
// host ended during it) gets run-end interrupted; a run this engine still
// holds is left alone.
func TestCloseOnResumeEndsRunsLeftOpen(t *testing.T) {
	r := newRig(t)
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r.e.CloseOnResume(context.Background(), r.log); err != nil || len(got) != 0 {
		t.Fatalf("closed a live run: %v %v", got, err)
	}
	crashed := &fakeLog{evs: r.log.events()}
	fresh := newRig(t)
	got, err := fresh.e.CloseOnResume(context.Background(), crashed)
	if err != nil || len(got) != 1 || got[0] != run.Info().ID {
		t.Fatalf("closed %v, %v", got, err)
	}
	var s workflow.Runs
	for _, ev := range crashed.events() {
		s, _ = workflow.ApplyRuns(s, ev)
	}
	row, _ := s.Run(run.Info().ID)
	if row.State != workflow.StateSettled || row.Stop != workflow.StopInterrupted || len(s.Open()) != 0 {
		t.Fatalf("row %+v", row)
	}
	if again, _ := fresh.e.CloseOnResume(context.Background(), crashed); len(again) != 0 {
		t.Fatalf("closed twice: %v", again)
	}
	r.tree.exit(0)
	settled(t, run)
}

// TestCommittedModeEventIsRead: only a valid committed sandbox/mode is a
// policy change the component acts on.
func TestCommittedModeEventIsRead(t *testing.T) {
	if m, ok := engine.NarrowedMode(sandbox.ModeEventType, `{"mode":"read-only","by":"user"}`); !ok || m != sandbox.ReadOnly {
		t.Fatalf("read-only: %q %v", m, ok)
	}
	for _, c := range [][2]string{{"tool/call", `{"mode":"read-only"}`}, {sandbox.ModeEventType, `{"mode":"bogus"}`}, {sandbox.ModeEventType, `{`}} {
		if _, ok := engine.NarrowedMode(c[0], c[1]); ok {
			t.Fatalf("%v read as a mode change", c)
		}
	}
}

// TestRunDirectoryIsBelowTheSessionScratch: under workspace-write the script
// and its args go below the policy's scratch root, which a confiner that hides
// the host's temporary directory binds back; the directory goes with the run.
func TestRunDirectoryIsBelowTheSessionScratch(t *testing.T) {
	r := newRig(t)
	scratch := t.TempDir()
	pol, err := (&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Scratch: scratch}).Resolve(context.Background(), sandbox.Request{Session: owner.Session})
	if err != nil {
		t.Fatal(err)
	}
	q := r.req()
	q.Policy, q.Args = pol, []byte(`[1]`)
	run, err := r.e.Start(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	script := r.tree.launch.Argv[len(r.tree.launch.Argv)-1]
	if filepath.Dir(filepath.Dir(script)) != scratch || !strings.HasPrefix(filepath.Base(filepath.Dir(script)), "dsh-workflow-wf-") {
		t.Fatalf("script %s is not in a run directory below the scratch %s", script, scratch)
	}
	r.tree.exit(0)
	settled(t, run)
	if left, _ := os.ReadDir(scratch); len(left) != 0 {
		t.Fatalf("the scratch keeps %v", left)
	}
}
