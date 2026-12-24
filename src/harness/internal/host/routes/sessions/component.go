package sessions

import (
	"context"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/setup"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// Name is the component's catalogue name.
const Name = "host.routes.sessions"

// Config configures the component; it has no fields yet.
type Config struct{}

// QueueKey and FilesKey are where the component finds the queue and the
// file-completion backends. No component provides them yet (operator answer
// deferred-route-backends: 503 until a later stage adds the backends).
var (
	QueueKey = cordis.NewServiceKey[Queue]("host.routes.sessions.queue")
	FilesKey = cordis.NewServiceKey[FileSource]("host.routes.sessions.files")
	// DraftsKey is where the component finds the composer's drafts (ui.composer
	// provides it); without it a prompt and an upload touch no draft.
	DraftsKey = cordis.NewServiceKey[Drafts]("host.routes.sessions.drafts")
)

// Component is host.routes.sessions: it registers Routes on the host.web table
// (web.Key) as its effect, so unloading it removes them, and installs their
// Activator, so a MayResume route resumes a stored session. The conversation
// commands, the session store and its query, the title service, the agents
// and the workspace registry are the ones the tree provides when a request
// runs. The queue and file-completion backends are looked up at QueueKey and
// FilesKey, which a later stage provides; until then session.queue,
// session.unqueue and completions/file answer 503. upload and attachment use
// the attachment store at attachments.Key (StoreAttachments), with the upload
// record (Owners) in the home database, and answer 503 while either is missing.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ Config) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	t := &tree{ctx: ctx}
	d := Deps{
		Commands:   func() (conversation.Commands, bool) { return conversation.Key.Lookup(ctx) },
		Query:      t.query,
		Store:      func() (store.Store, bool) { return session.StoreKey.Lookup(ctx) },
		Titles:     func() (*title.Service, bool) { return title.Key.Lookup(ctx) },
		Agents:     func() (agent.Registry, bool) { return agent.Agents.Lookup(ctx) },
		Sessions:   func() (session.Service, bool) { return session.Key.Lookup(ctx) },
		Workspaces: t.workspaces,
		Files:      func() (FileSource, bool) { return FilesKey.Lookup(ctx) },
		Skills:     treeSkills(ctx),
		Complete:   func() (*complete.Registry, bool) { return complete.Key.Lookup(ctx) },
		Queue:      func() (Queue, bool) { return QueueKey.Lookup(ctx) },
		Transcript: func() (*transcript.Service, bool) { return transcript.Key.Lookup(ctx) },
		Drafts:     func() (Drafts, bool) { return DraftsKey.Lookup(ctx) },
		Menus:      func() (*menu.Registry, bool) { return menu.RegistryKey.Lookup(ctx) },
		Runtime:    func() (*llm.Runtime, bool) { return llm.RuntimeKey.Lookup(ctx) },
		Setup:      func() (setup.Readiness, bool) { return setup.Key.Lookup(ctx) },
		Attachments: func() (Attachments, bool) {
			s, ok := attachments.Key.Lookup(ctx)
			if !ok || s == nil {
				return nil, false
			}
			// Without the upload record no ref could be scoped to its session.
			o, err := t.owners(context.Background())
			if err != nil || o == nil {
				if err != nil {
					ctx.Logger().Errorf("routes/sessions: open the upload record: %v", err)
				}
				return nil, false
			}
			return StoreAttachments(s, o), true
		},
		Deleted: func(id session.ID) { session.Deleted.Notify(ctx, id) },
		Log:     ctx.Logger().Errorf,
	}
	if _, err := routes.Handle(ctx, Routes(d)...); err != nil {
		return err
	}
	_, err = ctx.Effect("session activator", func() (cordis.Disposer, error) {
		routes.SetActivator(Activator(d))
		return func() error { routes.SetActivator(nil); return nil }, nil
	})
	return err
}, cordis.WithInject(web.Key.Name()))

// treeSkills is the skill catalogue of ctx's tree as a SkillSource.
func treeSkills(ctx *cordis.Context) func() (SkillSource, bool) {
	return func() (SkillSource, bool) {
		if _, ok := skill.Key.Lookup(ctx); !ok {
			return nil, false
		}
		return CatalogueSkills(func() (session.Service, bool) { return session.Key.Lookup(ctx) },
			func() (skill.Registry, bool) { return skill.Key.Lookup(ctx) }), true
	}
}

// TreeSources are CompletionSources over the services of ctx's tree, looked up
// when asked: the skill catalogue, the file source at FilesKey or else the
// session store's working directories (WorkspaceFiles), and the session query.
func TreeSources(ctx *cordis.Context) []complete.Source {
	t := &tree{ctx: ctx}
	st := func() (store.Store, bool) { return session.StoreKey.Lookup(ctx) }
	files := func() (FileSource, bool) {
		if f, ok := FilesKey.Lookup(ctx); ok && f != nil {
			return f, true
		}
		if _, ok := st(); !ok {
			return nil, false
		}
		return WorkspaceFiles(st), true
	}
	return CompletionSources(TreeCommands(ctx), treeSkills(ctx), files, t.query)
}

// TreeCommands lists the commands of ctx's tree's registry (command.Key) at
// the session's live agent's scope, or the global layer when none is live.
func TreeCommands(ctx *cordis.Context) CommandList {
	return func(sid session.ID) ([]command.Command, bool) {
		reg, ok := command.Key.Lookup(ctx)
		if !ok || reg == nil {
			return nil, false
		}
		k := scope.Key{}
		if agents, ok := agent.Agents.Lookup(ctx); ok && agents != nil {
			if a, ok := agents.Get(sid); ok {
				k = a.ScopeKey()
			}
		}
		return reg.List(k), true
	}
}

// tree reads the services of the component's tree on each request; the
// workspace registry is opened once per database.
type tree struct {
	ctx *cordis.Context

	mu  sync.Mutex
	db  kv.DB
	reg *workspace.Registry

	odb kv.DB
	own *Owners
}

// owners is the home database's upload record, when there is one.
func (t *tree) owners(ctx context.Context) (*Owners, error) {
	db, ok := kv.DBKey.Lookup(t.ctx)
	if !ok || db == nil {
		return nil, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.own != nil && t.odb == db {
		return t.own, nil
	}
	o, err := OpenOwners(ctx, db)
	if err != nil {
		return nil, err
	}
	t.odb, t.own = db, o
	return o, nil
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

// workspaces is the home database's workspace registry, when there is one.
func (t *tree) workspaces() (*workspace.Registry, bool) {
	reg, err := t.registry(context.Background())
	if err != nil {
		t.ctx.Logger().Errorf("routes/sessions: open the workspace registry: %v", err)
		return nil, false
	}
	return reg, reg != nil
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
