package computer

import (
	"os"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "computer.service"

// Component is computer.service (document-browser-computer.md §6.1): the Seam
// under Key with an empty slot, its policy listener and guard on the tool
// registry, and the desktop lease, released when the holder's turn ends (its
// agent goes idle) or the agent is disposed. It contains no provider.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	var self []string
	if exe, err := os.Executable(); err == nil {
		self = append(self, exe)
	}
	s, err := New(Options{Config: cfg, Self: self})
	if err != nil {
		return err
	}
	if _, err := agent.StatusChanged.On(ctx, func(_ *cordis.Context, n agent.StatusNotice) error {
		if n.Status == agent.StatusIdle {
			s.EndTurn(n.Agent)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		s.Close(n.Ref)
		return nil
	}); err != nil {
		return err
	}
	if _, err := reg.Decide(ctx, PolicyName, s.Policy); err != nil {
		return err
	}
	if _, err := reg.Guard(ctx, GuardName, s.Guard); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(tools.Key.Name()))

// Item is the computer.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
