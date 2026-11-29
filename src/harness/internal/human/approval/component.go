package approval

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// Name is the catalogue name of Component.
const Name = "human.approval"

// Component is human.approval (interaction-credentials.md §6.1): the approval
// service over the tree's interaction registry (human.Key) with a session grant
// table, bound to the agent lifecycle as cli.headless and wire.sdk bind theirs
// (the service first, then the grants), with the approval-policy prompt section
// registered. It provides the service under Key, so the tool pipeline asks the
// registry instead of failing closed. Nothing about the policy changes: the
// default is PolicyAsk, and a request nobody answers still settles unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := human.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	grants := NewGrants()
	svc := New(Config{Registry: reg, Grants: grants, Sessions: sessions})
	if _, err := svc.Bind(ctx, sessions); err != nil {
		return err
	}
	if _, err := grants.Bind(ctx, sessions); err != nil {
		return err
	}
	if _, err := svc.RegisterPromptSection(ctx, ps); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, svc)
	return err
}, cordis.WithInject(human.Key.Name(), session.Key.Name(), prompt.Key.Name()))
