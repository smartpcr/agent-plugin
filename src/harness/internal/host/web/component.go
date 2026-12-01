package web

import (
	"context"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// Name is the component's catalogue name.
const Name = "host.web"

// Prefix is the listener mount the table serves under: every path no longer mount
// (assets, sign-in) claims.
const Prefix = "/"

// Key is the route table.
var Key = cordis.NewServiceKey[*Routes]("host.web")

// Component is host.web: it mounts a new table on the listener, Required except for
// a Public route's class, so a route runs only after admission with the peer in its
// request context. The listener's own refusals and the launch exchange's security
// headers come from the table, so only host/web writes them (rule 3). It
// provides the table under Key. Unloading it removes the mount, and every component
// that registered routes depends on Key, so its routes leave first. Every request is
// decided by the host.access service the tree provides (C58 depends on C59), so a
// kind or policy registered on access.Key is the one the mounted table filters by.
// An On rule's Session and Workspace parameters resolve over the tree's session
// store (session.StoreKey) and home database (kv.DBKey), read optionally on each
// request: a tree without them still serves, and such a route answers web/internal.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	l, err := listen.Key.Get(ctx)
	if err != nil {
		return err
	}
	acc, err := access.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes := New(cfg, Options{Log: ctx.Logger().Errorf, Origin: l.Origin, Access: acc, Resolver: &treeStores{ctx: ctx}})
	if err := l.Mount(ctx, listen.Mount{Prefix: Prefix, Classify: routes.Classify, Stream: routes.Streams,
		UncompressedFor: routes.Uncompressed, Headers: routes.Headers, Refuse: routes.Refuse, Serve: routes}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, routes)
	return err
}, cordis.WithInject(listen.Key.Name(), access.Key.Name()))

// treeStores is access.Stores over the services the tree provides when a request
// resolves, so a store or database that loads after host.web, or is replaced, is
// the one read. The workspace registry is opened once per database.
type treeStores struct {
	ctx *cordis.Context

	mu  sync.Mutex
	db  kv.DB
	reg *workspace.Registry
}

// Resolve implements access.Resolver.
func (t *treeStores) Resolve(ctx context.Context, f access.From, value string) ([]access.Resource, error) {
	var s access.Stores
	reg, err := t.registry(ctx)
	if err != nil {
		return nil, err
	}
	s.Workspaces = reg
	if st, ok := session.StoreKey.Lookup(t.ctx); ok && st != nil {
		s.Sessions = query.New(st, query.WithWorkspaces(reg))
	}
	return s.Resolve(ctx, f, value)
}

// registry is the workspace registry of the tree's database; nil without one.
func (t *treeStores) registry(ctx context.Context) (*workspace.Registry, error) {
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
