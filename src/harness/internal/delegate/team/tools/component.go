package teamtools

import (
	"context"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// Name is the component's catalogue name.
const Name = "team.tools"

// SectionName is the team policy section's name.
const SectionName = "team-policy"

// Component is team.tools: it registers the four task tools and the policy
// section, each resolved per step from the caller's root's mode. It has no
// settings.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	b, err := team.Key.Get(ctx)
	if err != nil {
		return err
	}
	rt, err := subagent.Key.Get(ctx)
	if err != nil {
		return err
	}
	tr, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	t := New(b, func(ctx context.Context, agent session.ID) (session.ID, error) {
		tree, err := rt.Tree(ctx, agent)
		if err != nil || len(tree) == 0 {
			return "", err
		}
		return tree[0].Session, nil
	})
	for _, d := range t.Declarations() {
		if _, err := tr.Register(ctx, d); err != nil {
			return err
		}
	}
	_, err = ps.Section(ctx, prompt.Section{Name: SectionName, Order: prompt.OrderTools + 50, Literal: true,
		Func: func(in prompt.Input) (string, error) {
			return t.PolicyFor(context.Background(), in.Target().Agent.Session), nil
		}})
	return err
}, cordis.WithInject(team.Key.Name(), subagent.Key.Name(), tools.Key.Name(), prompt.Key.Name()))

// Item is the team.tools catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[cordis.None]()}
}
