package builtin

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/basic"
	compactcmd "github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/imageoffload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/recall"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/fileref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/instructions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/sessionref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/tmux"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	officetools "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/homedir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
)

// ViewsName is the catalogue name of the process's fold registry (DH-D-VIEW-1,
// DH-D-VIEW-3, K14 of DSH-M2-GAPS).
const ViewsName = "session.views"

// sessionViews is session.views: one views.Registry with the built-in views
// registered, provided under views.Key. Each fold owner (session.workdir,
// session.title, ...) registers its own fold in it at mount. The registry seals
// at its first fold, which a session's attach can reach before a preset child
// mounts, so instructions.visible is registered here; context.instructions'
// Ensure then finds it. The delegation ledger fold is registered here for the
// same reason; subagent.manager's Ensure finds it. So is the teamBoard fold, so
// team.board's Ensure finds it when the board is mounted again, so is
// compaction.state for compact.basic, workflow.runs for workflow.engine,
// and office.active for the office.tools preset child. session.core is not given the registry as its Folder
// yet, so a read rebuilds the fold from the log and no checkpoint is stored.
var sessionViews = cordis.Define(ViewsName, func(ctx *cordis.Context, _ cordis.None) error {
	reg := views.New()
	if _, err := views.RegisterBuiltins(reg); err != nil {
		return err
	}
	if _, err := views.Ensure(reg, instructions.FoldView()); err != nil {
		return err
	}
	if _, err := views.Ensure(reg, subagent.LedgerView()); err != nil {
		return err
	}
	if _, err := views.Ensure(reg, team.BoardView()); err != nil {
		return err
	}
	if _, err := views.Ensure(reg, compact.StateView()); err != nil {
		return err
	}
	if _, err := views.Ensure(reg, workflow.RunsView()); err != nil {
		return err
	}
	if _, err := views.Ensure(reg, officetools.ActiveFold()); err != nil {
		return err
	}
	_, err := views.Key.Provide(ctx, reg)
	return err
})

// InstructionsName is the catalogue name of the instruction files component
// (DH-D-CONTEXT-2, K13 of DSH-M2-GAPS).
const InstructionsName = "context.instructions"

// contextInstructions is context.instructions: mounted as a child of an agent
// preset, it builds the request pipeline of the preset revision's scope and
// starts instructions.Service on it, so each step of the revision's agents
// carries the AGENTS.md chain of the session's working directory. Its config
// is instructions.Config; zero fields are instructions.Default's. The seam is
// the provider under fs.Key (a bounded opener); fs.ops is injected so the files
// are read only once the fenced plane is up. Every candidate path is watched
// through util.watch, owned by this fiber, so a file edited outside the agent
// is seen at the next request of the live session. The user-global chain
// defaults to the launch's home and ~/.agents (userHomes).
var contextInstructions = cordis.Define(InstructionsName, func(ctx *cordis.Context, cfg instructions.Config) error {
	w, err := watch.Key.Get(ctx)
	if err != nil {
		return err
	}
	var launch string
	if l, ok := home.Key.Lookup(ctx); ok {
		launch = l.Root()
	}
	if cfg, err = userHomes(cfg, launch, homedir.ExpandTilde); err != nil {
		return err
	}
	seam, err := fs.Key.Get(ctx)
	if err != nil {
		return err
	}
	wd, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	tab, err := scope.TableKey.Get(ctx)
	if err != nil {
		return err
	}
	agents, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	pipe, _, err := request.New(ctx, request.Options{Table: tab, Sessions: request.Live(agents), Scopes: request.LiveScopes(agents)})
	if err != nil {
		return err
	}
	if _, err := request.Key.Provide(ctx, pipe); err != nil {
		return err
	}
	_, err = instructions.Start(ctx, instructions.ServiceOptions{FS: seam, Workdir: wd, Pipeline: pipe, Views: reg, Config: cfg, Watch: ownedEngine{ctx, w}})
	return err
}, cordis.WithInject(watch.Key.Name(), fs.Key.Name(), ops.Key.Name(), workdir.Key.Name(), views.Key.Name(), tools.Key.Name(), agent.Agents.Name(), scope.TableKey.Name()))

// CompactName is the catalogue name of the basic compaction engine
// (DH-D-CONTEXT-5, C103).
const CompactName = "compact.basic"

// CompactConfig is compact.basic's config: compact.Config, decoded over
// compact.Default, so an omitted field keeps its default and an explicit zero
// ("auto": false, "pruneChars": 0) is kept as written.
type CompactConfig struct {
	compact.Config
}

func defaultCompactConfig() CompactConfig { return CompactConfig{compact.Default()} }

// Validate validates the config.
func (c CompactConfig) Validate() error { return c.Config.Validate() }

// compactBasic is compact.basic: mounted beside context.instructions in an
// agent preset, it installs basic.Engine as the compaction check of the
// revision's request pipeline (request.Key). The window of a step's route is
// the llm catalogue entry's; a route the catalogue does not list is never
// compacted. The entry's image budget is offloaded to before each dispatch,
// and an attempt the provider refuses for its images is repaired once on
// agent.AttemptFailed (basic.Engine.Repair).
// The backoff is the compaction.state fold of session.views. The summariser is
// the llm runtime. Where the host has a command registry (human.command), /compact
// is registered in the revision's scope. Its config is CompactConfig.
var compactBasic = cordis.Define(CompactName, func(ctx *cordis.Context, c CompactConfig) error {
	cfg := c.Config
	pipe, err := request.Key.Get(ctx)
	if err != nil {
		return err
	}
	rt, err := llm.RuntimeKey.Get(ctx)
	if err != nil {
		return err
	}
	agents, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	eng, err := basic.New(basic.Options{
		Config:   cfg,
		Sessions: liveSessions(agents),
		Window:   catalogueWindow(ctx, rt.Defaults),
		Images:   catalogueImages(ctx),
		Model:    basic.RuntimeModel(rt),
		Efforts:  rt.Efforts,
		Views:    reg,
	})
	if err != nil {
		return err
	}
	if _, err := pipe.UseCompactor(ctx, eng); err != nil {
		return err
	}
	if _, err := agent.AttemptFailed.On(ctx, eng.Repair); err != nil {
		return err
	}
	cmds, ok := command.Key.Lookup(ctx)
	if !ok || cmds == nil {
		return nil
	}
	cmd, err := compactcmd.New(compactcmd.Options{Engine: eng, Resolve: agents.Resolve})
	if err != nil {
		return err
	}
	_, err = cmds.Register(ctx, cmd)
	return err
}, cordis.WithDefaults(defaultCompactConfig), cordis.WithInject(request.Key.Name(), llm.RuntimeKey.Name(), agent.Agents.Name(), views.Key.Name()))

// RecallName is the catalogue name of the compaction recall tools
// (DH-D-CONTEXT-10, C164).
const RecallName = "compact.recall"

// compactRecall is compact.recall: a preset child beside compact.basic that
// registers history_read and history_search in the revision's scope. Each
// call reads the calling agent's live session only (recall.Sessions), so the
// tools never open another session. Its config is recall.Config.
var compactRecall = cordis.Define(RecallName, func(ctx *cordis.Context, cfg recall.Config) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	agents, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	live := liveSessions(agents)
	rc, err := recall.New(func(_ context.Context, caller agent.Ref) (recall.Log, error) { return live(caller) }, cfg)
	if err != nil {
		return err
	}
	for _, d := range rc.Declarations() {
		if _, err := svc.Register(ctx, d); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithDefaults(recall.Default), cordis.WithInject(tools.Key.Name(), agent.Agents.Name()))

// liveSessions is the live session of an agent in the registry.
func liveSessions(reg agent.Registry) func(agent.Ref) (session.Session, error) {
	return func(r agent.Ref) (session.Session, error) {
		a, err := reg.Resolve(r)
		if err != nil {
			return nil, err
		}
		s, ok := a.Session().(session.Session)
		if !ok {
			return nil, fmt.Errorf("%s: the session of %s is not live", CompactName, r)
		}
		return s, nil
	}
}

// catalogueWindow is the context window of a selection from the llm catalogue
// in force at ctx, 0 (never compacted) when no catalogue lists it, and the
// output the request reserves: the selection's max_output_tokens, else the
// one its route fills in (defaults), as the runtime will send it.
func catalogueWindow(ctx *cordis.Context, defaults func(vocab.RouteID) vocab.Controls) func(agent.ModelSelection) (int, int, error) {
	return func(sel agent.ModelSelection) (int, int, error) {
		cat, ok := llm.CatalogueKey.Lookup(ctx)
		if !ok || cat == nil {
			return 0, 0, nil
		}
		w := selectedWindow(cat, sel)
		if w == 0 {
			return 0, 0, nil
		}
		out := sel.Controls.MaxOutputTokens
		if out == 0 && defaults != nil {
			out = defaults(sel.Route).MaxOutputTokens
		}
		return w, out, nil
	}
}

// catalogueImages is the image budget of a selection's catalogue entry; not
// declared when no catalogue lists it.
func catalogueImages(ctx *cordis.Context) func(agent.ModelSelection) (int, bool) {
	return func(sel agent.ModelSelection) (int, bool) {
		cat, ok := llm.CatalogueKey.Lookup(ctx)
		if !ok || cat == nil {
			return 0, false
		}
		e, ok := selectedEntry(cat, sel)
		if !ok {
			return 0, false
		}
		return imageoffload.Keep(e), true
	}
}

// selectedWindow is the window of the catalogue entry sel names. A selection
// carries the entry's runtime route and model name (agent.CatalogueDefaults),
// not its id, so the entry is the one serving that model on that route; a
// selection whose route is itself an entry id (a model picked by id with no
// model name) is that entry. 0 when no entry matches.
func selectedWindow(cat *llm.Catalogue, sel agent.ModelSelection) int {
	e, _ := selectedEntry(cat, sel)
	return e.ContextWindow
}

// selectedEntry is the catalogue entry sel names, as selectedWindow matches it.
func selectedEntry(cat *llm.Catalogue, sel agent.ModelSelection) (llm.Entry, bool) {
	for _, e := range cat.Entries() {
		if e.Route == sel.Route && e.Model == sel.Model {
			return e, true
		}
	}
	if sel.Model == "" {
		if e, err := cat.Lookup(sel.Route); err == nil {
			return e, true
		}
	}
	return llm.Entry{}, false
}

// ClockName is the catalogue name of the clock contributor (DH-D-CONTEXT-3,
// C101).
const ClockName = "context.clock"

// ClockConfig is context.clock's config: clock.Config, decoded over
// clock.Default, so an omitted field keeps its default.
type ClockConfig struct {
	clock.Config
}

func defaultClockConfig() ClockConfig { return ClockConfig{clock.Default()} }

// Validate validates the config.
func (c ClockConfig) Validate() error { return c.Config.Validate() }

// contextClock is context.clock: it registers clock.Contributor on the
// revision's request pipeline, so each step carries the time and the user's
// zone. The clock is the one under clock.NowKey, else time.Now. The terminal
// location is context.tmux, a separate contributor that is off by default. Its
// config is ClockConfig.
var contextClock = cordis.Define(ClockName, func(ctx *cordis.Context, c ClockConfig) error {
	cfg := c.Config
	pipe, err := request.Key.Get(ctx)
	if err != nil {
		return err
	}
	now, ok := clock.NowKey.Lookup(ctx)
	if !ok || now == nil {
		now = time.Now
	}
	_, err = pipe.Register(ctx, clock.Contributor{Config: cfg, Now: now})
	return err
}, cordis.WithDefaults(defaultClockConfig), cordis.WithInject(request.Key.Name()))

// TmuxName is the catalogue name of the terminal-location contributor
// (DH-D-CONTEXT-11, C165).
const TmuxName = "context.tmux"

// contextTmux is context.tmux: it registers tmux.Contributor on the revision's
// request pipeline, probing through the bash executor under the session's
// sandbox policy, for the pane the host's own environment and terminal name.
// No shipped layer mounts it (off by default, impl.md sec. 9.1).
var contextTmux = cordis.Define(TmuxName, func(ctx *cordis.Context, cfg tmux.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	pipe, err := request.Key.Get(ctx)
	if err != nil {
		return err
	}
	shells, err := shellexec.Key.Get(ctx)
	if err != nil {
		return err
	}
	resolver, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	_, err = pipe.Register(ctx, tmux.Contributor{Config: cfg, Host: tmux.HostFromEnv(os.Getenv), Probe: tmux.ShellProbe{Shells: shells, Resolver: resolver}})
	return err
}, cordis.WithInject(request.Key.Name(), shellexec.Key.Name(), sandbox.ResolverKey.Name()))

// userHomes fills the user-global chain's homes the config leaves empty
// (context-compaction-skill.md sec. 6.2): HarnessHome is the launch's home
// (launch; "" when no home.Key is mounted, which leaves that file unread), and
// AgentsHome is ~/.agents through expand. A set value is kept as given and
// expand is not called. When the user's home is unknown the mount fails with
// homedir.ReasonNoUserHome naming the fix, rather than leaving the chain
// silently short.
func userHomes(cfg instructions.Config, launch string, expand func(string) (string, error)) (instructions.Config, error) {
	if cfg.HarnessHome == "" {
		cfg.HarnessHome = launch
	}
	if cfg.AgentsHome == "" {
		p, err := expand("~/.agents")
		if err != nil {
			return cfg, herr.Wrap(homedir.ReasonNoUserHome, err, InstructionsName+": the user's home directory is unknown, so ~/.agents cannot be read; set agentsHome in its config")
		}
		cfg.AgentsHome = p
	}
	return cfg, nil
}

// ownedEngine is a fiber-owned watch.Watcher as the watch.Engine a reconciler
// takes: each watch is an effect of owner, so it closes when the component
// unloads even if a reconciler is never closed.
type ownedEngine struct {
	owner *cordis.Context
	w     watch.Watcher
}

func (e ownedEngine) Watch(_ context.Context, t watch.Target, changed func(error)) (watch.Watch, error) {
	return e.w.Watch(e.owner, t, changed)
}

// Context is the context family's items: the instruction files, a preset child
// of the standard preset (core.yml, presets/standard.yml), which also provides
// the request pipeline; and the clock, a preset child that uses that pipeline.
func Context() []catalog.Item {
	return []catalog.Item{
		{Name: InstructionsName, Component: contextInstructions, Config: reflect.TypeFor[instructions.Config](), Provides: []string{request.Key.Name()}},
		{Name: ClockName, Component: contextClock, Config: reflect.TypeFor[ClockConfig]()},
		{Name: TmuxName, Component: contextTmux, Config: reflect.TypeFor[tmux.Config]()},
		{Name: SessionRefName, Component: contextSessionRef, Config: reflect.TypeFor[sessionref.Config]()},
		{Name: FileRefName, Component: contextFileRef, Config: reflect.TypeFor[fileref.Config](), Provides: []string{fileref.Key.Name()}},
	}
}

// SessionRefName is the catalogue name of the session mention contributor
// (DH-D-CONTEXT-4, C102).
const SessionRefName = "context.sessionref"

// contextSessionRef is context.sessionref: it registers sessionref.Contributor
// on the revision's request pipeline over the host's session store, so a
// `dsh-session:<id>` mention brings that session's snapshot. A capture reads
// the store through session/query as the citing principal may see it
// (sessionref.LocalOwner: the local owner sees what the session list shows;
// every other principal is refused), with the workspace registry of the
// store's database or the home database deciding hidden sessions. With neither
// a mention fails closed.
var contextSessionRef = cordis.Define(SessionRefName, func(ctx *cordis.Context, cfg sessionref.Config) error {
	pipe, err := request.Key.Get(ctx)
	if err != nil {
		return err
	}
	src := sessionref.QuerySource{Query: storeQuery(ctx), Callers: sessionref.LocalOwner}
	_, err = pipe.Register(ctx, sessionref.Contributor{Config: cfg, Source: src})
	return err
}, cordis.WithDefaults(sessionref.Default), cordis.WithInject(request.Key.Name()))

// FileRefName is the catalogue name of the local file-reference service
// (DH-D-CONTEXT-4, C102, DH-ADR-CONTEXT-9).
const FileRefName = "context.fileref"

// contextFileRef is context.fileref: the one local file-reference component
// over the filesystem seam under fs.Key. It provides fileref.Key, whose List
// ranks the mention candidates of a directory (host.routes.files answers them
// for a session's working directory as it is now), and keeps every index
// current from fs.Observed for as long as it is mounted. No bundle mounts it
// until the completion stage (optional.yml); a layer that opts in inserts it
// as a top-level entry beside host.routes.files, since a preset child would
// isolate fileref.Key at the preset revision, out of the route's reach.
var contextFileRef = cordis.Define(FileRefName, func(ctx *cordis.Context, cfg fileref.Config) error {
	seam, err := fs.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := fileref.NewService(seam, cfg)
	if err != nil {
		return err
	}
	if err := svc.Mount(ctx); err != nil {
		return err
	}
	_, err = fileref.Key.Provide(ctx, svc)
	return err
}, cordis.WithDefaults(fileref.Default), cordis.WithInject(fs.Key.Name()))

// storeQuery is the session query service over the store and workspace
// registry in force at ctx, opened on each call.
func storeQuery(ctx *cordis.Context) func(context.Context) (*query.Service, error) {
	return func(c context.Context) (*query.Service, error) {
		st, ok := session.StoreKey.Lookup(ctx)
		if !ok || st == nil {
			return nil, fmt.Errorf("%s: no session store is mounted", SessionRefName)
		}
		db, _ := st.(kv.DB)
		if db == nil {
			if d, ok := kv.DBKey.Lookup(ctx); ok {
				db = d
			}
		}
		if db == nil {
			return nil, fmt.Errorf("%s: no workspace registry: hidden sessions cannot be told", SessionRefName)
		}
		reg, err := workspace.Open(c, db)
		if err != nil {
			return nil, err
		}
		return query.New(st, query.WithWorkspaces(reg)), nil
	}
}

// Compact is the compaction family's items: the basic engine, a preset child
// beside context.instructions, and the recall tools over what it replaced.
func Compact() []catalog.Item {
	return []catalog.Item{
		{Name: CompactName, Component: compactBasic, Config: reflect.TypeFor[CompactConfig]()},
		{Name: RecallName, Component: compactRecall, Config: reflect.TypeFor[recall.Config]()},
	}
}
