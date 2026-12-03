package builtin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	skilltool "github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
)

// ADR-CONTEXT-8: a registered command of the same name wins over a skill. The
// command is looked up where the invoking agent sees it: two agents in one
// preset's scope, only agent A having its own /review, so A's /review runs the
// command and B's loads the skill; a preset-wide /lint wins for both; an agent
// whose scope cannot be resolved invokes nothing.
//
//dsh:test DH-T-CONTEXT-22
func TestSkillInvocationHonoursTheInvokingAgentsCommands(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	tab := scope.NewTable(root)
	cmds := command.NewRegistry(tab)
	preset, err := tab.New(root, "preset")
	if err != nil {
		t.Fatal(err)
	}
	scA, err := tab.New(root, "agent-a", preset.Key())
	if err != nil {
		t.Fatal(err)
	}
	scB, err := tab.New(root, "agent-b", preset.Key())
	if err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, command.Call) (string, error) { return "", nil }
	if _, err := cmds.Register(scA.Ctx(), command.Command{Name: "review", Summary: "A's review.", Run: run}); err != nil {
		t.Fatal(err)
	}
	if _, err := cmds.Register(preset.Ctx(), command.Command{Name: "lint", Summary: "Lint.", Run: run}); err != nil {
		t.Fatal(err)
	}
	refA, refB, gone := agent.Ref{Session: "a", Incarnation: 1}, agent.Ref{Session: "b", Incarnation: 1}, agent.Ref{Session: "gone", Incarnation: 1}
	scopes := func(r agent.Ref) (scope.Key, error) {
		switch r {
		case refA:
			return scA.Key(), nil
		case refB:
			return scB.Key(), nil
		}
		return scope.Key{}, errors.New("no such agent")
	}

	reg := skill.New(skill.Default(), nil)
	var defs []skill.Definition
	for _, n := range []string{"review", "lint"} {
		defs = append(defs, skill.Definition{
			Entry: skill.Entry{Candidate: skill.Candidate{Name: n, Description: n + ".", UserInvocable: true, Path: "/p/.dsh/skills/" + n + ".md"}},
			Body:  skill.Body{Text: strings.ToUpper(n) + "-BODY", Digest: n},
		})
	}
	if _, err := reg.RegisterProvider(root, skill.Static(defs...), skill.ProviderOptions{Name: "test.project", Class: skill.ClassProject}); err != nil {
		t.Fatal(err)
	}
	sk, err := skilltool.New(reg, func(agent.Ref) (string, error) { return "/p", nil }, skilltool.Default())
	if err != nil {
		t.Fatal(err)
	}
	inv := sk.Invocations(agentCommands(func() (*command.Registry, bool) { return cmds, true }, scopes))

	invoke := func(a agent.Ref, text string) (string, error) {
		m, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock(text))
		if err != nil {
			t.Fatal(err)
		}
		out, err := inv.Contribute(context.Background(), request.Input{Agent: a, Claimed: []vocab.Message{m}})
		var got []string
		for _, m := range out.After["u1"] {
			got = append(got, m.Blocks()[0].Text.Text)
		}
		return strings.Join(got, "\n"), err
	}
	for _, c := range []struct {
		a    agent.Ref
		text string
		want string // "" -- nothing injected
	}{
		{refA, "/review the diff", ""},
		{refB, "/review the diff", "REVIEW-BODY"},
		{refA, "/lint", ""},
		{refB, "/lint", ""},
	} {
		got, err := invoke(c.a, c.text)
		if err != nil || (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s %q: injected %q, %v; want %q", c.a, c.text, got, err, c.want)
		}
	}
	if got, err := invoke(gone, "/review"); err == nil || got != "" {
		t.Errorf("an unresolved agent: injected %q, %v; want an error and nothing", got, err)
	}
	none := sk.Invocations(agentCommands(func() (*command.Registry, bool) { return nil, false }, scopes))
	m, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("/review"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := none.Contribute(context.Background(), request.Input{Agent: refA, Claimed: []vocab.Message{m}}); err != nil || len(got.After["u1"]) != 1 {
		t.Errorf("no command registry: %v, %v; want review loaded", got.After, err)
	}
}
