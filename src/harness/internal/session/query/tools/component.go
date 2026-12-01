package tools

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "session.tools"

// Config is session.tools' configuration: the policy part of the callers'
// visibility (DH-D-VIEW-7).
type Config struct {
	// Hidden lets the tools list pending and archived sessions too; by default
	// an agent sees what the session list shows (query.Viewer).
	Hidden bool `json:"hidden,omitempty"`
}

// Configured is the policy of cfg: a call attributed to an agent sees as
// query.Viewer, or query.Operator with Hidden; a call attributed to no agent
// sees nothing.
func Configured(cfg Config) Policy {
	return func(_ context.Context, run htools.Run) (query.Caller, error) {
		if run.Agent.Session == "" {
			return query.Caller{}, nil
		}
		if cfg.Hidden {
			return query.Operator(), nil
		}
		return query.Viewer(), nil
	}
}

// ErrNoStore is a call made while the tree provides no session store.
var ErrNoStore = errors.New("session.tools: no session store is mounted")

// Component is session.tools: it registers list_session and list_workspace on
// the tool registry (tools.Key) as its effects, so unloading it removes them.
// It is a separate component from the query so that a preset without the
// tools pays no prompt tokens. Each call reads the session store
// (session.StoreKey) and the home database's workspace registry (kv.DBKey) the
// tree provides then; without a database the sessions are listed ungrouped
// and no workspace is listed.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	t := &tree{ctx: ctx}
	_, err = reg.RegisterSet(ctx, Declare(t.sessions, t.workspaces, Configured(cfg), time.Now))
	return err
}, cordis.WithInject(htools.Key.Name()))

// tree reads the services of the component's tree on each call; the workspace
// registry is opened once per database.
type tree struct {
	ctx *cordis.Context

	mu  sync.Mutex
	db  kv.DB
	reg *workspace.Registry
}

func (t *tree) sessions(ctx context.Context, c query.Caller, o query.ListOptions) (query.Page, error) {
	st, ok := session.StoreKey.Lookup(t.ctx)
	if !ok || st == nil {
		return query.Page{}, ErrNoStore
	}
	reg, err := t.registry(ctx)
	if err != nil {
		return query.Page{}, err
	}
	var opts []query.Option
	if reg != nil {
		opts = append(opts, query.WithWorkspaces(reg))
	}
	return Over(query.New(st, opts...))(ctx, c, o)
}

func (t *tree) workspaces(ctx context.Context) ([]workspace.Workspace, error) {
	reg, err := t.registry(ctx)
	if err != nil || reg == nil {
		return nil, err
	}
	return reg.List(ctx)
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
