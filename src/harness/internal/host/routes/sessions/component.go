package sessions

import (
	"context"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// Name is the component's catalogue name.
const Name = "host.routes.sessions"

// Config configures the component; it has no fields yet.
type Config struct{}

// Component is host.routes.sessions: it registers Routes on the host.web table
// (web.Key) as its effect, so unloading it removes them. The conversation
// commands, the session store and its query, the title service and the agents
// are the ones the tree provides when a request runs. No queue editor,
// attachment store or file source is provided yet: those routes answer 503.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ Config) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	t := &tree{ctx: ctx}
	_, err = routes.Handle(ctx, Routes(Deps{
		Commands: func() (conversation.Commands, bool) { return conversation.Key.Lookup(ctx) },
		Query:    t.query,
		Store:    func() (store.Store, bool) { return session.StoreKey.Lookup(ctx) },
		Titles:   func() (*title.Service, bool) { return title.Key.Lookup(ctx) },
		Agents:   func() (agent.Registry, bool) { return agent.Agents.Lookup(ctx) },
		Log:      ctx.Logger().Errorf,
	})...)
	return err
}, cordis.WithInject(web.Key.Name()))

// tree reads the services of the component's tree on each request; the
// workspace registry is opened once per database.
type tree struct {
	ctx *cordis.Context

	mu  sync.Mutex
	db  kv.DB
	reg *workspace.Registry
}

// query reads the tree's session store, grouped by and filtered with the home
// database's workspace registry when there is one.
func (t *tree) query() (*query.Service, bool) {
	st, ok := session.StoreKey.Lookup(t.ctx)
	if !ok || st == nil {
		return nil, false
	}
	reg, err := t.registry(context.Background())
	if err != nil {
		t.ctx.Logger().Errorf("routes/sessions: open the workspace registry: %v", err)
		return nil, false
	}
	return query.New(st, query.WithWorkspaces(reg)), true
}

func (t *tree) registry(ctx context.Context) (*workspace.Registry, error) {
	db, ok := kv.DBKey.Lookup(t.ctx)
	if !ok || db == nil {
		return nil, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reg != nil && t.db == db {
		return t.reg, nil
	}
	reg, err := workspace.Open(ctx, db)
	if err != nil {
		return nil, err
	}
	t.db, t.reg = db, reg
	return reg, nil
}
