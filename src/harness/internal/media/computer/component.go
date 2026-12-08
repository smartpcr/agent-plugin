package computer

import (
	"os"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "computer.service"

// Component is computer.service (document-browser-computer.md §6.1): the Seam
// under Key with an empty slot, its policy listener and guard on the tool
// registry, and the desktop lease, a lock file in the user's runtime directory
// (DesktopLeaseFile), released when the turn/end of the holder session's turn
// that took it commits or the session closes. When no such directory can be
// located the desktop is unavailable: the lease never falls back to one
// process.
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
	o := Options{Config: cfg, Self: self, Publish: func(st Status) { StatusChanged.Notify(ctx, st) }, Turn: func(id session.ID) int {
		if ss, ok := session.Key.Lookup(ctx); ok {
			if s, ok := ss.Get(id); ok {
				return s.Open().LastTurn
			}
		}
		return 0
	}}
	if o.LeaseFile, o.LeaseErr = DesktopLeaseFile(); o.LeaseErr != nil {
		ctx.Logger().Errorf("computer.service: no session can take the desktop: %v", o.LeaseErr)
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
			if p, err := event.TurnEndType.As(a.Event); err == nil {
				s.EndTurn(a.Session.ID(), p.Turn)
			}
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
