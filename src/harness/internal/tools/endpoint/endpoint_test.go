package endpoint_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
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

func newEnv(t *testing.T, cfg endpoint.Config, allow bool) *env {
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
	use(core.Component, cordis.None{})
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
	if _, err := e.svc.RegisterSet(root, decls); err != nil {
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
	t.Helper()
	e.scripts[t.Name()] = script
	v, err := e.svc.Resolve(context.Background(), tools.Target{})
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
	if n := len(log.of(event.ToolCall.Name())); n != 2 {
		t.Errorf("tool/call appended %d times, want the outer and the one nested call", n)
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

// Without AllowScriptCalls naming the tool, no token is minted.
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
// bad-request and an unknown token is token-rejected, none of them logged.
func TestBoundsAndBadRequests(t *testing.T) {
	e := newEnv(t, endpoint.Config{MaxNestedCalls: 1}, true)
	log := &recLog{}
	e.host(t, log, func(run tools.Run) (string, error) {
		env, err := run.ScriptEnv()
		if err != nil {
			return "", err
		}
		address, token := envOf(t, env)
		call := scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`{"path":"a"}`)}
		if r := send(t, address, scriptwire.MethodCall, call); r.Outcome != scriptwire.OK {
			t.Errorf("first call = %+v", r)
		}
		if r := send(t, address, scriptwire.MethodCall, call); r.Outcome != scriptwire.Limit || r.Error.Limit != "maxNestedCalls" {
			t.Errorf("second call = %+v", r)
		}
		if r := send(t, address, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`[1]`)}); r.Outcome != scriptwire.BadRequest {
			t.Errorf("array args = %+v", r)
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
}
