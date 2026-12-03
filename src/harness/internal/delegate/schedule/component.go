package schedule

import (
	"context"
	"fmt"
	"reflect"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// Name is the component's catalogue name.
const Name = "jobs.schedule"

// Key is the schedule service (schedule.Key).
var Key = cordis.NewServiceKey[*Service]("schedule.service")

// Component is jobs.schedule (DH-D-JOBS-5): the schedule store over the
// home database session.store opened, and the firing service over this
// process's agents and sessions, provided under Key. With fire it runs the
// wake loop until its fiber unloads; every process may, and the claims make
// each occurrence one delivery. A carrier's ActivatorKey brings up a target's
// agent; without one AgentActivator resumes it here. The carrier is looked up
// at each delivery, so one loaded after this component is the one used.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	st, err := session.StoreKey.Get(ctx)
	if err != nil {
		return err
	}
	home, ok := st.(Home)
	if !ok {
		return fmt.Errorf("schedule: the session store %T is not a home database", st)
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	agents, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	sch, err := Open(ctx.Lifetime(), home, c.WithDefaults())
	if err != nil {
		return err
	}
	act := &ProvidedActivator{Ctx: ctx, Fallback: &AgentActivator{Agents: agents, Owner: ctx}}
	to := &SessionDeliverer{Sessions: sessions, Store: st, Agents: agents, Activator: act}
	// The archive marks live in the home database: the store's own, else
	// kv.DBKey's. A store with neither has no archive to honour.
	db, ok := st.(kv.DB)
	if !ok {
		db, ok = kv.DBKey.Lookup(ctx)
	}
	if ok && db != nil {
		reg, err := workspace.Open(ctx.Lifetime(), db)
		if err != nil {
			return err
		}
		to.Archived = ArchivedBy(reg)
	}
	svc := NewService(sch, to)
	var mu sync.Mutex
	watches := map[agent.Ref]func(){}
	if _, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		if in, ok := agent.InboxOf(n.Agent); ok && in != nil {
			stop := svc.Observe(ctx.Lifetime(), in)
			mu.Lock()
			watches[n.Agent.Ref()] = stop
			mu.Unlock()
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		mu.Lock()
		stop := watches[n.Ref]
		delete(watches, n.Ref)
		mu.Unlock()
		if stop != nil {
			stop()
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := ctx.Effect(Name+".wake", func() (cordis.Disposer, error) {
		run, cancel := context.WithCancel(ctx.Lifetime())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = svc.Run(run)
		}()
		return func() error { cancel(); <-done; return nil }, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, svc)
	return err
}, cordis.WithInject(session.StoreKey.Name(), session.Key.Name(), agent.Agents.Name()))

// ArchivedBy is SessionDeliverer.Archived over m, the workspace archive
// marks: a session archived, or being archived, is target-archived.
func ArchivedBy(m workspace.Marks) func(ctx context.Context, id string) (bool, error) {
	return func(ctx context.Context, id string) (bool, error) {
		f, err := m.Flags(ctx, session.ID(id))
		return f.Archive.Hidden(), err
	}
}

// Item is the jobs.schedule catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
