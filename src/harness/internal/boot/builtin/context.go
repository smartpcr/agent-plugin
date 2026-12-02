package builtin

import (
	"context"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/instructions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/homedir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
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
// same reason, and so are the teamBoard and workflow.runs folds; subagent.manager's, team.board's and workflow.engine's Ensure find them. session.core is not given the registry as its Folder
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
	if _, err := views.Ensure(reg, workflow.RunsView()); err != nil {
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
	_, err = instructions.Start(ctx, instructions.ServiceOptions{FS: seam, Workdir: wd, Pipeline: pipe, Views: reg, Config: cfg, Watch: ownedEngine{ctx, w}})
	return err
}, cordis.WithInject(watch.Key.Name(), fs.Key.Name(), ops.Key.Name(), workdir.Key.Name(), views.Key.Name(), tools.Key.Name(), agent.Agents.Name(), scope.TableKey.Name()))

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
// of the standard preset (core.yml, presets/standard.yml).
func Context() []catalog.Item {
	return []catalog.Item{
		{Name: InstructionsName, Component: contextInstructions, Config: reflect.TypeFor[instructions.Config]()},
	}
}
