package subagent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
)

// toolResults are the texts of the tool/result events in session id's log.
func (e *env) toolResults(id session.ID) []string {
	e.t.Helper()
	rd, done := must2(e.sess.OpenRead(bg, id))
	defer done()
	var out []string
	for _, ev := range must(rd.Read(bg, 0, 0)) {
		if ev.Type() == event.ToolResult.Name() {
			out = append(out, ev.Raw())
		}
	}
	return out
}

// hostScript registers script, a tool whose body calls tool name with no
// arguments through the tool endpoint, as `dsh tool call` does, and answers
// with its value.
func (e *env) hostScript(t *testing.T, name string) {
	t.Helper()
	var svc tools.Service
	must(0, must(e.root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = tools.Key.Get(c)
		return err
	})).Wait())
	type in struct{}
	type out struct {
		Value json.RawMessage `json:"value"`
	}
	d := tools.Define(tools.Spec[in, out]{Name: "script", Description: "Runs a script.", HostsScripts: tools.HostsCall,
		Run: func(ctx context.Context, _ in, run tools.Run) (out, error) {
			env, err := run.ScriptEnv()
			if err != nil {
				return out{}, err
			}
			var addr, token string
			for _, kv := range env {
				k, v, _ := strings.Cut(kv, "=")
				switch k {
				case tools.EnvEndpoint:
					addr = v
				case tools.EnvToken:
					token = v
				}
			}
			r, err := scriptwire.Send(ctx, addr, scriptwire.MethodCall, scriptwire.Request{Token: token, Name: name, Args: json.RawMessage(`{}`)})
			if err != nil {
				return out{}, err
			}
			if r.Outcome != scriptwire.OK {
				return out{}, fmt.Errorf("%s through the endpoint: %+v", name, r)
			}
			return out{Value: r.Value}, nil
		}})
	must(svc.Register(e.root, d))
	must(svc.AllowScriptCalls(e.root, "script"))
}

// DH-D-SUBAGENT-6 at the product boundary: the binary's catalogue carries the
// manager, the control tools and the delegation target, and mounted from
// those items over the real manager and tool registry, a model that calls
// subagent_reviewer gets its child's answer, and a script's list_agents
// through the tool endpoint then names the child, whose creator is the caller.
func TestDelegationToolsThroughTheCatalogue(t *testing.T) {
	c, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	items := map[string]*cordis.Component{}
	for _, name := range []string{subagent.Name, subagenttools.ControlName, subagenttools.TargetName} {
		it, err := c.Lookup(name)
		if err != nil {
			t.Fatalf("the binary's catalogue: %v", err)
		}
		items[name] = it.Component
	}

	e := newEnv(t,
		fakemodel.Calls(fakemodel.Tool("c1", "subagent_reviewer", `{"description":"review","prompt":"review the diff","name":"rev","wait":true}`)),
		fakemodel.Reply("looks good"),
		fakemodel.Calls(fakemodel.Tool("c2", "script", `{}`)),
		fakemodel.Reply("done"))
	must(agent.Agents.Provide(e.root, e.reg))
	e.mountBoundary()
	must(0, must(e.root.Use(items[subagent.Name], subagent.Config{MaxDepth: 2})).Wait())
	must(0, must(e.root.Use(items[subagenttools.TargetName], subagenttools.Config{Instance: "reviewer"})).Wait())
	must(0, must(e.root.Use(items[subagenttools.ControlName], subagenttools.Limits{})).Wait())
	must(0, must(e.root.Use(endpoint.Component, endpoint.Config{})).Wait())
	e.hostScript(t, "list_agents")
	var rt subagent.Runtime
	var owner *cordis.Context
	g := must(e.root.Inject([]string{subagent.Key.Name()}, func(ctx *cordis.Context) (err error) {
		owner = ctx
		rt, err = subagent.Key.Get(ctx)
		return err
	}))
	must(0, g.Wait())

	// lead is itself a run (depth 1), so its child is at depth 2.
	if r := settled(t, must(rt.Start(owner, e.spec("lead")))); r.Stop != subagent.StopCompleted || r.Output != "done" {
		t.Fatalf("lead settled %+v; tool results %v", r, e.toolResults("lead"))
	}
	res := e.toolResults("lead")
	if len(res) != 2 {
		t.Fatalf("lead's tool results %v", res)
	}
	if !strings.Contains(res[0], `\"kind\":\"settled\"`) || !strings.Contains(res[0], "looks good") {
		t.Fatalf("subagent_reviewer answered %s", res[0])
	}
	if !strings.Contains(res[1], `\"name\":\"rev\"`) || !strings.Contains(res[1], `\"creator\":\"lead\"`) {
		t.Fatalf("list_agents through the endpoint answered %s", res[1])
	}
	l := e.ledgerOf("lead")
	if len(l.Runs) != 1 || l.Runs[0].Name != "rev" || l.Runs[0].Creator != "lead" || l.Runs[0].ToolCall != "c1" {
		t.Fatalf("lead's ledger %+v", l.Runs)
	}
}
