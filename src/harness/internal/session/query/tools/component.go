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
// visibility (DH-D-VIEW-7). Its fields only widen what the scope of the
// initiating agent allows.
type Config struct {
	// Hidden lets the tools list pending and archived sessions too, within the
	// caller's scope.
	Hidden bool `json:"hidden,omitempty"`
	// AllWorkspaces lifts the scope to the whole home (query.Viewer, or
	// query.Operator with Hidden); by default an agent sees its own workspace.
	AllWorkspaces bool `json:"all_workspaces,omitempty"`
}

// ScopeOf reports the workspace a session is attached to ("" and false when
// none); (*workspace.Registry).WorkspaceOf is one.
type ScopeOf func(ctx context.Context, id session.ID) (string, bool, error)

// CreatorOf reports a session's direct creator ("" for a top-level session).
type CreatorOf func(ctx context.Context, id string) (string, error)

// Scoped is the policy of cfg: a call attributed to no agent sees nothing; a
// call attributed to an agent sees the sessions of the workspace its session,
// or the nearest session that created it, is attached to, and nothing of any
// other workspace (DH-T-VIEW-14). An agent whose session no workspace holds
// sees only the ungrouped sessions, and one with more than query.MaxCreators
// creators, whose workspace is unknown, sees nothing. cfg.AllWorkspaces widens
// this to the whole home. Without workspace metadata (scope nil) an agent's call
// fails with ErrNoWorkspaces rather than seeing every session as ungrouped.
func Scoped(cfg Config, scope ScopeOf, creator CreatorOf) Policy {
	return func(ctx context.Context, run htools.Run) (query.Caller, error) {
		id := string(run.Agent.Session)
		switch {
		case id == "":
			return query.Caller{}, nil
		case scope == nil:
			return query.Caller{}, ErrNoWorkspaces
		case cfg.AllWorkspaces && cfg.Hidden:
			return query.Operator(), nil
		case cfg.AllWorkspaces:
			return query.Viewer(), nil
		}
		ungrouped := query.Caller{Ungrouped: true, Hidden: cfg.Hidden}
		for range query.MaxCreators + 1 {
			ws, ok, err := scope(ctx, session.ID(id))
			if err != nil {
				return query.Caller{}, err
			}
			if ok {
				return query.Caller{Projects: []string{ws}, Hidden: cfg.Hidden}, nil
			}
			if creator == nil {
				return ungrouped, nil
			}
			if id, err = creator(ctx, id); err != nil {
				return query.Caller{}, err
			}
			if id == "" {
				return ungrouped, nil
			}
		}
		return query.Caller{}, nil
	}
}

// ErrNoStore is a call made while the tree provides no session store.
var ErrNoStore = errors.New("session.tools: no session store is mounted")

// ErrNoWorkspaces is a call made while no workspace metadata can be read: the
// tools refuse it, since the caller's scope and the archive flags are unknown.
var ErrNoWorkspaces = errors.New("session.tools: no workspace registry: the session store is no database and storage.db is not mounted")

// Component is session.tools: it registers list_session and list_workspace on
// the tool registry (tools.Key) as its effects, so unloading it removes them.
// It is a separate component from the query so that a preset without the
// tools pays no prompt tokens. Each call reads the session store
// (session.StoreKey) and the workspace registry of the store's own database
// (the SQLite store is one), else of the home database (kv.DBKey), the tree
// provides then; with neither, every call fails with ErrNoWorkspaces.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	t := NewTree(ctx)
	_, err = reg.RegisterSet(ctx, Declare(t.sessions, t.workspaces, t.Policy(cfg), time.Now))
	return err
}, cordis.WithInject(htools.Key.Name()))

// Tree reads the session store and the workspace registry of a component's tree
// on each call; the registry is opened once per database. A component whose
// tools read sessions as the calling agent takes its query and its visibility
// from here.
type Tree struct {
	ctx *cordis.Context

	mu  sync.Mutex
	db  kv.DB
	reg *workspace.Registry
}

// NewTree is a Tree over ctx's services.
func NewTree(ctx *cordis.Context) *Tree { return &Tree{ctx: ctx} }

// Query is the session query reading as c, a subagent's session counted to the
// workspace of its creator as Scoped counts a calling one. It fails with
// ErrNoStore without a session store, and with ErrNoWorkspaces without workspace
// metadata.
func (t *Tree) Query(ctx context.Context, c query.Caller) (*query.Service, error) {
	st, ok := session.StoreKey.Lookup(t.ctx)
	if !ok || st == nil {
		return nil, ErrNoStore
	}
	reg, err := t.registry(ctx)
	if err != nil {
		return nil, err
	}
	return query.New(st, query.WithWorkspaces(reg), query.WithCreators(), query.WithCaller(c)), nil
}

func (t *Tree) sessions(ctx context.Context, c query.Caller, o query.ListOptions) (query.Page, error) {
	q, err := t.Query(ctx, c)
	if err != nil {
		return query.Page{}, err
	}
	return Over(q)(ctx, c, o)
}

// Policy is Scoped over the tree's workspace registry and session store,
// looked up on each call.
func (t *Tree) Policy(cfg Config) Policy {
	scoped := func(ctx context.Context, run htools.Run) (Policy, error) {
		var scope ScopeOf
		switch reg, err := t.registry(ctx); {
		case errors.Is(err, ErrNoWorkspaces):
		case err != nil:
			return nil, err
		default:
			scope = reg.WorkspaceOf
		}
		var creator CreatorOf
		if st, ok := session.StoreKey.Lookup(t.ctx); ok && st != nil {
			creator = func(ctx context.Context, id string) (string, error) {
				sum, err := st.Stat(ctx, id)
				if err != nil {
					return "", err
				}
				return sum.Header.Creator, nil
			}
		}
		return Scoped(cfg, scope, creator), nil
	}
	return func(ctx context.Context, run htools.Run) (query.Caller, error) {
		p, err := scoped(ctx, run)
		if err != nil {
			return query.Caller{}, err
		}
		return p(ctx, run)
	}
}

func (t *Tree) workspaces(ctx context.Context) ([]workspace.Workspace, error) {
	reg, err := t.registry(ctx)
	if err != nil {
		return nil, err
	}
	return reg.List(ctx)
}

// registry is the workspace registry of the database holding the sessions:
// the session store's own when it is one, else storage.db's; ErrNoWorkspaces
// when neither is mounted.
func (t *Tree) registry(ctx context.Context) (*workspace.Registry, error) {
	var db kv.DB
	if st, ok := session.StoreKey.Lookup(t.ctx); ok && st != nil {
		db, _ = st.(kv.DB)
	}
	if db == nil {
		if d, ok := kv.DBKey.Lookup(t.ctx); ok && d != nil {
			db = d
		}
	}
	if db == nil {
		return nil, ErrNoWorkspaces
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
