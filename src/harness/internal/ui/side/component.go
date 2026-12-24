package side

import (
	"context"
	"errors"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the component's catalogue name.
const Name = "ui.side"

// Component is ui.side: it opens the tab store over the home database,
// provides the kind registry under Key with FileKind registered, contributes
// Asides to ui.shell, adds Routes and the start page's entry choices
// (side.hidden) on host.web and registers the side stream topic (live.go). A sweep releases the tabs
// of deleted sessions at start and then every SweepEvery.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	tabs, err := Open(ctx.Lifetime(), db)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	hidden, err := prefs.Declare(ctx, HiddenPref, []string{})
	if err != nil {
		return err
	}
	s := &Surface{Kinds: &Registry{}, Tabs: tabs, Log: ctx.Logger().Errorf,
		Entries: &Entries{List: entries.List{Get: hidden.Get, Set: hidden.Set}, Links: func(p ui.Principal) (string, string) { return entries.Links(routes, p) }}}
	if err := s.Kinds.Register(ctx, FileKind); err != nil {
		return err
	}
	for _, c := range append(s.Asides(), s.Toggle()) {
		if err := sh.Contribute(ctx, shell.Permitted(ctx, "side.show", c)); err != nil {
			return err
		}
	}
	if _, err := routes.Handle(ctx, append(s.Routes(), s.entriesRoute())...); err != nil {
		return err
	}
	if err := hub.Register(ctx, s.Source()); err != nil {
		return err
	}
	if _, err := ctx.Effect(Name+"/sweep", func() (cordis.Disposer, error) {
		sweep := func() {
			st, ok := session.StoreKey.Lookup(ctx)
			if !ok || st == nil {
				return
			}
			if gone, err := tabs.Sweep(context.Background(), Deleted(st)); err != nil {
				ctx.Logger().Warnf("ui.side: releasing tabs of %v: %v", gone, err)
			}
		}
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			sweep()
			t := time.NewTicker(SweepEvery)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					sweep()
				}
			}
		}()
		return func() error { close(stop); <-done; return nil }, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(kv.DBKey.Name(), web.Key.Name(), shell.Key.Name(), stream.Key.Name(), prefs.Key.Name()))

// SweepEvery is how often the tabs of deleted sessions are released.
const SweepEvery = time.Minute

// Deleted reports a session st no longer has (deleted or never there); a
// failed read keeps the tabs.
func Deleted(st store.Store) func(context.Context, session.ID) bool {
	return func(ctx context.Context, sid session.ID) bool {
		_, err := st.Stat(ctx, string(sid))
		return errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted)
	}
}
