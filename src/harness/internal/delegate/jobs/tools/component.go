package jobtools

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/steer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "tool.jobs"

// Component is tool.jobs: it attaches a jobs controller at its context and
// registers job_output, job_list and job_kill in
// the tool registry over the jobs registry, with one steer watch for its
// scope. The agent registry is looked up at each call; without one a wait is
// released by settlement or timeout only.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	reg, err := jobs.Key.Get(ctx)
	if err != nil {
		return err
	}
	tr, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	w := &steer.Watches{}
	if _, err := ctx.Effect("tool.jobs.steer", func() (cordis.Disposer, error) {
		return func() error { w.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	// The controller serves every agent whose scope chain reaches ctx: the
	// agents bound to the preset that mounts this child (DH-ADR-JOBS-1).
	if _, err := reg.AttachController(ctx, Name); err != nil {
		return err
	}
	inboxes := func(ref agent.Ref) *agent.Inbox {
		agents, ok := agent.Agents.Lookup(ctx)
		if !ok || agents == nil {
			return nil
		}
		a, err := agents.Resolve(ref)
		if err != nil {
			return nil
		}
		in, _ := agent.InboxOf(a)
		return in
	}
	for _, d := range New(reg, c, inboxes, w).Declarations() {
		if _, err := tr.Register(ctx, d); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(jobs.Key.Name(), tools.Key.Name()))

// Item is the tool.jobs catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
