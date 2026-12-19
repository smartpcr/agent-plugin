//go:build e2e

// Package m5xcprobe is the out-of-process half of the DSH-M5 external-children
// e2e scenarios (Stage 5.1, C187, P-19), in
// test/e2e/harness-DSH-M5/external_children_client_tools_connectors_and_authored_plugins_external_process_children_test.go.
// That suite builds this package with "go test -c -tags e2e" and runs the
// binary in one phase per M5XC_MODE; the binary writes its findings as JSON to
// M5XC_REPORT. Started with stubacp.Env set, the binary is a stubacp child
// instead, and writes started-<pid>, and hanging-<pid> once it hangs, into
// M5XC_STUB_DIR.
//
// It lives in the module so that "go vet -tags=e2e ./..." (the harness vet
// gate) and gopls type-check it against the current subagent API.
package m5xcprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/acp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/sdkchild"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

var bg = context.Background()

const route = "r/sub"

// strayLife bounds the hang-on-cancel stub and its descendant. It is the
// probe's own -test.timeout: no scenario waits on them longer, so in a passing
// run the ladder's kill always comes first.
const strayLife = 5 * time.Minute

// fakeRoute is the testhook route of a dsh child.
var fakeRoute = &agent.ModelSelection{Route: "fake", Model: "scripted"}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("M5XC_GRANDCHILD") != "" {
		// The stub's descendant: it ignores stop signals and only the
		// ladder's kill of the whole tree ends it, or strayLife if a failed
		// scenario never reached the kill.
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		end := time.After(strayLife)
		for {
			select {
			case <-sig:
			case <-end:
				os.Exit(3)
			}
		}
	}
	if raw, ok := os.LookupEnv(stubacp.Env); ok {
		os.Exit(serveStub(raw))
	}
	os.Exit(m.Run())
}

func mark(name string) {
	if dir := os.Getenv("M5XC_STUB_DIR"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, name+"-"+strconv.Itoa(os.Getpid())), nil, 0o600)
	}
}

// hangWatch marks the stub hanging once it has written stubacp.Hanging.
type hangWatch struct {
	w    io.Writer
	once sync.Once
}

func (h *hangWatch) Write(p []byte) (int, error) {
	n, err := h.w.Write(p)
	if bytes.Contains(p, []byte(stubacp.Hanging)) {
		h.once.Do(func() { mark("hanging") })
	}
	return n, err
}

// serveStub is stubacp.Main with the markers; it must serve the script exactly
// as Main does.
func serveStub(raw string) int {
	mark("started")
	var s stubacp.Script
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		fmt.Fprintln(os.Stderr, "stubacp:", err)
		return 2
	}
	if s.HangOnCancel {
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
		// stubacp hangs forever; this stub runs in its own process group, so
		// a probe killed before the ladder would leave it running.
		time.AfterFunc(strayLife, func() { os.Exit(3) })
	}
	if os.Getenv("M5XC_TREE") != "" {
		if err := startGrandchild(); err != nil {
			fmt.Fprintln(os.Stderr, "stubacp: grandchild:", err)
			return 2
		}
	}
	if err := stubacp.Serve(bg, s, os.Stdin, &hangWatch{w: os.Stdout}); err != nil {
		fmt.Fprintln(os.Stderr, "stubacp:", err)
		return 1
	}
	return 0
}

// startGrandchild starts this binary as the stub's descendant and writes its
// pid to grandchild-<stub pid>. It is not waited for: the stub must hang or
// end exactly as stubacp's own would.
func startGrandchild() error {
	cmd := exec.Command(must(os.Executable()))
	cmd.Env = []string{"M5XC_GRANDCHILD=1"}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	name := filepath.Join(os.Getenv("M5XC_STUB_DIR"), "grandchild-"+strconv.Itoa(os.Getpid()))
	if err := os.WriteFile(name+".tmp", []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

type env struct {
	t    *testing.T
	root *cordis.Context
	reg  agent.Registry
	sess session.Service
	rt   subagent.Runtime
	hr   human.Registry
}

// newEnv is the delegate/subagent tests' env: the manager over st, a driver
// factory and the fake route r/sub, whose replies are all optional.
func newEnv(t *testing.T, st store.Store, cfg subagent.Config, replies ...string) *env {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		check(must(root.Use(c, cordis.None{})).Wait())
	}
	check(must(root.Use(prompt.Component, prompt.Defaults())).Wait())
	var tsvc tools.Service
	var ps *prompt.Service
	check(must(root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
		if tsvc, err = tools.Key.Get(c); err != nil {
			return err
		}
		ps, err = prompt.Key.Get(c)
		return err
	})).Wait())
	models := llm.New(llm.WithInterception(root))
	var turns []fakemodel.Turn
	for _, r := range replies {
		turn := fakemodel.Reply(r)
		turn.Optional = true
		turns = append(turns, turn)
	}
	fakemodel.Register(t, models, route, fakemodel.NewTransport(t, turns...))
	e := &env{t: t, root: root, reg: agent.NewRegistry(root), hr: human.New()}
	e.sess = session.NewService(root, st, session.Config{})
	f := must(driver.NewFactory(driver.FactoryOptions{Context: root, Scopes: scope.NewTable(root), Models: models, Tools: tsvc, Prompt: ps, Sessions: e.sess}))
	must(e.reg.SetFactory(root, f))
	e.rt = subagent.New(e.reg, subagent.WithInteractions(e.hr),
		subagent.WithSandbox(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}),
		subagent.WithSessions(e.sess), subagent.WithConfig(cfg))
	return e
}

func (e *env) rootAgent(id session.ID) agent.Ref {
	return must(e.reg.Create(e.root, agent.CreateOptions{Session: id, Model: agent.ModelSelection{Route: route}})).Agent().Ref()
}

func (e *env) resume(id session.ID) agent.Ref {
	return must(e.reg.Resume(e.root, agent.CreateOptions{Session: id, Model: agent.ModelSelection{Route: route}})).Agent().Ref()
}

func (e *env) component(name string) (*cordis.Fiber, *cordis.Context) {
	var c *cordis.Context
	f := must(e.root.Apply(name, func(ctx *cordis.Context) error { c = ctx; return nil }))
	check(f.Wait())
	return f, c
}

func (e *env) ledger(root session.ID) []map[string]any {
	r, done := mustRead(e.sess.OpenRead(bg, root))
	defer done()
	var runs []map[string]any
	for _, x := range must(subagent.ReadLedger(bg, r)).Runs {
		runs = append(runs, map[string]any{"run": x.Run, "child": string(x.Child), "creator": string(x.Creator), "depth": x.Depth,
			"kind": x.Kind, "provider": x.Provider, "settled": x.Settled, "stop": string(x.Stop), "cleanup": string(x.Cleanup)})
	}
	return runs
}

func mustRead(r session.ReadSession, done func(), err error) (session.ReadSession, func()) {
	check(err)
	return r, done
}

func openHome(t *testing.T) store.Store {
	st := must(sqlite.OpenHome(bg, home.New(os.Getenv("M5XC_HOME"))))
	t.Cleanup(func() { _ = st.Close(bg) })
	return st
}

func trusted(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
	return subprocesstest.Launch, nil
}

func grace() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("M5XC_GRACE")); err == nil {
		return d
	}
	return 2 * time.Second
}

// stubRunner is the acp provider over this binary re-executed as stubacp,
// with env added to the child's environment.
func stubRunner(s stubacp.Script, perm acp.Permission, env ...string) subagent.Runner {
	return must(acp.New(acp.Options{
		Config: acp.Config{Command: must(os.Executable()), Permission: perm, StopGrace: grace(),
			Env: append([]string{stubacp.Env + "=" + string(must(json.Marshal(s))), "M5XC_STUB_DIR=" + os.Getenv("M5XC_STUB_DIR")}, env...)},
		Prepare: trusted,
	}))
}

// sdkRunner is the dsh-sdk provider over M5XC_DSH on the host's own home.
func sdkRunner() subagent.Runner {
	return must(sdkchild.New(sdkchild.Options{
		Config: sdkchild.Config{Binary: os.Getenv("M5XC_DSH"), Home: sdkchild.HomeSame, StopGrace: grace(),
			Env: []string(subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}))},
		HostHome: os.Getenv("M5XC_HOME"),
		Prepare:  trusted,
	}))
}

// recording is a Runner that keeps what it was asked to start. continuable
// claims a resumable provider, so a resume is not refused for want of one.
type recording struct {
	subagent.Runner
	continuable bool
	mu          sync.Mutex
	reqs        []subagent.RunRequest
	got         chan subagent.Running
}

func record(r subagent.Runner, continuable bool) *recording {
	return &recording{Runner: r, continuable: continuable, got: make(chan subagent.Running, 8)}
}

func (r *recording) Capabilities() subagent.Capabilities {
	c := r.Runner.Capabilities()
	c.Continuable = c.Continuable || r.continuable
	return c
}

func (r *recording) Start(ctx context.Context, req subagent.RunRequest) (subagent.Running, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	x, err := r.Runner.Start(ctx, req)
	if err == nil {
		r.got <- x
	}
	return x, err
}

func (r *recording) starts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

func (r *recording) first(t *testing.T) (subagent.RunRequest, subagent.Running) {
	select {
	case x := <-r.got:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.reqs[0], x
	case <-time.After(time.Minute):
		t.Fatal("the runner started no child")
	}
	panic("unreachable")
}

func reqMap(q subagent.RunRequest) map[string]any {
	return map[string]any{"child": string(q.Child), "resume": q.Resume, "depth": q.Depth,
		"creator": string(q.Creator.Session), "root": string(q.Root), "prompt": q.Prompt}
}

func settle(t *testing.T, a subagent.Activation) map[string]any {
	ctx, cancel := context.WithTimeout(bg, 2*time.Minute)
	defer cancel()
	r, err := a.Result(ctx)
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	return map[string]any{"stop": string(r.Stop), "output": r.Output, "diagnostic": r.Diagnostic, "cleanup": string(r.Cleanup)}
}

func errMap(err error) map[string]any {
	if err == nil {
		return nil
	}
	m := map[string]any{"text": err.Error(), "notInTree": errors.Is(err, subagent.ErrNotInTree)}
	var se *subagent.Error
	if errors.As(err, &se) {
		m["code"] = string(se.Code)
	}
	return m
}

func markers(prefix string) int {
	ents, _ := os.ReadDir(os.Getenv("M5XC_STUB_DIR"))
	n := 0
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), prefix+"-") {
			n++
		}
	}
	return n
}

func waitFile(t *testing.T, path string, within time.Duration) {
	ctx, cancel := context.WithTimeout(bg, within)
	defer cancel()
	procwait.Until(ctx, t, func() bool { _, err := os.Stat(path); return err == nil })
}

// readSettled reads a file another process renamed into place, retrying a
// read refused while it is still held (a Windows sharing violation).
func readSettled(t *testing.T, path string) []byte {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	var b []byte
	var err error
	_ = procwait.Poll(ctx, func() bool { b, err = os.ReadFile(path); return err == nil })
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func write(path string, v any) error {
	if path == "" {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(map[string]any{"panic": err.Error()})
	}
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func TestM5XCProbe(t *testing.T) {
	if os.Getenv("M5XC_MODE") == "" {
		t.Skip("the DSH-M5 external-children e2e suite runs this probe with M5XC_MODE set")
	}
	out := map[string]any{"mode": os.Getenv("M5XC_MODE")}
	defer func() {
		if r := recover(); r != nil {
			out["panic"] = fmt.Sprint(r)
			t.Errorf("panic: %v", r)
		}
		if err := write(os.Getenv("M5XC_REPORT"), out); err != nil {
			t.Errorf("report: %v", err)
		}
	}()
	switch os.Getenv("M5XC_MODE") {
	case "cancel":
		cancelMode(t, out)
	case "approval":
		approvalMode(t, out)
	case "dshstart":
		dshStart(t, out)
	case "dshresume":
		dshResume(t, out)
	case "root":
		e := newEnv(t, openHome(t), subagent.Config{})
		out["root"] = string(e.rootAgent(session.ID(os.Getenv("M5XC_ROOT"))).Session)
	case "restartsetup":
		restartSetup(t, out)
	case "restartreopen":
		restartReopen(t, out)
	default:
		t.Fatalf("unknown mode %q", os.Getenv("M5XC_MODE"))
	}
}

// cancelMode starts child x of lead in the owner fiber "turn" on a stub that
// hangs, reports ready once it hangs, and on M5XC_CONTROL disposes the turn.
func cancelMode(t *testing.T, out map[string]any) {
	e := newEnv(t, memstore.New(), subagent.Config{})
	lead := e.rootAgent("lead")
	turn, c := e.component("turn")
	rec := record(stubRunner(stubacp.Script{HangOnCancel: true}, acp.PermissionReject, "M5XC_TREE=1"), false)
	act := must(e.rt.Start(c, subagent.Spec{Session: "x", Prompt: "work", Creator: lead, Runner: rec}))
	_, x := rec.first(t)
	pid := x.(interface{ Pid() int }).Pid()
	out["pid"] = pid
	dir := os.Getenv("M5XC_STUB_DIR")
	waitFile(t, filepath.Join(dir, "hanging-"+strconv.Itoa(pid)), time.Minute)
	gpid := must(strconv.Atoi(string(readSettled(t, filepath.Join(dir, "grandchild-"+strconv.Itoa(pid))))))
	out["grandchild"] = gpid
	check(write(os.Getenv("M5XC_READY"), map[string]any{"pid": pid, "grandchild": gpid}))
	waitFile(t, os.Getenv("M5XC_CONTROL"), 2*time.Minute)
	// stubGone is how long after the cancel the stub itself exited, to show
	// it outlived every rung before the kill.
	t0 := time.Now()
	stubGone := make(chan time.Duration, 1)
	polled := make(chan struct{})
	t.Cleanup(func() { <-polled })
	go func() {
		defer close(polled)
		ctx, cancel := context.WithTimeout(bg, 2*time.Minute)
		defer cancel()
		if procwait.Poll(ctx, func() bool { return subprocesstest.Exited(pid) }) == nil {
			stubGone <- time.Since(t0)
		}
		close(stubGone)
	}()
	turn.Dispose()
	_ = turn.Wait()
	out["result"] = settle(t, act)
	out["exited"] = subprocesstest.Exited(pid)
	out["grandchildExited"] = subprocesstest.Exited(gpid)
	if d, ok := <-stubGone; ok {
		out["stubGoneMs"] = d.Milliseconds()
	}
	sr := x.(interface{ StopRecord() subprocess.StopRecord }).StopRecord()
	var rungs []map[string]any
	var beforeKill time.Duration
	for _, r := range sr.Rungs {
		rungs = append(rungs, map[string]any{"rung": string(r.Rung), "ran": r.Ran, "gone": r.Gone, "note": r.Note})
		if r.Rung != subprocess.RungKill {
			beforeKill += r.Took
		}
	}
	out["killAtMs"] = beforeKill.Milliseconds()
	out["survivors"] = fmt.Sprint(sr.Survivors)
	out["rungs"] = rungs
	out["cause"] = fmt.Sprint(sr.Cause)
	out["ledger"] = e.ledger("lead")
}

// approver answers every item with outcome and keeps what it was shown.
type approver struct {
	reg     human.Registry
	outcome human.Outcome
	mu      sync.Mutex
	seen    []human.Item
}

func (a *approver) Deliver(_ context.Context, it human.Item) error {
	a.mu.Lock()
	a.seen = append(a.seen, it)
	a.mu.Unlock()
	go func() {
		_ = a.reg.Answer(bg, human.Actor{Channel: "ui", Name: "op"}, it.ID, human.Answer{Outcome: a.outcome})
	}()
	return nil
}

func (a *approver) Withdraw(human.ID, human.Reason) {}

func approvalMode(t *testing.T, out map[string]any) {
	e := newEnv(t, memstore.New(), subagent.Config{})
	lead := e.rootAgent("lead")
	ans := &approver{reg: e.hr, outcome: human.Outcome(os.Getenv("M5XC_OUTCOME"))}
	must(e.hr.RegisterAnswerer(e.root, "ui", ans))
	must(e.hr.Bind(e.root, lead, human.Binding{Channel: "ui"}))
	_, c := e.component("C")
	script := stubacp.Script{Replies: []string{"done"}, Approval: &acpwire.Permission{ToolCallID: "call-1", Title: "write a file",
		Options: []acpwire.PermissionOption{{ID: "yes", Name: "Allow", Kind: acpwire.AllowOnce}, {ID: "no", Name: "Reject", Kind: acpwire.RejectOnce}}}}
	act := must(e.rt.Start(c, subagent.Spec{Session: "x", Prompt: "write the file", Creator: lead, Runner: stubRunner(script, acp.PermissionAsk)}))
	out["result"] = settle(t, act)
	ans.mu.Lock()
	defer ans.mu.Unlock()
	var asked []map[string]any
	for _, it := range ans.seen {
		p, _ := it.Payload.(approval.Prompt)
		asked = append(asked, map[string]any{"kind": string(it.Kind), "session": string(it.Session),
			"to": string(it.To.Agent.Session), "call": it.Call, "display": p.Display})
	}
	out["asked"] = asked
	out["started"] = markers("started")
	out["ledger"] = e.ledger("lead")
}

// dshStart starts child kid-1 of M, a member of root lead, on dsh at depth 2,
// reports ready and waits to be killed.
func dshStart(t *testing.T, out map[string]any) {
	e := newEnv(t, openHome(t), subagent.Config{MaxDepth: 2})
	lead := e.rootAgent("lead")
	m := must(e.reg.Create(e.root, agent.CreateOptions{Session: "M", Parent: lead, Depth: 1, Model: agent.ModelSelection{Route: route}})).Agent().Ref()
	_, c := e.component("C")
	rec := record(sdkRunner(), false)
	must(e.rt.Start(c, subagent.Spec{Session: "kid-1", Prompt: "first task", Creator: m, Runner: rec, Model: fakeRoute}))
	q, x := rec.first(t)
	check(write(os.Getenv("M5XC_READY"), map[string]any{"pid": x.(interface{ Pid() int }).Pid(), "req": reqMap(q)}))
	<-time.After(10 * time.Minute)
}

// dshResume resumes lead and then kid-1 on dsh, naming lead rather than M as
// the creator: the run must still be M's at depth 2, as recorded at its start
// (P-19). M itself is not resumed.
func dshResume(t *testing.T, out map[string]any) {
	e := newEnv(t, openHome(t), subagent.Config{MaxDepth: 2})
	lead := e.resume("lead")
	_, c := e.component("C")
	rec := record(sdkRunner(), false)
	act, err := e.rt.Start(c, subagent.Spec{Session: "kid-1", Resume: true, Prompt: "second task", Creator: lead, Runner: rec, Model: fakeRoute})
	if err != nil {
		out["startErr"] = errMap(err)
		return
	}
	out["result"] = settle(t, act)
	if rec.starts() > 0 {
		q, _ := rec.first(t)
		out["req"] = reqMap(q)
	}
	out["ledger"] = e.ledger("lead")
	r, done := mustRead(e.sess.OpenRead(bg, "kid-1"))
	defer done()
	h := r.Header()
	out["header"] = map[string]any{"id": h.ID, "origin": h.Origin, "creator": h.Creator, "depth": h.DelegationDepth}
	var b strings.Builder
	for _, ev := range must(r.Read(bg, 0, 0)) {
		b.WriteString(ev.Raw() + ev.ColdRaw() + "\n")
	}
	out["log"] = b.String()
}

// restartSetup: root R, member M of R, and M's stubacp child C, all settled.
func restartSetup(t *testing.T, out map[string]any) {
	e := newEnv(t, openHome(t), subagent.Config{MaxDepth: 2}, "m done", "m done", "m done")
	r := e.rootAgent("R")
	_, c := e.component("C")
	rec := record(stubRunner(stubacp.Script{Replies: []string{"c done"}}, acp.PermissionReject), false)
	var cAct subagent.Activation
	s := subagent.Spec{Session: "M", Prompt: "delegate to C", Creator: r, Model: &agent.ModelSelection{Route: route}}
	s.Setup = func(_ *cordis.Context, ag agent.Agent) (func() error, error) {
		var err error
		cAct, err = e.rt.Start(c, subagent.Spec{Session: "C", Prompt: "child task", Creator: ag.Ref(), Runner: rec})
		return nil, err
	}
	m := must(e.rt.Start(c, s))
	out["m"] = settle(t, m)
	if cAct == nil {
		t.Fatal("M did not start C")
	}
	out["c"] = settle(t, cAct)
	out["started"] = markers("started")
	out["ledger"] = e.ledger("R")
}

// restartReopen: a new manager on the same home; M and R2 each message C and
// R2 resumes C.
func restartReopen(t *testing.T, out map[string]any) {
	e := newEnv(t, openHome(t), subagent.Config{MaxDepth: 2}, "ok", "ok", "ok")
	m := e.resume("M")
	r2 := e.resume("R2")
	_, c2 := e.component("C2")
	out["markers0"] = markers("started")
	receipt, err := e.rt.Send(c2, m, "C", subagent.Message{Text: "hello C, from M"})
	out["sendM"] = errMap(err)
	out["sendMReceipt"] = receipt.MessageID
	tree, err := e.rt.Tree(bg, "C")
	out["treeErr"] = errMap(err)
	var members []map[string]any
	for _, x := range tree {
		members = append(members, map[string]any{"session": string(x.Session), "creator": string(x.Creator), "depth": x.Depth, "status": string(x.Status)})
	}
	out["tree"] = members
	out["markers1"] = markers("started")
	_, err = e.rt.Send(c2, r2, "C", subagent.Message{Text: "hello C, from R2"})
	out["sendR2"] = errMap(err)
	out["markers2"] = markers("started")
	rec := record(stubRunner(stubacp.Script{Replies: []string{"again"}}, acp.PermissionReject), true)
	_, err = e.rt.Start(c2, subagent.Spec{Session: "C", Resume: true, Prompt: "again", Creator: r2, Runner: rec})
	out["resumeR2"] = errMap(err)
	out["markers3"] = markers("started")
	out["resumeStarts"] = rec.starts()
}
