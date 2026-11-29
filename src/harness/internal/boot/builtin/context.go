package builtin

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/instructions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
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
// Ensure then finds it. session.core is not given the registry as its Folder
// yet, so a read rebuilds the fold from the log and no checkpoint is stored.
var sessionViews = cordis.Define(ViewsName, func(ctx *cordis.Context, _ cordis.None) error {
	reg := views.New()
	if _, err := views.RegisterBuiltins(reg); err != nil {
		return err
	}
	if _, err := views.Ensure(reg, instructions.FoldView()); err != nil {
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
// are read only once the fenced plane is up. No watch is set: a file edited
// outside the agent's own tools is seen by the next process, or at the next
// touch of the directory.
var contextInstructions = cordis.Define(InstructionsName, func(ctx *cordis.Context, cfg instructions.Config) error {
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
	_, err = instructions.Start(ctx, instructions.ServiceOptions{FS: seam, Workdir: wd, Pipeline: pipe, Views: reg, Config: cfg})
	return err
}, cordis.WithInject(fs.Key.Name(), ops.Key.Name(), workdir.Key.Name(), views.Key.Name(), tools.Key.Name(), agent.Agents.Name(), scope.TableKey.Name()))

// Context is the context family's items: the instruction files, a preset child
// of the standard preset (core.yml, presets/standard.yml).
func Context() []catalog.Item {
	return []catalog.Item{
		{Name: InstructionsName, Component: contextInstructions, Config: reflect.TypeFor[instructions.Config]()},
	}
}
