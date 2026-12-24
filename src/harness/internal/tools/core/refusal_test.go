package core_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

const needsLink tools.Code = "mcp/authorization-required"

func refuser(t *testing.T, svc tools.Service) tools.Refuser {
	t.Helper()
	r, ok := svc.(tools.Refuser)
	if !ok {
		t.Fatal("the registry is not a tools.Refuser")
	}
	return r
}

// P-214 (4): a refusal is asked at resolve, with the declaration for a tool the
// step holds and without one for a name registered nowhere. Its reason is the
// call's one tool/result: no tool/call, no policy, no body. Without a reason the
// answers are today's, and a disposed refusal is not asked.
func TestRefusalEndsTheCallAtResolve(t *testing.T) {
	e := newEnv(t)
	svc := e.pipeline(t, core.Config{})
	e.register(t, e.root, echo("Echoes."))
	policies := 0
	if _, err := svc.Decide(e.root, "count", func(context.Context, tools.Call) tools.Decision { policies++; return tools.Allow() }); err != nil {
		t.Fatal(err)
	}
	var asked []string
	h, err := refuser(t, svc).Refuse(e.root, "account", func(_ context.Context, name string, d *tools.Declaration) *tools.Error {
		if d != nil {
			name = "held " + d.Name()
		}
		asked = append(asked, name)
		if name == "other" {
			return nil
		}
		return &tools.Error{Code: needsLink, Msg: "link it"}
	})
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string) (tools.Result, []string) {
		t.Helper()
		call := [2]string{name, `{"text":"hi"}`}
		log := openSession(t, memstore.New(), call)
		res := execute(t, svc, view(t, svc), log, call)[0]
		return res, types(t, log)
	}
	for _, name := range []string{"echo", "gone"} {
		res, logged := run(name)
		if res.Code != needsLink || res.Stage != tools.StageResolve || res.By != "account" || res.Text != string(needsLink)+": link it" {
			t.Fatalf("%s: %+v; want the refusal's reason at resolve", name, res)
		}
		if slices.Contains(logged, event.ToolCall.Name()) || !slices.Contains(logged, event.ToolResult.Name()) {
			t.Fatalf("%s logged %v; want one tool/result and no tool/call", name, logged)
		}
	}
	if res, _ := run("other"); res.Code != tools.CodeNotStarted || res.Text != string(tools.CodeNotStarted)+`: "other" is not a registered tool` {
		t.Fatalf("without a reason %+v; want today's answer", res)
	}
	if want := []string{"held echo", "gone", "other"}; !slices.Equal(asked, want) || policies != 0 {
		t.Fatalf("asked %v after %d policies; want %v and none", asked, policies, want)
	}

	// A name a later step holds is registered: the refusal is not asked about it.
	before := view(t, svc)
	e.register(t, e.root, named("later"))
	call := [2]string{"later", `{}`}
	if res := execute(t, svc, before, openSession(t, memstore.New(), call), call)[0]; res.Code != tools.CodeNotStarted || len(asked) != 3 {
		t.Fatalf("a registered name of another step: %+v, asked %v", res, asked)
	}

	h.Dispose()
	if res, _ := run("echo"); res.IsError {
		t.Fatalf("after disposal %+v", res)
	}
	if _, err := refuser(t, svc).Refuse(e.root, "", func(context.Context, string, *tools.Declaration) *tools.Error { return nil }); err == nil {
		t.Fatal("a refusal without an id was filed")
	}
	if _, err := refuser(t, svc).Refuse(e.root, "nil", nil); err == nil {
		t.Fatal("a refusal without a function was filed")
	}
}

// P-214 (4) (a), (6): a missed name is put to a refusal only when its layer is on
// the calling agent's chain and every restriction between them admits the name; the
// agent that may not use the name still reads tools/not-started. A panic is no
// reason for a missed name and refuses a held tool.
func TestRefusalRespectsTheAgentsChain(t *testing.T) {
	e := newEnv(t)
	svc := e.pipeline(t, core.Config{})
	reason := func(msg string) tools.Refusal {
		return func(context.Context, string, *tools.Declaration) *tools.Error {
			return &tools.Error{Code: needsLink, Msg: msg}
		}
	}
	free, denied, outer := e.scope(t, "free"), e.scope(t, "denied"), e.scope(t, "outer")
	inner := e.scope(t, "inner", outer.Key())
	if _, err := refuser(t, svc).Refuse(e.root, "global", reason("global")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Restrict(denied.Ctx(), tools.Filter{Deny: []string{"gone"}}); err != nil {
		t.Fatal(err)
	}
	// outer's own refusal is spared outer's restriction, not inner's.
	if _, err := svc.Restrict(outer.Ctx(), tools.Filter{Allow: []string{"echo"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := refuser(t, svc).Refuse(outer.Ctx(), "outer", reason("outer")); err != nil {
		t.Fatal(err)
	}
	at := func(k scope.Key, name string) string {
		t.Helper()
		v, err := svc.Resolve(context.Background(), tools.Target{Agent: me, Scope: k})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		call := [2]string{name, `{"text":"x"}`}
		return execute(t, svc, v, openSession(t, memstore.New(), call), call)[0].Text
	}
	const none = `tools/not-started: "gone" is not a registered tool`
	for _, tc := range []struct {
		what string
		k    scope.Key
		want string
	}{
		{"an agent without restrictions", free.Key(), string(needsLink) + ": global"},
		{"an agent denied the name", denied.Key(), none},
		{"the agent whose layer files it", outer.Key(), string(needsLink) + ": outer"},
		{"its child", inner.Key(), string(needsLink) + ": outer"},
	} {
		if got := at(tc.k, "gone"); got != tc.want {
			t.Errorf("%s reads %q, want %q", tc.what, got, tc.want)
		}
	}
	if _, err := svc.Restrict(inner.Ctx(), tools.Filter{Allow: []string{"echo"}}); err != nil {
		t.Fatal(err)
	}
	if got := at(inner.Key(), "gone"); got != none {
		t.Errorf("a restricted child reads %q, want %q", got, none)
	}

	p := newEnv(t)
	psvc := p.pipeline(t, core.Config{})
	p.register(t, p.root, echo("Echoes."))
	if _, err := refuser(t, psvc).Refuse(p.root, "broken", func(context.Context, string, *tools.Declaration) *tools.Error { panic("boom") }); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"gone": none, "echo": string(tools.CodeDenied) + ": the refusal panicked: boom"} {
		call := [2]string{name, `{"text":"x"}`}
		if res := execute(t, psvc, view(t, psvc), openSession(t, memstore.New(), call), call)[0]; !strings.HasPrefix(res.Text, want) {
			t.Errorf("a panic for %s reads %q, want %q", name, res.Text, want)
		}
	}
}
