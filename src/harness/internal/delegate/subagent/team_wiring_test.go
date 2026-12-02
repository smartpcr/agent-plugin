package subagent_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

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
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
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

// teamComposition mounts the subagent manager, a reviewer target, team.board
// configured as cfg and team.tools, all from the binary's catalogue, over the
// real tool registry and prompt assembly; the lead runs scripts on a model
// that records each assembled request.
func teamComposition(t *testing.T, cfg team.Config, target subagenttools.Config, scripts ...fakemodel.Script) (*fakemodel.Scripted, *team.Board, *views.Registry, *env, func() subagent.Result) {
	t.Helper()
	model := fakemodel.NewScripted(t, scripts...)
	board, reg, e, lead := treeComposition(t, cfg, target, func(e *env) { fakemodel.RegisterScripted(t, e.models, teamRoute, model) })
	return model, board, reg, e, lead
}

// treeComposition is teamComposition with the teamRoute model mount
// registers on the env's routes.
func treeComposition(t *testing.T, cfg team.Config, target subagenttools.Config, mount func(*env)) (*team.Board, *views.Registry, *env, func() subagent.Result) {
	t.Helper()
	c, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	items := map[string]*cordis.Component{}
	for _, name := range []string{subagent.Name, subagenttools.TargetName, subagenttools.ControlName, team.Name, teamtools.Name} {
		it, err := c.Lookup(name)
		if err != nil {
			t.Fatalf("the binary's catalogue: %v", err)
		}
		items[name] = it.Component
	}
	e := newEnv(t)
	mount(e)
	must(agent.Agents.Provide(e.root, e.reg))
	e.mountBoundary()
	reg := views.New()
	must(views.Key.Provide(e.root, reg))
	must(0, must(e.root.Use(items[subagent.Name], subagent.Config{MaxDepth: 2})).Wait())
	must(0, must(e.root.Use(items[team.Name], cfg)).Wait())
	must(0, must(e.root.Use(items[subagenttools.TargetName], target)).Wait())
	must(0, must(e.root.Use(items[subagenttools.ControlName], subagenttools.Limits{})).Wait())
	must(0, must(e.root.Use(items[teamtools.Name], cordis.None{})).Wait())

	var rt subagent.Runtime
	var board *team.Board
	var owner *cordis.Context
	must(0, must(e.root.Inject([]string{subagent.Key.Name(), team.Key.Name()}, func(ctx *cordis.Context) (err error) {
		owner = ctx
		if rt, err = subagent.Key.Get(ctx); err != nil {
			return err
		}
		board, err = team.Key.Get(ctx)
		return err
	})).Wait())
	lead := func() subagent.Result {
		return settled(t, must(rt.Start(owner, subagent.Spec{Session: "lead", Prompt: "do it", Model: &agent.ModelSelection{Route: teamRoute}})))
	}
	return board, reg, e, lead
}

// teamSeen reports whether request i of model offered the task tools and
// carried the team policy.
func teamSeen(model *fakemodel.Scripted, i int) (tool, policy bool) {
	req := model.Attempts()[i].Request
	return slices.ContainsFunc(req.Tools(), func(s vocab.ToolSchema) bool { return s.Name == teamtools.CreateName }),
		requestSays(model, i, "# Team board")
}

// requestSays reports whether request i's messages (the system prompt and
// the runtime contexts included), JSON-encoded, contain s.
func requestSays(model *fakemodel.Scripted, i int, s string) bool {
	return strings.Contains(string(must(json.Marshal(must(model.Attempts()[i].Request.Messages())))), s)
}

func requestText(model *fakemodel.Scripted) string {
	var out []string
	for _, a := range model.Attempts() {
		out = append(out, string(must(json.Marshal(must(a.Request.Messages())))))
	}
	return strings.Join(out, "\n---\n")
}

// A forked child inherits its creator's conversation, yet its identity is
// derived from the live tree at each step: the root lead's requests say it is
// lead; its forked child's request carries lead's earlier turn, and its own
// identity (rev, delegated by lead) follows the inherited one.
func TestIdentityContextIsRightAfterAFork(t *testing.T) {
	model, _, _, e, _ := teamComposition(t, team.Config{}, subagenttools.Config{Instance: "reviewer", Fork: true},
		fakemodel.Answer("noted"),
		calls("c1", "subagent_reviewer", `{"description":"review","prompt":"review the diff","name":"rev","wait":true}`),
		fakemodel.Answer("looks good"), fakemodel.Answer("done"))
	h := must(e.reg.Create(e.root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: teamRoute}}))
	// Required context: suppressing every optional context keeps it.
	must(0, must(e.root.Inject([]string{prompt.Key.Name()}, func(c *cordis.Context) error {
		ps, err := prompt.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = ps.Suppress(c, prompt.AllContexts)
		return err
	})).Wait())
	turn := func(text string, requests int) {
		t.Helper()
		must(agent.Send(bg, h.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: "test", Text: text}))
		deadline := time.Now().Add(10 * time.Second)
		for len(model.Attempts()) < requests && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		must(0, agent.WaitIdle(bg, h.Agent()))
		ls, _ := e.sess.Get("lead")
		must(ls.Flush(bg))
	}
	turn("remember the lighthouse", 1)
	turn("now review", 4)
	if n := len(model.Attempts()); n != 4 {
		t.Fatalf("%d requests; tool results %v", n, e.toolResults("lead"))
	}
	if !requestSays(model, 0, `You are agent \"lead\", the root of your agent tree.`) {
		t.Fatalf("the root's identity: %s", requestText(model))
	}
	// 2 is the forked child's first request.
	if !requestSays(model, 2, "remember the lighthouse") {
		t.Fatalf("the child is not a fork of the lead: %s", requestText(model))
	}
	// Snapshots are logged, so the child inherits lead's; its own follows it
	// and is the one in force.
	child := string(must(json.Marshal(must(model.Attempts()[2].Request.Messages()))))
	own := strings.LastIndex(child, `You are a subagent delegated by agent \"lead\". Your name is \"rev\".`)
	if own < 0 || own < strings.LastIndex(child, `You are agent \"lead\"`) {
		t.Fatalf("the forked child's identity: %s", child)
	}
	// The lead's next step is re-derived: its tree now has rev.
	if !requestSays(model, 3, `You are agent \"lead\", the root of your agent tree.\nYour tree has 2 agent(s).`) {
		t.Fatalf("the lead's identity after the fork: %s", requestText(model))
	}
}

// DH-D-SUBAGENT-9 at the product boundary, composed from the binary's
// catalogue with no test tool. With the default configuration team mode is
// off: neither the lead's nor its child's requests carry the task tools or
// the policy. With defaultEnabled the new root's initial selection is on, so
// every request of the tree carries them from the first, the lead creates
// and claims a task as itself, and the selection is saved in the root's log.
func TestTeamBoardThroughTheCatalogue(t *testing.T) {
	reviewer := subagenttools.Config{Instance: "reviewer"}
	delegate := calls("c1", "subagent_reviewer", `{"description":"review","prompt":"review the diff","name":"rev","wait":true}`)
	t.Run("off by default", func(t *testing.T) {
		model, board, reg, e, lead := teamComposition(t, team.Config{}, reviewer,
			delegate, fakemodel.Answer("looks good"), fakemodel.Answer("done"))
		if r := lead(); r.Stop != subagent.StopCompleted || r.Output != "done" {
			t.Fatalf("lead settled %+v; tool results %v", r, e.toolResults("lead"))
		}
		if n := len(model.Attempts()); n != 3 {
			t.Fatalf("%d model requests", n)
		}
		// 0: the lead, 1: its child rev, 2: the lead after rev's answer.
		for i := range 3 {
			if tool, policy := teamSeen(model, i); tool || policy {
				t.Fatalf("request %d with the mode off: team tools %v, policy %v", i, tool, policy)
			}
		}
		if on, err := board.Mode(bg, "lead"); err != nil || on {
			t.Fatalf("mode %v, %v", on, err)
		}
		// subagent.tools' required identity context, derived from the tree.
		if !requestSays(model, 0, `You are agent \"lead\", the root of your agent tree.`) ||
			!requestSays(model, 1, `You are a subagent delegated by agent \"lead\". Your name is \"rev\".`) ||
			!requestSays(model, 2, `Your tree has 2 agent(s).`) {
			t.Fatalf("identity context missing; requests %s", requestText(model))
		}
		var keys []string
		for _, s := range reg.Status(bg) {
			keys = append(keys, s.Key)
		}
		if !strings.Contains(strings.Join(keys, ","), team.BoardKey) {
			t.Fatalf("registered folds %v", keys)
		}
	})
	t.Run("defaultEnabled", func(t *testing.T) {
		model, board, _, e, lead := teamComposition(t, team.Config{DefaultEnabled: true}, reviewer,
			delegate, fakemodel.Answer("looks good"),
			calls("c2", teamtools.CreateName, `{"subject":"write tests"}`),
			calls("c3", teamtools.UpdateName, `{"id":"1","op":"claim","expected_revision":1}`),
			fakemodel.Answer("done"))
		if r := lead(); r.Stop != subagent.StopCompleted || r.Output != "done" {
			t.Fatalf("lead settled %+v; tool results %v", r, e.toolResults("lead"))
		}
		if n := len(model.Attempts()); n != 5 {
			t.Fatalf("%d model requests", n)
		}
		for i := range 5 {
			if tool, policy := teamSeen(model, i); !tool || !policy {
				t.Fatalf("request %d with the mode on: team tools %v, policy %v", i, tool, policy)
			}
		}
		st := must(board.List(bg, "lead", team.Actor{Agent: "lead"}, team.Filter{}))
		if len(st) != 1 || st[0].Subject != "write tests" || st[0].Owner != "lead" || st[0].Status != team.StatusInProgress || st[0].Actor != (team.Actor{Agent: "lead"}) {
			t.Fatalf("tasks %+v; tool results %v", st, e.toolResults("lead"))
		}
		var seeded []team.Mode
		rd, done := must2(e.sess.OpenRead(bg, "lead"))
		defer done()
		for _, ev := range must(rd.Read(bg, 0, 0)) {
			if ev.Type() == team.ModeType.Name() {
				seeded = append(seeded, must(team.ModeType.As(ev)))
			}
		}
		if len(seeded) != 1 || !seeded[0].On || seeded[0].Actor != (team.Actor{Principal: team.ConfigPrincipal}) {
			t.Fatalf("the lead's team/mode records %+v", seeded)
		}
	})
}
