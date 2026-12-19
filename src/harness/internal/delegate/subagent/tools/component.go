package subagenttools

import (
	"context"
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// The components' catalogue names.
const (
	TargetName  = "tool.subagent"
	ControlName = "subagent.tools"
)

// TargetComponent is tool.subagent, one per configured target: it registers
// the target's delegation tool in the tool registry of the composition that
// mounts it, and owns the children the tool starts. The model catalogue is
// looked up at each call, so a route is checked against the one mounted then.
var TargetComponent = cordis.Define(TargetName, func(ctx *cordis.Context, c Config) error {
	rt, err := subagent.Key.Get(ctx)
	if err != nil {
		return err
	}
	tr, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	prep := local.Spawn()
	if c.Fork && c.Runner != "" {
		return fmt.Errorf("%s: a target with runner %q takes no fork", TargetName, c.Runner)
	}
	if c.Fork {
		s, err := session.Key.Get(ctx)
		if err != nil {
			return err
		}
		prep = local.Fork(s)
	}
	cat := func() *llm.Catalogue {
		v, _ := llm.CatalogueKey.Lookup(ctx)
		return v
	}
	spills := func() spill.Store {
		v, _ := spill.Key.Lookup(ctx)
		return v
	}
	runners := func(p string) subagent.Runner {
		v, _ := subagent.RunnerKey(p).Lookup(ctx)
		return v
	}
	d, err := NewTarget(rt, ctx, c, cat, prep).WithSpill(spills).WithRunners(runners).Declaration()
	if err != nil {
		return err
	}
	_, err = tr.Register(ctx, d)
	return err
}, cordis.WithInject(subagent.Key.Name(), tools.Key.Name()))

// Limits is subagent.tools' configuration: the bound on a message.
type Limits struct {
	MaxMessageBytes int `json:"maxMessageBytes,omitempty"`
}

// ControlComponent is subagent.tools: send_message, wait_agent,
// interrupt_agent and list_agents, and the identity and communication
// guidance as required runtime context (not suppressible); a cold target a
// message resumes is owned by this component.
var ControlComponent = cordis.Define(ControlName, func(ctx *cordis.Context, c Limits) error {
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
	ctl := NewControl(rt, ctx, c.MaxMessageBytes)
	for _, d := range ctl.Declarations() {
		if _, err := tr.Register(ctx, d); err != nil {
			return err
		}
	}
	_, err = ps.Context(ctx, prompt.RuntimeContext{Name: ContextName, Func: func(in prompt.Input) (string, bool, error) {
		return ctl.Identity(context.Background(), in.Target().Agent.Session)
	}})
	return err
}, cordis.WithInject(subagent.Key.Name(), tools.Key.Name(), prompt.Key.Name()))

// TargetItem is the tool.subagent catalogue item.
func TargetItem() catalog.Item {
	return catalog.Item{Name: TargetName, Component: TargetComponent, Config: reflect.TypeFor[Config]()}
}

// ControlItem is the subagent.tools catalogue item.
func ControlItem() catalog.Item {
	return catalog.Item{Name: ControlName, Component: ControlComponent, Config: reflect.TypeFor[Limits]()}
}
