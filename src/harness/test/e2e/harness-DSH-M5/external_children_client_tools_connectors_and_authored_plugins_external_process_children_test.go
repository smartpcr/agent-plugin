//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// Stage 5.1 (C187, P-19): external process children. The manager, the acp and
// dsh-sdk providers, package external and testkit/stubacp are not on main
// yet. The scenarios reach them through m5xcProbe, a test package compiled
// into the harness module through a -overlay file, so this package compiles
// either way. Until C187 lands, every scenario fails because the probe does
// not build, and the error names what is missing.
//
// TODO(C187): once delegate/subagent/{acp,external,sdkchild} and
// testkit/stubacp are on main, the probe can move into the module as a real
// test package.

// m5xcT is the suite's *testing.T. Programs, temp dirs and homes are cleaned
// up when it ends.
var m5xcT *testing.T

const (
	// m5xcProbeDir is the probe's overlay-only package directory under the
	// module root. No such directory exists on disk.
	m5xcProbeDir = "internal/delegate/subagent/zz_e2e_m5xc_probe"
	// m5xcGrace is the stop grace of the cancel scenario's child.
	m5xcGrace = time.Second
	// m5xcBound bounds one probe run and every wait on a child.
	m5xcBound = 3 * time.Minute
)

var (
	m5xcProbeOnce = new(sync.Once)
	m5xcProbePath string
	m5xcProbeErr  error
)

// m5xcProbeSource is the probe: one test, TestM5XCProbe, whose M5XC_MODE
// picks a phase. It writes its findings as JSON to M5XC_REPORT. Started with
// STUBACP_SCRIPT set, the binary is a stubacp child instead. That child
// writes started-<pid>, and hanging-<pid> once it hangs, into M5XC_STUB_DIR.
const m5xcProbeSource = `package probe_test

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
		// ladder's kill of the whole tree ends it. It sleeps rather than
		// blocks forever, which the runtime would call a deadlock.
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
		for {
			time.Sleep(time.Hour)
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

func trusted(context.Context, sandbox.Mode, []string) (sandbox.Launch, error) { return subprocesstest.Launch, nil }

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
	go func() {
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
	go func() { _ = a.reg.Answer(bg, human.Actor{Channel: "ui", Name: "op"}, it.ID, human.Answer{Outcome: a.outcome}) }()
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
`

// m5xcGoTool is the running test's own toolchain, or the go on PATH. If
// neither exists, the scenario fails; it is not skipped.
func m5xcGoTool() (string, error) {
	name := "go"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if root := runtime.GOROOT(); root != "" {
		p := filepath.Join(root, "bin", name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	if p, err := exec.LookPath("go"); err == nil {
		return p, nil
	}
	return "", errors.New("fail (preflight: go-toolchain): no go tool in GOROOT or on PATH")
}

// m5xcGoEnv is the environment the harness gate runs the go command with: the
// workspace off and no inherited GOFLAGS.
func m5xcGoEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "GOWORK") && !strings.EqualFold(k, "GOFLAGS") {
			env = append(env, e)
		}
	}
	return append(env, "GOWORK=off", "GOFLAGS=")
}

// m5xcProbe builds the probe test binary once per suite run (m5xcT).
func m5xcProbe() (string, error) {
	m5xcProbeOnce.Do(func() { m5xcProbePath, m5xcProbeErr = m5xcBuildProbe() })
	return m5xcProbePath, m5xcProbeErr
}

func m5xcBuildProbe() (string, error) {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	dir := filepath.Join(mod, filepath.FromSlash(m5xcProbeDir))
	if _, err := os.Stat(dir); err == nil {
		return "", fmt.Errorf("%s exists on disk; the probe is overlay-only", m5xcProbeDir)
	}
	tmp := m5xcT.TempDir()
	src := filepath.Join(tmp, "probe_test.go")
	if err := os.WriteFile(src, []byte(m5xcProbeSource), 0o644); err != nil {
		return "", err
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(dir, "probe_test.go"): src}})
	if err != nil {
		return "", err
	}
	overlayFile := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o644); err != nil {
		return "", err
	}
	tool, err := m5xcGoTool()
	if err != nil {
		return "", err
	}
	exe := filepath.Join(tmp, "m5xcprobe")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	// -vet=off: vet cannot chdir into a package that exists only in the overlay.
	cmd := exec.Command(tool, "test", "-c", "-vet=off", "-overlay="+overlayFile, "-o", exe, "./"+m5xcProbeDir)
	cmd.Dir, cmd.Env = mod, m5xcGoEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("the external-children probe did not build: C187 must provide delegate/subagent/acp, "+
			"delegate/subagent/external, delegate/subagent/sdkchild, subagent.Runner (Spec.Runner) and testkit/stubacp: %v\n%s", err, out)
	}
	return exe, nil
}

// m5xcState is one scenario's state.
type m5xcState struct {
	w       *m5World
	tmp     string
	stubDir string
	host    *launcher.Host
	ready   map[string]any
	report  map[string]any
	outcome string

	// Cancel: when the cancel was asked, and how the wait for the tree went.
	cancelAt  time.Time
	goneAfter time.Duration
	goneErr   error

	// dsh: the fake model of the child's profile.
	model    *httptest.Server
	mu       sync.Mutex
	bodies   []string
	first    chan struct{}
	release  chan struct{}
	childPid int

	// Restart.
	homeRoot string
	setup    map[string]any
}

func (s *m5xcState) init() {
	if s.tmp == "" {
		s.tmp = m5xcT.TempDir()
		s.stubDir = filepath.Join(s.tmp, "stub")
		_ = os.MkdirAll(s.stubDir, 0o700)
	}
}

func (s *m5xcState) path(name string) string { s.init(); return filepath.Join(s.tmp, name) }

// program is the probe in mode with env added; its report goes to
// report.json and its ready signal to ready.json in the scenario's temp dir.
func (s *m5xcState) program(mode string, env ...string) (launcher.Program, error) {
	exe, err := m5xcProbe()
	if err != nil {
		return launcher.Program{}, err
	}
	s.init()
	for _, f := range []string{"report.json", "ready.json"} {
		_ = os.Remove(s.path(f))
	}
	env = append(env, "M5XC_MODE="+mode, "M5XC_REPORT="+s.path("report.json"), "M5XC_READY="+s.path("ready.json"),
		"M5XC_STUB_DIR="+s.stubDir, "M5XC_CONTROL="+s.path("cancel"))
	return launcher.Program{Argv: []string{exe, "-test.run", "^TestM5XCProbe$", "-test.v", "-test.count=1", "-test.timeout", "5m"},
		Env: env, Dir: s.tmp}, nil
}

// m5xcSettle bounds the retry of a read refused while the file is held.
const m5xcSettle = 30 * time.Second

// m5xcReadSettled reads a file the probe wrote and renamed into place. On
// Windows a read right after the rename can be refused with a sharing
// violation while another process (a scanner) still holds the new file, so
// any refusal other than not-exist is retried for up to m5xcSettle.
func m5xcReadSettled(path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), m5xcSettle)
	defer cancel()
	var b []byte
	var err error
	_ = procwait.Poll(ctx, func() bool {
		b, err = os.ReadFile(path)
		return err == nil || errors.Is(err, fs.ErrNotExist)
	})
	return b, err
}

func m5xcReadJSON(path string) (map[string]any, error) {
	b, err := m5xcReadSettled(path)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

// run runs the probe in mode to its end and reads its report; a probe that
// failed fails the step with its output.
func (s *m5xcState) run(mode string, env ...string) (map[string]any, error) {
	p, err := s.program(mode, env...)
	if err != nil {
		return nil, err
	}
	h, err := launcher.Run(m5xcT, m5xcBound, p)
	if err != nil {
		return nil, fmt.Errorf("probe %s: %w\n%s%s", mode, err, h.Stdout.String(), h.Stderr.String())
	}
	return s.finish(mode, h)
}

func (s *m5xcState) finish(mode string, h *launcher.Host) (map[string]any, error) {
	rep, err := m5xcReadJSON(s.path("report.json"))
	if err != nil || h.Process.ExitCode() != 0 {
		return rep, fmt.Errorf("probe %s exited %d (report: %v)\n%s%s", mode, h.Process.ExitCode(), err, h.Stdout.String(), h.Stderr.String())
	}
	return rep, nil
}

// spawn starts the probe in mode and waits until its ready signal parses
// (m5xcReadJSON retries a read refused while the file is held). A probe that
// exits first, or a wait past the bound, fails with the facts that tell those
// apart: the wait's error, the probe's exit and code, the last read's error,
// its report and its output.
func (s *m5xcState) spawn(mode string, env ...string) error {
	p, err := s.program(mode, env...)
	if err != nil {
		return err
	}
	s.host = launcher.Spawn(m5xcT, p)
	ctx, cancel := context.WithTimeout(context.Background(), m5xcBound)
	defer cancel()
	ready := s.path("ready.json")
	var readErr error
	reads := 0
	try := func() bool {
		reads++
		s.ready, readErr = m5xcReadJSON(ready)
		return readErr == nil && s.ready != nil
	}
	err = procwait.Poll(ctx, func() bool { return try() || s.host.Await(0) })
	if readErr == nil && s.ready != nil {
		return nil
	}
	if s.host.Await(0) && try() {
		return nil
	}
	report, repErr := m5xcReadSettled(s.path("report.json"))
	return fmt.Errorf("probe %s never became ready after %v (wait: %v; probe exited: %t, exit code %d; "+
		"last of %d reads of ready.json: %v; report.json: %s %v)\nstdout:\n%s\nstderr:\n%s",
		mode, time.Since(s.host.Started).Round(time.Millisecond), err, s.host.Await(0), s.host.Process.ExitCode(),
		reads, readErr, report, repErr, s.host.Stdout.String(), s.host.Stderr.String())
}

func m5xcObj(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }
func m5xcStr(m map[string]any, k string) string         { v, _ := m[k].(string); return v }
func m5xcInt(m map[string]any, k string) int            { v, _ := m[k].(float64); return int(v) }
func m5xcBool(m map[string]any, k string) bool          { v, _ := m[k].(bool); return v }

func m5xcList(m map[string]any, k string) []map[string]any {
	var out []map[string]any
	l, _ := m[k].([]any)
	for _, x := range l {
		if o, ok := x.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

// ---- Scenario: Cancelled ACP child leaves no process ----

func (s *m5xcState) hangingChild(secs int) error {
	if time.Duration(secs)*time.Second != m5xcGrace {
		return fmt.Errorf("the scenario's grace is %v", m5xcGrace)
	}
	return s.spawn("cancel", "M5XC_GRACE="+m5xcGrace.String())
}

// m5xcLadder bounds the stop ladder: each of its rungs waits at most the grace.
var m5xcLadder = time.Duration(len(subprocess.Rungs)) * m5xcGrace

func (s *m5xcState) cancelTurn() error {
	pids := []int{m5xcInt(s.ready, "pid"), m5xcInt(s.ready, "grandchild")}
	for _, pid := range pids {
		if pid <= 0 || !subprocesstest.Alive(pid) {
			return fmt.Errorf("before the cancel, the child's tree %v (stub, descendant) is not all alive: %v", pids, s.ready)
		}
	}
	s.cancelAt = time.Now()
	if err := os.WriteFile(s.path("cancel"), nil, 0o600); err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(context.Background(), s.cancelAt.Add(m5xcLadder))
	defer cancel()
	s.goneErr = procwait.Poll(ctx, func() bool {
		for _, pid := range pids {
			if !subprocesstest.Exited(pid) {
				return false
			}
		}
		return true
	})
	if s.goneErr != nil {
		var alive []int
		for _, pid := range pids {
			if !subprocesstest.Exited(pid) {
				alive = append(alive, pid)
			}
		}
		s.goneErr = fmt.Errorf("%w; still alive: %v", s.goneErr, alive)
	}
	s.goneAfter = time.Since(s.cancelAt)
	if !s.host.Await(m5xcBound) {
		return fmt.Errorf("the probe did not end after the cancel\n%s", s.host.Stderr.String())
	}
	var err error
	s.report, err = s.finish("cancel", s.host)
	return err
}

func (s *m5xcState) ladderEndedChild() error {
	res := m5xcObj(s.report, "result")
	if m5xcStr(res, "stop") != "aborted" || m5xcStr(res, "cleanup") != "ok" || !strings.Contains(m5xcStr(res, "diagnostic"), "parent") {
		return fmt.Errorf("the cancelled child settled %v, want aborted by its parent with cleanup ok", res)
	}
	var killed bool
	for _, r := range m5xcList(s.report, "rungs") {
		killed = killed || (m5xcStr(r, "rung") == string(subprocess.RungKill) && m5xcBool(r, "ran"))
	}
	if !killed {
		return fmt.Errorf("the ladder's kill rung did not run on the child's tree: rungs %v", s.report["rungs"])
	}
	// The hang-on-cancel stub must outlive session/cancel and its input
	// closing: it may only leave once the rungs before the kill are done.
	gone, ok := s.report["stubGoneMs"].(float64)
	if !ok {
		return errors.New("the probe never saw the stub exit")
	}
	if killAt := m5xcInt(s.report, "killAtMs"); int(gone) < killAt {
		return fmt.Errorf("the hang-on-cancel stub exited %dms after the cancel, before the kill rung at %dms: rungs %v",
			int(gone), killAt, s.report["rungs"])
	}
	if runs := m5xcList(s.report, "ledger"); len(runs) != 1 || m5xcStr(runs[0], "provider") != "acp" || m5xcStr(runs[0], "stop") != "aborted" {
		return fmt.Errorf("lead's ledger %v, want one acp run settled aborted", runs)
	}
	return nil
}

func (s *m5xcState) treeGoneWithinLadder() error {
	if s.goneErr != nil {
		return fmt.Errorf("the child's tree (stub %v, descendant %v) outlived the ladder timeout %v: %w",
			s.ready["pid"], s.ready["grandchild"], m5xcLadder, s.goneErr)
	}
	if !m5xcBool(s.report, "exited") || !m5xcBool(s.report, "grandchildExited") {
		return fmt.Errorf("the probe still saw the child's tree after it settled: %v", s.report)
	}
	if sv := m5xcStr(s.report, "survivors"); sv != "<nil>" {
		return fmt.Errorf("the stop record names survivors: %s", sv)
	}
	return nil
}

// ---- Scenario Outline: ACP approval forwarded through Ask ----

func (s *m5xcState) approvingStub() error { s.outcome = ""; return nil }

func (s *m5xcState) answers(outcome string) error { s.outcome = outcome; return nil }

func (s *m5xcState) childRuns() error {
	var err error
	s.report, err = s.run("approval", "M5XC_OUTCOME="+s.outcome)
	return err
}

func (s *m5xcState) oneAskWithChildID() error {
	asked := m5xcList(s.report, "asked")
	if len(asked) != 1 {
		return fmt.Errorf("the root was asked %d times, want once: %v", len(asked), asked)
	}
	it := asked[0]
	if m5xcStr(it, "kind") != "approval" || m5xcStr(it, "session") != "x" || m5xcStr(it, "to") != "x" ||
		m5xcStr(it, "call") != "call-1" || m5xcStr(it, "display") != "write a file" {
		return fmt.Errorf("asked %v, want the approval of child x for call-1 \"write a file\"", it)
	}
	if n := m5xcInt(s.report, "started"); n != 1 {
		return fmt.Errorf("%d stub processes started, want 1", n)
	}
	return nil
}

func (s *m5xcState) childReplies(want string) error {
	if res := m5xcObj(s.report, "result"); m5xcStr(res, "stop") != "completed" || m5xcStr(res, "output") != want {
		return fmt.Errorf("the child settled %v, want completed with %q", res, want)
	}
	return nil
}

// ---- Scenario: dsh child resumes on the same home ----

func (s *m5xcState) fakeModel() error {
	s.first, s.release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.model = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, string(body))
		n := len(s.bodies)
		s.mu.Unlock()
		if n == 1 {
			// The first task's turn hangs until its host is killed.
			once.Do(func() { close(s.first) })
			select {
			case <-r.Context().Done():
			case <-s.release:
			}
			return
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(rw, "event: text\ndata: {\"text\":\"resumed answer\"}\n\n")
		fmt.Fprint(rw, "event: usage\ndata: {\"input\":3,\"output\":1}\n\n")
		fmt.Fprint(rw, "event: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}))
	temphome.Layer(m5xcT, s.w.home().Root(), profile.SDK,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: \""+s.model.URL+"\"\n")
	return nil
}

func (s *m5xcState) dshEnv() []string {
	return []string{"M5XC_HOME=" + s.w.home().Root(), "M5XC_DSH=" + s.w.bin, "M5XC_GRACE=2s"}
}

func (s *m5xcState) startDshChild() error {
	if s.w.bin == "" || s.model == nil {
		return errors.New("dsh is not built or the fake model is not routed")
	}
	if err := s.spawn("dshstart", s.dshEnv()...); err != nil {
		return err
	}
	s.childPid = m5xcInt(s.ready, "pid")
	select {
	case <-s.first:
		return nil
	case <-s.host.Process.Exited():
		return fmt.Errorf("the host ended before the child asked the model\n%s", s.host.Stderr.String())
	case <-time.After(m5xcBound):
		return fmt.Errorf("the dsh child never asked the model\n%s", s.host.Stderr.String())
	}
}

func (s *m5xcState) killHost() error {
	if err := s.host.Stop(); err != nil {
		return fmt.Errorf("launcher could not kill the host: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool { return subprocesstest.Exited(s.childPid) }); err != nil {
		return fmt.Errorf("the dsh child %d outlived its killed host: %w", s.childPid, err)
	}
	return nil
}

func (s *m5xcState) resumeDshChild() error {
	var err error
	s.report, err = s.run("dshresume", s.dshEnv()...)
	return err
}

func (s *m5xcState) sameSessionContinued() error {
	if e := m5xcObj(s.report, "startErr"); e != nil {
		return fmt.Errorf("the resume was refused: %v (P-19: an external child's creator and depth come from its subagent/started record)", e)
	}
	res := m5xcObj(s.report, "result")
	if m5xcStr(res, "stop") != "completed" || m5xcStr(res, "output") != "resumed answer" {
		return fmt.Errorf("the resumed child settled %v, want completed with \"resumed answer\"", res)
	}
	if q := m5xcObj(s.report, "req"); m5xcStr(q, "child") != "kid-1" || !m5xcBool(q, "resume") {
		return fmt.Errorf("the resumed run asked %v, want a resume of kid-1", q)
	}
	h, log := m5xcObj(s.report, "header"), m5xcStr(s.report, "log")
	if m5xcStr(h, "id") != "kid-1" || !strings.Contains(log, "first task") || !strings.Contains(log, "second task") {
		return fmt.Errorf("session kid-1 (header %v) does not hold both tasks:\n%s", h, log)
	}
	return nil
}

// depthAndCreatorFromLedger: kid-1 was started by M at depth 2 and resumed
// with lead named as its creator, so creator M and depth 2 can only come from
// its subagent/started record, never from the resume's Spec (depth 1, lead).
func (s *m5xcState) depthAndCreatorFromLedger() error {
	q := m5xcObj(s.report, "req")
	if m5xcInt(q, "depth") != 2 || m5xcStr(q, "creator") != "M" || m5xcStr(q, "root") != "lead" {
		return fmt.Errorf("the resumed run has depth %d, creator %q and root %q; want 2, M and lead from kid-1's subagent/started, not the resume's creator lead (P-19)",
			m5xcInt(q, "depth"), m5xcStr(q, "creator"), m5xcStr(q, "root"))
	}
	var spawn, resume map[string]any
	for _, r := range m5xcList(s.report, "ledger") {
		if m5xcStr(r, "child") != "kid-1" {
			continue
		}
		switch m5xcStr(r, "kind") {
		case "spawn":
			spawn = r
		case "resume":
			resume = r
		}
	}
	if spawn == nil || resume == nil {
		return fmt.Errorf("lead's ledger %v has no spawn and resume of kid-1", s.report["ledger"])
	}
	for _, r := range []map[string]any{spawn, resume} {
		if m5xcInt(r, "depth") != 2 || m5xcStr(r, "creator") != "M" || m5xcStr(r, "provider") != "dsh-sdk" {
			return fmt.Errorf("ledger run %v, want depth 2, creator M and provider dsh-sdk (P-19)", r)
		}
	}
	return nil
}

func (s *m5xcState) childHeaderHasNoCreator() error {
	if h := m5xcObj(s.report, "header"); m5xcStr(h, "creator") != "" || m5xcStr(h, "origin") != "" {
		return fmt.Errorf("the dsh child's own header %v names a creator or origin", h)
	}
	return nil
}

// ---- Scenario: Settled external child stays in its tree across restart ----

func (s *m5xcState) settledTree() error {
	s.homeRoot = temphome.New(m5xcT).Root()
	var err error
	if s.setup, err = s.run("restartsetup", "M5XC_HOME="+s.homeRoot); err != nil {
		return err
	}
	if c := m5xcObj(s.setup, "c"); m5xcStr(c, "stop") != "completed" || m5xcStr(c, "output") != "c done" {
		return fmt.Errorf("C settled %v, want completed with \"c done\"", c)
	}
	if n := m5xcInt(s.setup, "started"); n != 1 {
		return fmt.Errorf("%d stub processes started, want 1", n)
	}
	for _, r := range m5xcList(s.setup, "ledger") {
		if m5xcStr(r, "child") == "C" && m5xcStr(r, "creator") == "M" && m5xcInt(r, "depth") == 2 && m5xcBool(r, "settled") {
			return nil
		}
	}
	return fmt.Errorf("R's ledger %v holds no settled run of C created by M at depth 2", s.setup["ledger"])
}

func (s *m5xcState) secondRoot() error {
	rep, err := s.run("root", "M5XC_HOME="+s.homeRoot, "M5XC_ROOT=R2")
	if err == nil && m5xcStr(rep, "root") != "R2" {
		err = fmt.Errorf("root R2 was not created: %v", rep)
	}
	return err
}

func (s *m5xcState) reopenAndSend() error {
	var err error
	s.report, err = s.run("restartreopen", "M5XC_HOME="+s.homeRoot)
	return err
}

// m5xcResolvedSend are the outcomes M's message to C may have. Each is
// reached only after Send found C's root and compared it with M's: delivered
// (a receipt), refused because the settled acp child cannot be continued
// (unsupported-capability, nothing started), or refused because its target
// is not live (target-inactive). Any other error, ledger-unavailable or
// boundary-unavailable included, fails the scenario.
var m5xcResolvedSend = map[string]bool{"subagent/unsupported-capability": true, "subagent/target-inactive": true}

func (s *m5xcState) firstResolves() error {
	e := m5xcObj(s.report, "sendM")
	switch {
	case m5xcBool(e, "notInTree"):
		return fmt.Errorf("M's message to its own child C was refused %v (P-19: C must be found in R's subagent/started record)", e)
	case e == nil && m5xcStr(s.report, "sendMReceipt") == "":
		return errors.New("M's message to C returned no error and no receipt")
	case e != nil && !m5xcResolvedSend[m5xcStr(e, "code")]:
		return fmt.Errorf("M's message to C failed %v; want a receipt, or one of %v after C's tree was resolved", e, m5xcResolvedSend)
	case e != nil && m5xcInt(s.report, "markers1") != m5xcInt(s.report, "markers0"):
		return fmt.Errorf("M's refused message to C still started a child process: %v", e)
	}
	if e := m5xcObj(s.report, "treeErr"); e != nil {
		return fmt.Errorf("the tree of C: %v", e)
	}
	tree := m5xcList(s.report, "tree")
	if len(tree) == 0 || m5xcStr(tree[0], "session") != "R" {
		return fmt.Errorf("the tree of C is %v, want root R first", tree)
	}
	for _, x := range tree {
		if m5xcStr(x, "session") == "C" {
			if m5xcStr(x, "creator") != "M" || m5xcInt(x, "depth") != 2 {
				return fmt.Errorf("C in the tree %v, want creator M at depth 2", x)
			}
			return nil
		}
	}
	return fmt.Errorf("the tree %v does not list C", tree)
}

func (s *m5xcState) othersRefused() error {
	for _, k := range []string{"sendR2", "resumeR2"} {
		if e := m5xcObj(s.report, k); !m5xcBool(e, "notInTree") {
			return fmt.Errorf("%s gave %v, want subagent/not-in-tree", k, e)
		}
	}
	if a, b := m5xcInt(s.report, "markers1"), m5xcInt(s.report, "markers3"); a != b || m5xcInt(s.report, "resumeStarts") != 0 {
		return fmt.Errorf("R2's attempts started a child: %d stub processes before, %d after, %d runner starts", a, b, m5xcInt(s.report, "resumeStarts"))
	}
	return nil
}

func (s *m5xcState) cleanup() {
	if s.host != nil {
		_ = s.host.Stop()
	}
	if s.model != nil {
		close(s.release)
		s.model.Close()
	}
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_external_process_children(ctx *godog.ScenarioContext) {
	s := &m5xcState{w: newM5World(m5xcT)}
	m5SharedSteps(ctx, s.w)
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.cleanup()
		return c, nil
	})
	ctx.Step(`^stubacp in hang-on-cancel mode, with a descendant process that ignores stop signals, delegated a task with a stop grace of (\d+) seconds?$`, s.hangingChild)
	ctx.Step(`^the parent turn is cancelled$`, s.cancelTurn)
	ctx.Step(`^the stop ladder ends the child$`, s.ladderEndedChild)
	ctx.Step(`^procwait reports the child's process tree, its descendant included, gone within the ladder timeout$`, s.treeGoneWithinLadder)
	ctx.Step(`^stubacp requesting a file-write approval$`, s.approvingStub)
	ctx.Step(`^the root's answerer answers "([^"]*)"$`, s.answers)
	ctx.Step(`^the child runs$`, s.childRuns)
	ctx.Step(`^the root session receives one Ask with the child's id$`, s.oneAskWithChildID)
	ctx.Step(`^the answer reaches the child, which replies "([^"]*)"$`, s.childReplies)
	ctx.Step(`^the home's sdk profile routes the fake model to a local server$`, s.fakeModel)
	ctx.Step(`^a child session is started with dsh as the sdkchild binary$`, s.startDshChild)
	ctx.Step(`^the host is killed with launcher$`, s.killHost)
	ctx.Step(`^the child is resumed by a new host on the same home$`, s.resumeDshChild)
	ctx.Step(`^the resumed child continues the same session id$`, s.sameSessionContinued)
	ctx.Step(`^it runs with the depth and creator of its subagent/started record in the root's log$`, s.depthAndCreatorFromLedger)
	ctx.Step(`^the child's own header has no creator$`, s.childHeaderHasNoCreator)
	ctx.Step(`^a root R on a SQLite temp home whose member M started a stubacp child C that settled$`, s.settledTree)
	ctx.Step(`^a second root R2$`, s.secondRoot)
	ctx.Step(`^the manager is reopened on the same home and M sends a message to C, R2 sends a message to C, and R2 resumes C$`, s.reopenAndSend)
	ctx.Step(`^the first resolves C's creator to M and its root to R from R's subagent/started record$`, s.firstResolves)
	ctx.Step(`^the second and third are refused subagent/not-in-tree with no child process started$`, s.othersRefused)
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_external_process_children(t *testing.T) {
	// The probe lives in t's TempDir, so each run (e.g. -count=N) rebuilds it.
	m5xcT, m5xcProbeOnce = t, new(sync.Once)
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_external_process_children,
		Options:             &godog.Options{Format: "pretty", Paths: []string{"external_children_client_tools_connectors_and_authored_plugins_external_process_children.feature"}, TestingT: t},
	}
	if suite.Run() != 0 {
		t.Fatal("the external process children scenarios failed")
	}
}
