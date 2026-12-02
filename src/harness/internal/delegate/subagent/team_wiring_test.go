package subagent_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	teamtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

const teamRoute vocab.RouteID = "r/team"

// calls is a scripted turn that asks for one tool call.
func calls(id, name, args string) fakemodel.Script {
	return fakemodel.Chunks(
		vocab.BlockStart{Index: 0, Kind: vocab.KindToolUse},
		vocab.ToolCallDelta{Index: 0, ID: id, Name: name},
		vocab.ToolCallDelta{Index: 0, ArgsDelta: args},
		vocab.BlockEnd{Index: 0, Block: vocab.ToolUseBlock(id, name, json.RawMessage(args))},
		vocab.UsageChunk{Usage: vocab.Usage{Input: 1, Output: 1}},
		vocab.Finish{Reason: vocab.FinishToolCalls})
}

// DH-D-SUBAGENT-9 at the product boundary: mounted from the binary's
// catalogue over the real manager, tool registry and prompt assembly, the
// board's fold is registered, the task tools and the policy are absent from
// the lead's and its child's requests while the root's mode is off, and once
// an owner principal switches it on mid-conversation the lead's next request
// carries them and the lead creates and claims a task as itself.
func TestTeamBoardThroughTheCatalogue(t *testing.T) {
	c, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	items := map[string]*cordis.Component{}
	for _, name := range []string{subagent.Name, subagenttools.TargetName, team.Name, teamtools.Name} {
		it, err := c.Lookup(name)
		if err != nil {
			t.Fatalf("the binary's catalogue: %v", err)
		}
		items[name] = it.Component
	}

	// The scripted model records each assembled request, its system prompt
	// and tool schemas included.
	model := fakemodel.NewScripted(t,
		calls("c1", "subagent_reviewer", `{"description":"review","prompt":"review the diff","name":"rev","wait":true}`),
		fakemodel.Answer("looks good"),
		calls("c2", "switch_team", `{}`),
		calls("c3", teamtools.CreateName, `{"subject":"write tests"}`),
		calls("c4", teamtools.UpdateName, `{"id":"1","op":"claim","expected_revision":1}`),
		fakemodel.Answer("done"))
	e := newEnv(t)
	fakemodel.RegisterScripted(t, e.models, teamRoute, model)
	must(agent.Agents.Provide(e.root, e.reg))
	e.mountBoundary()
	reg := views.New()
	must(views.Key.Provide(e.root, reg))
	must(0, must(e.root.Use(items[subagent.Name], subagent.Config{MaxDepth: 2})).Wait())
	must(0, must(e.root.Use(items[team.Name], team.Config{})).Wait())
	must(0, must(e.root.Use(items[subagenttools.TargetName], subagenttools.Config{Instance: "reviewer"})).Wait())
	must(0, must(e.root.Use(items[teamtools.Name], cordis.None{})).Wait())

	var rt subagent.Runtime
	var board *team.Board
	var svc tools.Service
	var owner *cordis.Context
	must(0, must(e.root.Inject([]string{subagent.Key.Name(), team.Key.Name(), tools.Key.Name()}, func(ctx *cordis.Context) (err error) {
		owner = ctx
		if rt, err = subagent.Key.Get(ctx); err != nil {
			return err
		}
		if board, err = team.Key.Get(ctx); err != nil {
			return err
		}
		svc, err = tools.Key.Get(ctx)
		return err
	})).Wait())
	principal := team.Actor{Principal: "user:alice"}
	type none struct{}
	must(svc.Register(e.root, tools.Define(tools.Spec[none, none]{Name: "switch_team", Description: "Switches team mode on.",
		Run: func(ctx context.Context, _ none, _ tools.Run) (none, error) {
			// The lead has made requests, so the switch is confirmed.
			return none{}, board.SetMode(ctx, "lead", principal, true, true)
		}})))

	if r := settled(t, must(rt.Start(owner, subagent.Spec{Session: "lead", Prompt: "do it", Model: &agent.ModelSelection{Route: teamRoute}}))); r.Stop != subagent.StopCompleted || r.Output != "done" {
		t.Fatalf("lead settled %+v; tool results %v", r, e.toolResults("lead"))
	}
	reqs := model.Attempts()
	if len(reqs) != 6 {
		t.Fatalf("%d model requests", len(reqs))
	}
	has := func(i int) (tool, policy bool) {
		msgs := must(reqs[i].Request.Messages())
		b := string(must(json.Marshal(msgs)))
		return slices.ContainsFunc(reqs[i].Request.Tools(), func(s vocab.ToolSchema) bool { return s.Name == teamtools.CreateName }),
			strings.Contains(b, "# Team board")
	}
	// 0: the lead, 1: its child rev, 2: the lead after rev's answer, all off.
	for i := range 3 {
		if tool, policy := has(i); tool || policy {
			t.Fatalf("request %d with the mode off: team tools %v, policy %v", i, tool, policy)
		}
	}
	for i := 3; i < 6; i++ {
		if tool, policy := has(i); !tool || !policy {
			t.Fatalf("request %d with the mode on: team tools %v, policy %v", i, tool, policy)
		}
	}
	v, err := board.Get(bg, "lead", principal, "1")
	if err != nil || v.Subject != "write tests" || v.Owner != "lead" || v.Status != team.StatusInProgress || v.Actor != (team.Actor{Agent: "lead"}) {
		t.Fatalf("task 1 %+v, %v; tool results %v", v, err, e.toolResults("lead"))
	}
	var keys []string
	for _, s := range reg.Status(bg) {
		keys = append(keys, s.Key)
	}
	if !strings.Contains(strings.Join(keys, ","), team.BoardKey) {
		t.Fatalf("registered folds %v", keys)
	}
}
