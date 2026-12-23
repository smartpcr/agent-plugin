package openpath

import (
	"context"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// Name is the component's catalogue name.
const Name = "host.openpath"

// Key is the service.
var Key = cordis.NewServiceKey[Service]("host.openpath")

// Component is host.openpath: the opener of this machine, over the listener's
// mode and the workspaces registered in the home database. The applications are
// looked for at once in the background, so the first page does not wait.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	l, err := listen.Key.Get(ctx)
	if err != nil {
		return err
	}
	t := &tree{ctx: ctx}
	s := New(Options{Config: cfg, Workspaces: t.workspaces, Lifetime: ctx.Lifetime(), Log: ctx.Logger().Errorf,
		Local: func() bool { return l.Mode() == listen.Local }})
	if s.Eligible() {
		ended, stop := context.WithCancel(ctx.Lifetime())
		stop()
		_, _ = s.Apps(ended)
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(listen.Key.Name()))

// tree opens the workspace registry once per database.
type tree struct {
	ctx *cordis.Context

	mu  sync.Mutex
	db  kv.DB
	reg *workspace.Registry
}

func (t *tree) workspaces(ctx context.Context) ([]workspace.Workspace, error) {
	db, ok := kv.DBKey.Lookup(t.ctx)
	if !ok || db == nil {
		return nil, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reg == nil || t.db != db {
		reg, err := workspace.Open(ctx, db)
		if err != nil {
			return nil, err
		}
		t.db, t.reg = db, reg
	}
	return t.reg.List(ctx)
}
