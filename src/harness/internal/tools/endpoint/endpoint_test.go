package endpoint_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// recLog is a tools.Log that keeps every draft in memory.
type recLog struct {
	mu     sync.Mutex
	drafts []event.Draft
}

func (l *recLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drafts = append(l.drafts, d)
	return event.Receipt{}, nil
}

func (l *recLog) Flush(context.Context) (event.Offset, error) { var o event.Offset; return o, nil }

func (l *recLog) of(typ string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, d := range l.drafts {
		if d.Type() == typ {
			out = append(out, d.Raw())
		}
	}
	return out
}

func (l *recLog) list() []event.Draft {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]event.Draft(nil), l.drafts...)
}

func (l *recLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, d := range l.drafts {
		b.WriteString(d.Raw())
		b.WriteString(d.ColdRaw())
	}
	return b.String()
}

type readIn struct {
	Path string `json:"path" dsh:"required"`
}

type readOut struct {
	Text string `json:"text"`
}

type hostIn struct {
	Script string `json:"script" dsh:"required"`
}

// env is a registry with the endpoint mounted and three tools: host (hosts
// scripts; its body runs the test's script), read_file (script-reachable) and
// secret (direct only).
type env struct {
	root    *cordis.Context
	svc     tools.Service
	scripts map[string]func(run tools.Run) (string, error)
}

func newEnv(t *testing.T, cfg endpoint.Config, allow bool, extra ...*tools.Declaration) *env {
	return newEnvWith(t, cfg, core.Config{}, allow, extra...)
}

// newEnvWith is newEnv over a registry configured by rc.
func newEnvWith(t *testing.T, cfg endpoint.Config, rc core.Config, allow bool, extra ...*tools.Declaration) *env {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	use := func(c *cordis.Component, config any) {
		f, err := root.Use(c, config)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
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
		_, err = tools.Key.Provide(ctx, core.NewWith(ctx, tab, rc))
		return err
	}, cordis.WithInject(scope.TableKey.Name())), cordis.None{})
	use(endpoint.Component, cfg)
	e := &env{root: root, scripts: map[string]func(tools.Run) (string, error){}}
	g, err := root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) error {
		var err error
		e.svc, err = tools.Key.Get(c)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	decls := []*tools.Declaration{
		tools.Define(tools.Spec[hostIn, readOut]{Name: "host", Description: "Runs a script.", HostsScripts: tools.HostsCall,
			Run: func(_ context.Context, in hostIn, run tools.Run) (readOut, error) {
				s, err := e.scripts[in.Script](run)
				return readOut{Text: s}, err
			}}),
		tools.Define(tools.Spec[readIn, readOut]{Name: "read_file", Description: "Reads a file.",
			Overlap: func(readIn) tools.Overlap { return tools.Free },
			Run: func(_ context.Context, in readIn, _ tools.Run) (readOut, error) {
				return readOut{Text: "contents of " + in.Path}, nil
			}}),
		tools.Define(tools.Spec[readIn, readOut]{Name: "secret", Description: "Direct only.", Reach: tools.ReachDirect,
			Run: func(context.Context, readIn, tools.Run) (readOut, error) { return readOut{}, nil }}),
	}
	if _, err := e.svc.RegisterSet(root, append(decls, extra...)); err != nil {
		t.Fatal(err)
	}
	if allow {
		if _, err := e.svc.AllowScriptCalls(root, "host"); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// host runs one host call whose body is script, and returns its result.
func (e *env) host(t *testing.T, log *recLog, script func(run tools.Run) (string, error)) tools.Result {
	return e.hostFor(t, tools.Target{}, log, script)
}

// hostFor is host for the target tg.
func (e *env) hostFor(t *testing.T, tg tools.Target, log *recLog, script func(run tools.Run) (string, error)) tools.Result {
	t.Helper()
	e.scripts[t.Name()] = script
	v, err := e.svc.Resolve(context.Background(), tg)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	args, _ := json.Marshal(hostIn{Script: t.Name()})
	res, err := e.svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: log,
		Calls: []tools.CallRequest{{ID: "outer-1", Name: "host", Arguments: string(args)}}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Results[0]
}

// envOf splits a script environment into the endpoint address and the token.
func envOf(t *testing.T, env []string) (address, token string) {
	t.Helper()
	if len(env) != 2 {
		t.Fatalf("the script environment is %d variables, want exactly 2: %v", len(env), env)
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case tools.EnvEndpoint:
			address = v
		case tools.EnvToken:
			token = v
		default:
			t.Fatalf("unexpected variable %s", k)
		}
	}
	if address == "" || len(token) < 43 {
		t.Fatalf("address %q or token of %d chars", address, len(token))
	}
	return address, token
}

func send(t *testing.T, address, method string, req scriptwire.Request) scriptwire.Reply {
	t.Helper()
	r, err := scriptwire.Send(context.Background(), address, method, req)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return r
}

// A script calls a tool through the endpoint: the call enters the pipeline
// once, as a nested call of the outer call, is logged once as an endpoint call,
// and its value reaches the script; list shows only script-reachable tools.
// After the outer call the token is rejected, and no draft holds it (INV-2).
func TestNestedCallThroughEndpoint(t *testing.T) {
	e := newEnv(t, endpoint.Config{}, true)
	log := &recLog{}
	var address, token string
	res := e.host(t, log, func(run tools.Run) (string, error) {
		env, err := run.ScriptEnv()
		if err != nil {
			return "", err
		}
		address, token = envOf(t, env)
		again, _ := run.ScriptEnv()
		if _, tok2 := envOf(t, again); tok2 != token {
			t.Error("a second ScriptEnv minted a second token")
		}
		list := send(t, address, scriptwire.MethodList, scriptwire.Request{Token: token})
		var names []string
		for _, tl := range list.Tools {
			names = append(names, tl.Name)
		}
		if list.Outcome != scriptwire.OK || strings.Join(names, ",") != "host,read_file" {
			t.Errorf("list = %+v", list)
		}
		desc := send(t, address, scriptwire.MethodDescribe, scriptwire.Request{Token: token, Name: "read_file"})
		if desc.Outcome != scriptwire.OK || len(desc.Tools) != 1 || !strings.Contains(string(desc.Tools[0].Parameters), "path") {
			t.Errorf("describe = %+v", desc)
		}
		if r := send(t, address, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: "secret", Args: json.RawMessage(`{"path":"x"}`)}); r.Outcome != scriptwire.BadRequest || r.Error.Code != string(tools.CodeUnknownTool) {
			t.Errorf("a direct-only tool = %+v", r)
		}
		r := send(t, address, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`{"path":"a.txt"}`)})
		if r.Outcome != scriptwire.OK || r.Call != "outer-1:sub:1" {
			t.Fatalf("call = %+v", r)
		}
		var out readOut
		if err := json.Unmarshal(r.Value, &out); err != nil || out.Text != "contents of a.txt" {
			t.Errorf("value %s: %v", r.Value, err)
		}
		return "script saw " + out.Text, nil
	})
	if res.IsError || !strings.Contains(res.Text, "script saw contents of a.txt") {
		t.Fatalf("outer result = %+v", res)
	}
	calls := log.of(tools.EndpointCallType.Name())
	if len(calls) != 1 || !strings.Contains(calls[0], `"parent":"outer-1"`) || !strings.Contains(calls[0], `"outcome":"ok"`) {
		t.Fatalf("endpoint calls = %v", calls)
	}
	if n := len(log.of(event.ToolCall.Name())); n != 1 {
		t.Errorf("tool/call appended %d times, want the outer call's alone", n)
	}
	if n, m := len(log.of(tools.NestedCallType.Name())), len(log.of(tools.NestedResultType.Name())); n != 1 || m != 1 {
		t.Errorf("nested call/result appended %d/%d times, want 1/1", n, m)
	}
	// Only the hosting call reaches history: every draft naming the nested
	// call is log-only (a surface draft would become a history node).
	for _, d := range log.list() {
		info, _ := event.Default().Lookup(d.Type())
		if strings.Contains(d.Raw(), "outer-1:sub:1") && info.Surface {
			t.Errorf("nested call %s is in history: %s", d.Type(), d.Raw())
		}
	}
	r := send(t, address, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`{"path":"a.txt"}`)})
	if r.Outcome != scriptwire.TokenRejected {
		t.Fatalf("after the outer call: %+v", r)
	}
	if len(log.of(tools.EndpointCallType.Name())) != 1 {
		t.Error("a rejected token was logged")
	}
	if strings.Contains(log.all(), token) {
		t.Fatal("the token reached the log")
	}
}

// DH-T-JOBS-27 through the executor and the endpoint: in plan mode write_file
// called by the model and through dsh tool call is refused with the plan
// guard's own code, plan/read-only, in the result, the script's reply and the
// logged tool/result and endpoint call; neither body runs.
//
//dsh:test DH-T-JOBS-27
func TestPlanGuardCodeThroughTheEndpoint(t *testing.T) {
	wrote := 0
	write := tools.Define(tools.Spec[readIn, readOut]{Name: "write_file", Description: "Writes a file.",
		Effects: []tools.Effect{tools.EffectFiles},
		Run:     func(context.Context, readIn, tools.Run) (readOut, error) { wrote++; return readOut{}, nil }})
	e := newEnv(t, endpoint.Config{}, true, write)
	cfg := plan.DefaultConfig()
	cfg.AllowTools = []string{"host"}
	g, err := plan.NewGuard(cfg, func(context.Context, session.ID) (plan.State, error) { return plan.State{Active: true}, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Guard(e.root, plan.GuardID, g.Check); err != nil {
		t.Fatal(err)
	}
	tg := tools.Target{Agent: agent.Ref{Session: "s-plan", Incarnation: 1}}
	v, err := e.svc.Resolve(context.Background(), tg)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	direct := &recLog{}
	br, err := e.svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: direct,
		Calls: []tools.CallRequest{{ID: "m1", Name: "write_file", Arguments: `{"path":"a.txt"}`}}})
	if err != nil {
		t.Fatal(err)
	}
	if r := br.Results[0]; r.Code != plan.CodeReadOnly || r.Stage != tools.StageGuards || !strings.HasPrefix(r.Text, string(plan.CodeReadOnly)+": ") {
		t.Fatalf("the model's write_file = %+v, want %s", r, plan.CodeReadOnly)
	}
	if rs := direct.of(event.ToolResult.Name()); len(rs) != 1 || !strings.Contains(rs[0], `"`+string(plan.CodeReadOnly)+`"`) {
		t.Fatalf("logged tool/result = %v, want code %s", rs, plan.CodeReadOnly)
	}
	log := &recLog{}
	res := e.hostFor(t, tg, log, func(run tools.Run) (string, error) {
		env, err := run.ScriptEnv()
		if err != nil {
			return "", err
		}
		address, token := envOf(t, env)
		r := send(t, address, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: "write_file", Args: json.RawMessage(`{"path":"a.txt"}`)})
		if r.Error == nil || r.Error.Code != string(plan.CodeReadOnly) {
			t.Errorf("dsh tool call write_file = %+v, want %s", r, plan.CodeReadOnly)
		}
		return "", nil
	})
	if res.IsError {
		t.Fatalf("the host call = %+v", res)
	}
	if calls := log.of(tools.EndpointCallType.Name()); len(calls) != 1 || !strings.Contains(calls[0], `"code":"`+string(plan.CodeReadOnly)+`"`) {
		t.Fatalf("endpoint calls = %v, want code %s", calls, plan.CodeReadOnly)
	}
	if wrote != 0 {
		t.Fatalf("write_file ran %d times in plan mode", wrote)
	}
}

// A hosting body may revoke early: the script's next call is token-rejected
// and ScriptEnv refuses to mint again.
func TestRevokeScriptEnv(t *testing.T) {
	e := newEnv(t, endpoint.Config{}, true)
	e.host(t, &recLog{}, func(run tools.Run) (string, error) {
		env, err := run.ScriptEnv()
		if err != nil {
			return "", err
		}
		address, token := envOf(t, env)
		run.RevokeScriptEnv()
		if r := send(t, address, scriptwire.MethodList, scriptwire.Request{Token: token}); r.Outcome != scriptwire.TokenRejected {
			t.Errorf("after revoke: %+v", r)
		}
		if _, err := run.ScriptEnv(); !errors.Is(err, &tools.Error{Code: tools.CodeTokenRejected}) {
			t.Errorf("ScriptEnv after revoke: %v", err)
		}
		return "", nil
	})
}

// DH-ADR-29 at the endpoint: a call-hosting tool may not hand its token over;
// a job-form tool may, once, and then the token outlives the call and its
// step view, ScriptEnv refuses to mint for the call again, and the revoke the
// hand-over returned (the job settling or stopped) kills the token.
func TestHandOverScriptEnvToAJob(t *testing.T) {
	var env []string
	var revoke func()
	var body func(run tools.Run)
	jobHost := tools.Define(tools.Spec[hostIn, readOut]{Name: "job_host", Description: "Hands its token to a job.", HostsScripts: tools.HostsJob,
		Run: func(_ context.Context, _ hostIn, run tools.Run) (readOut, error) { body(run); return readOut{}, nil }})
	e := newEnv(t, endpoint.Config{}, true, jobHost)
	if _, err := e.svc.AllowScriptCalls(e.root, "job_host"); err != nil {
		t.Fatal(err)
	}
	e.host(t, &recLog{}, func(run tools.Run) (string, error) {
		if _, _, err := run.HandOverScriptEnv(); !errors.Is(err, &tools.Error{Code: tools.CodeEndpointUnavailable}) {
			t.Errorf("a call-hosting tool handed its token over: %v", err)
		}
		return "", nil
	})

	v, err := e.svc.Resolve(context.Background(), tools.Target{})
	if err != nil {
		t.Fatal(err)
	}
	var handErr, againErr, envErr error
	body = func(run tools.Run) {
		env, revoke, handErr = run.HandOverScriptEnv()
		_, _, againErr = run.HandOverScriptEnv()
		_, envErr = run.ScriptEnv()
	}
	args, _ := json.Marshal(hostIn{Script: "x"})
	if _, err := e.svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: &recLog{},
		Calls: []tools.CallRequest{{ID: "outer-job", Name: "job_host", Arguments: string(args)}}}); err != nil {
		t.Fatal(err)
	}
	v.Release()
	if handErr != nil {
		t.Fatal(handErr)
	}
	for _, err := range []error{againErr, envErr} {
		if !errors.Is(err, &tools.Error{Code: tools.CodeTokenRejected}) {
			t.Errorf("after the hand-over: %v, want token-rejected", err)
		}
	}
	address, token := envOf(t, env)
	call := scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`{"path":"a.txt"}`)}
	if r := send(t, address, scriptwire.MethodCall, call); r.Outcome != scriptwire.OK {
		t.Fatalf("the handed token after the call and its view ended: %+v", r)
	}
	revoke()
	revoke()
	if r := send(t, address, scriptwire.MethodCall, call); r.Outcome != scriptwire.TokenRejected {
		t.Fatalf("the handed token after its revoke: %+v", r)
	}
}
func TestNotAllowedMintsNothing(t *testing.T) {
	e := newEnv(t, endpoint.Config{}, false)
	e.host(t, &recLog{}, func(run tools.Run) (string, error) {
		if _, err := run.ScriptEnv(); !errors.Is(err, &tools.Error{Code: tools.CodeEndpointUnavailable}) {
			t.Errorf("ScriptEnv = %v, want endpoint-unavailable", err)
		}
		return "", nil
	})
	if l := e.svc.ScriptLimits(); l.MaxParallelNested != endpoint.DefaultMaxParallelNested || e.svc.EndpointDir() == "" {
		t.Errorf("limits %+v, dir %q", l, e.svc.EndpointDir())
	}
}

// A bound refuses one nested call with limit naming it; malformed requests are
// bad-request and an unknown token is token-rejected, none of them logged. A
// request naming no script-reachable tool is refused before admission: it uses
// no bound, takes no nested call id and is not logged either (areas/tools.md
// sec. 6.2, "Admission").
//
//dsh:test DH-T-TOOLS-10
func TestBoundsAndBadRequests(t *testing.T) {
	e := newEnv(t, endpoint.Config{MaxNestedCalls: 1}, true)
	log := &recLog{}
	e.host(t, log, func(run tools.Run) (string, error) {
		env, err := run.ScriptEnv()
		if err != nil {
			return "", err
		}
		address, token := envOf(t, env)
		// With maxNestedCalls 1, the unknown name must leave the one call unused.
		if r := send(t, address, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: "no_such_tool"}); r.Outcome != scriptwire.BadRequest ||
			r.Error.Code != string(tools.CodeUnknownTool) || r.Error.Tool != "no_such_tool" || r.Call != "" {
			t.Errorf("unknown tool = %+v, want bad-request tools/unknown-tool naming it, with no call id", r)
		}
		call := scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`{"path":"a"}`)}
		if r := send(t, address, scriptwire.MethodCall, call); r.Outcome != scriptwire.OK || r.Call != "outer-1:sub:1" {
			t.Errorf("first call = %+v, want it admitted as outer-1:sub:1: the unknown name used no bound and no id", r)
		}
		if r := send(t, address, scriptwire.MethodCall, call); r.Outcome != scriptwire.Limit || r.Error.Limit != "maxNestedCalls" {
			t.Errorf("second call = %+v", r)
		}
		if r := send(t, address, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`[1]`)}); r.Outcome != scriptwire.BadRequest {
			t.Errorf("array args = %+v", r)
		}
		if r := send(t, address, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`{"path":"a"}`), Attach: true}); r.Outcome != scriptwire.BadRequest || !strings.Contains(r.Error.Message, "attach") {
			t.Errorf("attach = %+v, want bad-request: attachments are refused, not dropped", r)
		}
		if r := send(t, address, scriptwire.MethodList, scriptwire.Request{V: 2, Token: token}); r.Outcome != scriptwire.BadRequest {
			t.Errorf("v 2 = %+v", r)
		}
		if r := send(t, address, scriptwire.MethodList, scriptwire.Request{Token: "forged"}); r.Outcome != scriptwire.TokenRejected {
			t.Errorf("forged token = %+v", r)
		}
		raw, err := scriptwire.Send(context.Background(), address, "list", scriptwire.Request{Token: token, Name: "x"})
		if err != nil || raw.Outcome != scriptwire.BadRequest {
			t.Errorf("list with a name = %+v, %v", raw, err)
		}
		return "", nil
	})
	if n := len(log.of(tools.EndpointCallType.Name())); n != 1 {
		t.Errorf("%d endpoint calls logged, want 1", n)
	}
	if n := len(log.of("tool/nested-call")); n != 1 || strings.Contains(log.all(), "no_such_tool") {
		t.Errorf("%d nested calls logged, want the admitted one and no record naming the unknown tool:\n%s", n, log.all())
	}
}

type probeIn struct {
	Mode string `json:"mode" dsh:"required"`
	Key  string `json:"key,omitempty"`
}

// tracker watches the probe bodies that overlap.
type tracker struct {
	mu        sync.Mutex
	active    int
	excl      bool
	writes    map[string]int
	violation []string
	entered   chan struct{} // closed and replaced on each enter
	violated  chan struct{} // closed on the first violation
	once      sync.Once
}

func newTracker() *tracker {
	return &tracker{writes: map[string]int{}, entered: make(chan struct{}), violated: make(chan struct{})}
}

// violate records v; the caller holds mu.
func (tr *tracker) violate(v string) {
	tr.violation = append(tr.violation, v)
	tr.once.Do(func() { close(tr.violated) })
}

func (tr *tracker) enter(in probeIn) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.excl || (in.Mode == "excl" && tr.active > 0) {
		tr.violate(in.Mode + " overlapped an exclusive call")
	}
	tr.active++
	close(tr.entered)
	tr.entered = make(chan struct{})
	switch in.Mode {
	case "excl":
		tr.excl = true
	case "write":
		if tr.writes[in.Key]++; tr.writes[in.Key] > 1 {
			tr.violate("two writes of " + in.Key + " overlapped")
		}
	}
}

func (tr *tracker) leave(in probeIn) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.active--
	tr.excl = tr.excl && in.Mode != "excl"
	if in.Mode == "write" {
		tr.writes[in.Key]--
	}
}

func (tr *tracker) overlapped(n int) bool {
	deadline := time.After(2*time.Second + 5*time.Millisecond) // the old deadline plus its poll sleep
	for {
		tr.mu.Lock()
		ok, entered := tr.active >= n, tr.entered
		tr.mu.Unlock()
		if ok {
			return true
		}
		select {
		case <-entered:
		case <-deadline:
			return false
		}
	}
}

// The nested scheduler keeps the batch scheduler's conflicts: independent
// calls overlap, two writes of one key never do, and an exclusive call runs
// alone.
func TestNestedSchedulerKeepsConflicts(t *testing.T) {
	tr := newTracker()
	ctx, cancel := context.WithCancel(context.Background())
	var (
		dmu   sync.Mutex
		dones []chan struct{}
	)
	t.Cleanup(func() {
		cancel()
		dmu.Lock()
		defer dmu.Unlock()
		for _, d := range dones {
			select {
			case <-d:
			case <-time.After(5 * time.Second):
				t.Error("goroutine not released")
			}
		}
	})
	probe := tools.Define(tools.Spec[probeIn, readOut]{Name: "probe", Description: "Probes overlap.",
		Overlap: func(in probeIn) tools.Overlap {
			switch in.Mode {
			case "free":
				return tools.Free
			case "write":
				return tools.Writes(in.Key)
			}
			return tools.Exclusive
		},
		Run: func(_ context.Context, in probeIn, _ tools.Run) (readOut, error) {
			tr.enter(in)
			defer tr.leave(in)
			if in.Mode == "free" && !tr.overlapped(2) {
				return readOut{}, errors.New("independent calls did not overlap")
			}
			// Hold the call open for 30ms so a conflicting call would overlap it.
			select {
			case <-tr.violated:
			case <-time.After(30 * time.Millisecond):
			}
			return readOut{}, nil
		}})
	e := newEnv(t, endpoint.Config{}, true, probe)
	e.host(t, &recLog{}, func(run tools.Run) (string, error) {
		env, err := run.ScriptEnv()
		if err != nil {
			return "", err
		}
		address, token := envOf(t, env)
		together := func(args ...string) {
			var wg sync.WaitGroup
			for _, a := range args {
				wg.Add(1)
				d := make(chan struct{})
				dmu.Lock()
				dones = append(dones, d)
				dmu.Unlock()
				go func() {
					defer close(d)
					defer wg.Done()
					r, err := scriptwire.Send(ctx, address, scriptwire.MethodCall,
						scriptwire.Request{Token: token, Name: "probe", Args: json.RawMessage(a)})
					if err != nil || r.Outcome != scriptwire.OK {
						tr.mu.Lock()
						tr.violate(fmt.Sprintf("%s: %+v %v", a, r.Error, err))
						tr.mu.Unlock()
					}
				}()
			}
			wg.Wait()
		}
		together(`{"mode":"free"}`, `{"mode":"free"}`)
		together(`{"mode":"write","key":"file:a"}`, `{"mode":"write","key":"file:a"}`, `{"mode":"write","key":"file:a"}`)
		together(`{"mode":"excl"}`, `{"mode":"write","key":"file:b"}`, `{"mode":"excl"}`, `{"mode":"write","key":"file:c"}`)
		return "", nil
	})
	if len(tr.violation) > 0 {
		t.Fatal(strings.Join(tr.violation, "; "))
	}
}

// A tool the operator forced exclusive stays exclusive across nested calls,
// although each nested call is its own one-call batch.
func TestNestedForcedExclusive(t *testing.T) {
	var mu sync.Mutex
	active, most := 0, 0
	overlap := make(chan struct{}) // closed when two calls run together
	ctx, cancel := context.WithCancel(context.Background())
	dones := make([]chan struct{}, 4)
	for i := range dones {
		dones[i] = make(chan struct{})
	}
	t.Cleanup(func() {
		cancel()
		for _, d := range dones {
			select {
			case <-d:
			case <-time.After(5 * time.Second):
				t.Error("goroutine not released")
			}
		}
	})
	free := tools.Define(tools.Spec[readIn, readOut]{Name: "forced", Description: "Declares itself free.",
		Overlap: func(readIn) tools.Overlap { return tools.Free },
		Run: func(context.Context, readIn, tools.Run) (readOut, error) {
			mu.Lock()
			active++
			if active > 1 && most < 2 {
				close(overlap)
			}
			most = max(most, active)
			mu.Unlock()
			// Hold the call open for 40ms so a parallel call would overlap it.
			select {
			case <-overlap:
			case <-time.After(40 * time.Millisecond):
			}
			mu.Lock()
			active--
			mu.Unlock()
			return readOut{}, nil
		}})
	e := newEnvWith(t, endpoint.Config{}, core.Config{ForceExclusive: []string{"forced"}}, true, free)
	e.host(t, &recLog{}, func(run tools.Run) (string, error) {
		env, err := run.ScriptEnv()
		if err != nil {
			return "", err
		}
		address, token := envOf(t, env)
		var wg sync.WaitGroup
		for _, d := range dones {
			wg.Add(1)
			go func() {
				defer close(d)
				defer wg.Done()
				r, err := scriptwire.Send(ctx, address, scriptwire.MethodCall,
					scriptwire.Request{Token: token, Name: "forced", Args: json.RawMessage(`{"path":"a"}`)})
				if err != nil || r.Outcome != scriptwire.OK {
					t.Errorf("forced call: %+v %v", r.Error, err)
				}
			}()
		}
		wg.Wait()
		return "", nil
	})
	if most != 1 {
		t.Errorf("%d forced-exclusive nested calls ran together", most)
	}
}

// Past MaxConnections a few connections are answered limit; past those a
// connection is closed unread, so served connections stay bounded.
func TestConnectionsBounded(t *testing.T) {
	e := newEnv(t, endpoint.Config{MaxConnections: 1, RequestTimeout: 30 * time.Second}, true)
	address := filepath.Join(e.svc.EndpointDir(), "t.sock")
	var held []net.Conn
	defer func() {
		for _, c := range held {
			c.Close()
		}
	}()
	dial := func() net.Conn {
		c, err := net.Dial("unix", address)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
		return c
	}
	dial() // holds the one served connection, idle
	// Every refusal slot is held before the next connection, and none is
	// answered until after it: an answered refusal frees its slot only once its
	// goroutine ends, so a later connection could take it.
	refusals := make([]net.Conn, 0, endpoint.MaxRefusals)
	for range endpoint.MaxRefusals {
		refusals = append(refusals, dial())
	}
	c := dial()
	// Short reads until the close shows: on Windows a read already pending
	// when the endpoint closes the connection can miss it, though the next
	// read sees it. A refused connection would stay open for RefusalTimeout.
	var err error
	for until := time.Now().Add(endpoint.RefusalTimeout / 2); ; {
		_ = c.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		_, err = c.Read(make([]byte, 1))
		if ne, ok := err.(net.Error); !ok || !ne.Timeout() || time.Now().After(until) {
			break
		}
	}
	if ne, ok := err.(net.Error); err == nil || (ok && ne.Timeout()) {
		t.Fatalf("a connection past the refusals read %v, want it closed unread", err)
	}
	r, err := askOn(refusals[0], scriptwire.MethodList, scriptwire.Request{Token: "x"})
	if err != nil || r.Outcome != scriptwire.Limit || r.Error == nil || r.Error.Limit != "maxConnections" {
		t.Fatalf("over the bound: %+v, %v", r, err)
	}
}

// askOn sends one request on the open connection c and reads its reply, as
// scriptwire.Send does on a connection it dials.
func askOn(c net.Conn, method string, req scriptwire.Request) (scriptwire.Reply, error) {
	req.V = scriptwire.Version
	_ = c.SetDeadline(time.Now().Add(endpoint.RefusalTimeout))
	params, err := json.Marshal(req)
	if err != nil {
		return scriptwire.Reply{}, err
	}
	if err := jsonrpc.NewWriter(c, scriptwire.MaxFrameBytes).Write(&jsonrpc.Request{ID: jsonrpc.Int64ID(1), Method: method, Params: params}); err != nil {
		return scriptwire.Reply{}, err
	}
	f, err := jsonrpc.NewReader(c, scriptwire.MaxFrameBytes).Read()
	if err != nil {
		return scriptwire.Reply{}, err
	}
	resp, ok := f.(*jsonrpc.Response)
	if !ok {
		return scriptwire.Reply{}, fmt.Errorf("answered with a %T, not a response", f)
	}
	if resp.Error != nil {
		return scriptwire.Reply{}, resp.Error
	}
	var r scriptwire.Reply
	err = json.Unmarshal(resp.Result, &r)
	return r, err
}
