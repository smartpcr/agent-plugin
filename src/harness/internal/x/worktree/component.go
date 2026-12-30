package worktree

import (
	"context"
	"reflect"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the component's catalogue name.
const Name = "x.worktree.service"

// Key is the worktree seam.
var Key = cordis.NewServiceKey[Service](Name)

// Component is x.worktree.service (C208), off by default: no shipped profile
// mounts it (bundles/optional.yml). It provides Key, sweeps the journal in the
// background once loaded, and cleans up after a session that is archived, or
// deleted by this process or another. Unloading it cancels and awaits what it runs, and removes nothing.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	d := Deps{OnCleanup: func(a CleanupArgs) {
		// A deleted session has no page left that could show what was kept.
		if a.Status == StatusRetained && a.Reason == ReasonDirty {
			ctx.Logger().Errorf("%s: worktree %s of session %s is kept: it has uncommitted files %q. By hand: %q",
				Name, a.Path, a.Session, a.Files, a.Commands)
		}
		CleanupChanged.Notify(ctx, a)
	}}
	var err error
	if d.Sessions, err = session.Key.Get(ctx); err != nil {
		return err
	}
	if d.Store, err = session.StoreKey.Get(ctx); err != nil {
		return err
	}
	if d.Workdir, err = workdir.ServiceKey.Get(ctx); err != nil {
		return err
	}
	if d.Resolver, err = sandbox.ResolverKey.Get(ctx); err != nil {
		return err
	}
	if d.Sandbox, err = sandbox.ServiceKey.Get(ctx); err != nil {
		return err
	}
	if d.Views, err = views.Key.Get(ctx); err != nil {
		return err
	}
	// The store is the home's one database (kv.Component); only some profiles
	// mount storage.db, which hands out the same.
	home, ok := d.Store.(Home)
	if !ok {
		return herr.New(CodeInvalid, "the worktree journal needs the home database: this one has no host liveness")
	}
	d.Home = home
	marks, err := workspace.Open(ctx.Lifetime(), home)
	if err != nil {
		return err
	}
	d.Archived = func(ctx context.Context, id session.ID) (bool, error) {
		f, err := marks.Flags(ctx, id)
		return f.Archive == workspace.ArchiveArchived, err
	}
	s, err := New(ctx.Lifetime(), cfg, d)
	if err != nil {
		return err
	}
	log := ctx.Logger()
	var wg sync.WaitGroup
	run, stop := context.WithCancel(context.Background())
	if _, err := ctx.Effect("worktree seam", func() (cordis.Disposer, error) {
		return func() error { stop(); wg.Wait(); s.Close(); return nil }, nil
	}); err != nil {
		stop()
		s.Close()
		return err
	}
	clean := func(cause Cause) func(*cordis.Context, session.ID) error {
		return func(_ *cordis.Context, id session.ID) error {
			wg.Go(func() {
				if err := s.Cleanup(run, id, cause); err != nil {
					log.Errorf("%s: cleaning up after session %s: %v", Name, id, err)
				}
			})
			return nil
		}
	}
	if _, err := session.Deleted.On(ctx, clean(CauseDelete)); err != nil {
		return err
	}
	if _, err := workspace.Archived.On(ctx, clean(CauseArchive)); err != nil {
		return err
	}
	if _, err := workspace.Unarchived.On(ctx, func(_ *cordis.Context, a workspace.UnarchivedArgs) error {
		return s.Unarchived(a.Context, a.Session)
	}); err != nil {
		return err
	}
	resume := func(x session.ReadSession) {
		if err := s.Resume(run, x); err != nil {
			log.Errorf("%s: session %s: its worktree could not be held: %v", Name, x.ID(), err)
		}
	}
	if _, err := session.Created.On(ctx, func(_ *cordis.Context, a session.CreatedArgs) error {
		resume(a.Session)
		return nil
	}); err != nil {
		return err
	}
	if _, err := session.Closed.On(ctx, func(_ *cordis.Context, a session.ClosedArgs) error { s.ungrant(a.ID); return nil }); err != nil {
		return err
	}
	for _, x := range d.Sessions.Live() {
		resume(x)
	}
	wg.Go(func() {
		err := s.Sweep(run, func(o Op) {
			log.Errorf("%s: a %s of worktree %s is uncertain: %s; nothing was removed. By hand: %q", Name, o.Kind, o.Path, o.Error, o.Commands())
		})
		if err != nil && run.Err() == nil {
			log.Errorf("%s: start-up sweep: %v", Name, err)
		}
		t := time.NewTicker(cfg.WithDefaults().ReapInterval)
		defer t.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-t.C:
			}
			if err := s.Reap(run); err != nil && run.Err() == nil {
				log.Errorf("%s: cleaning up after deleted sessions: %v", Name, err)
			}
		}
	})
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(session.Key.Name(), session.StoreKey.Name(), workdir.ServiceKey.Name(), sandbox.ResolverKey.Name(),
	sandbox.ServiceKey.Name(), views.Key.Name()))

// Item is the x.worktree.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
