package workspaces

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

// Name is the component's catalogue name.
const Name = "host.routes.workspaces"

// Config configures the component.
type Config struct {
	// DocumentsDirectory is the folder workspace.default registers on first use;
	// empty is the user's Documents folder, else the user's home.
	DocumentsDirectory string `json:"documentsDirectory,omitempty"`
}

// Component is host.routes.workspaces: it registers Routes on the host.web table
// (web.Key) as its effect, so unloading it removes them. The registry, the agents
// the archiver stops, the session store whose foreign leases it reports and the
// directory browser are the ones the tree provides when a request runs.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	t := &tree{ctx: ctx}
	_, err = routes.Handle(ctx, Routes(Deps{
		Workspaces:   t.registry,
		Archiver:     t.archiver,
		Browser:      func() (dirbrowse.Browser, bool) { return dirbrowse.Key.Lookup(ctx) },
		Documents:    func(context.Context) (string, error) { return documents(cfg.DocumentsDirectory) },
		Interactions: func() (human.Registry, bool) { return human.Key.Lookup(ctx) },
		Grants:       t.grants,
		Log:          ctx.Logger().Errorf,
		Menus:        func() (*menu.Registry, bool) { return menu.RegistryKey.Lookup(ctx) },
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
	// A committed change re-renders the shell's workspace list (C64).
	reg, err := workspace.Open(ctx, db, workspace.WithChanged(func(c workspace.Change) { workspace.Changed.Notify(t.ctx, c) }))
	if err != nil {
		return nil, err
	}
	t.db, t.reg = db, reg
	return reg, nil
}

// archiver is an archiver over the registry's marks asking the live agents and,
// when the store names its instance, the leases other processes hold.
func (t *tree) archiver(ctx context.Context) (*workspace.Archiver, error) {
	reg, err := t.registry(ctx)
	if err != nil || reg == nil {
		return nil, err
	}
	var providers []workspace.ActivityProvider
	if agents, ok := agent.Agents.Lookup(t.ctx); ok && agents != nil {
		providers = append(providers, workspace.AgentProvider(agents))
	}
	if st, ok := session.StoreKey.Lookup(t.ctx); ok && st != nil {
		if self, ok := st.(interface{ Instance() string }); ok {
			providers = append(providers, workspace.LeaseProvider(st, self.Instance()))
		}
	}
	a := workspace.NewArchiver(reg, providers...)
	a.OnArchived(func(id session.ID) { workspace.Archived.Notify(t.ctx, id) })
	a.OnUnarchived(func(ctx context.Context, id session.ID) error {
		return workspace.Unarchived.Emit(t.ctx, workspace.UnarchivedArgs{Context: ctx, Session: id})
	})
	return a, nil
}

// grants is the approval service's grant table with the live agents and
// sessions; none while either service is missing.
func (t *tree) grants() (GrantDeps, bool) {
	svc, ok := approval.Key.Lookup(t.ctx)
	if !ok || svc == nil || svc.Grants() == nil {
		return GrantDeps{}, false
	}
	agents, ok := agent.Agents.Lookup(t.ctx)
	if !ok || agents == nil {
		return GrantDeps{}, false
	}
	g := GrantDeps{Table: svc.Grants(), Agents: agents}
	if sessions, ok := session.Key.Lookup(t.ctx); ok && sessions != nil {
		g.Sessions = sessions
	}
	return g, true
}

// documents is dir, or the user's Documents folder when it exists, else the
// user's home.
func documents(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(filepath.Join(home, "Documents")); err == nil && fi.IsDir() {
		return filepath.Join(home, "Documents"), nil
	}
	return home, nil
}
