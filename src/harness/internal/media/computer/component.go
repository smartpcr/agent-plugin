package computer

import (
	"os"
	"path/filepath"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "computer.service"

// LeaseFileName is the desktop lease's lock file in the home's run directory.
const LeaseFileName = "computer-desktop.lock"

// Component is computer.service (document-browser-computer.md §6.1): the Seam
// under Key with an empty slot, its policy listener and guard on the tool
// registry, and the desktop lease, a lock file in the home's run directory,
// released when the holder session's turn/end commits or the session closes.
// Every change of the slot or the lease is notified as StatusChanged on this
// fiber. It contains no provider.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	var self []string
	if exe, err := os.Executable(); err == nil {
		self = append(self, exe)
	}
	o := Options{Config: cfg, Self: self, Publish: func(st Status) { StatusChanged.Notify(ctx, st) }}
	if l, ok := home.Key.Lookup(ctx); ok && l.Root() != "" {
		o.LeaseFile = filepath.Join(l.Run(), LeaseFileName)
	}
	s, err := New(o)
	if err != nil {
		return err
	}
	if _, err := ctx.Effect(Name+".lease", func() (cordis.Disposer, error) {
		return func() error { s.dispose(); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == event.TurnEndType.Name() {
			s.EndTurn(a.Session.ID())
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := session.Closed.On(ctx, func(_ *cordis.Context, a session.ClosedArgs) error {
		s.Close(a.ID)
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		s.Close(n.Ref.Session)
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
