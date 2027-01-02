// Package builtin lists the components compiled into dsh (DH-ADR-BOOT-3): one set
// per package family, joined by Sets into the build catalogue. Adding a component to
// the binary is a line here and a visible change of the catalogue golden.
package builtin

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook"
	webhookgithub "github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook/github"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset/persona"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/logging"
	pluginstool "github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/headless"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/cliaccount"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/skillset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp"
	lspstdio "github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp/stdio"
	lsptool "github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	webconn "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseeksearch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	webtools "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	goalrounds "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/rounds"
	goaltools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	jobslocal "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	jobtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	scheduletools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/acp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/codex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/sdkchild"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	teamtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team/tools"
	workflowengine "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/engine"
	workflowtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	dirlocal "github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	inspecttool "github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	hostlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/openpath"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/creator"
	fileroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/files"
	jobroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/jobs"
	openinroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/openin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	termroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/terminals"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/report"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	qtool "github.com/smartpcr/agent-plugin/src/harness/internal/human/question/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	secretfile "github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/titlemodel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	browsertools "github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	computertools "github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/tools"
	officecore "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	officetools "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/program"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/logupload"
	qtools "github.com/smartpcr/agent-plugin/src/harness/internal/session/query/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/brand"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dirpick"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/docks"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/openin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/preview"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	uisettings "github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/setup"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/term"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/toolcard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/usage"
	workboard "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/board"
	workfiles "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/files"
	workjobs "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/jobs"
	workpreset "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/preset"
	workrun "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/run"
	worksched "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/schedules"
	worktraj "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory"
	trajvalues "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory/values"
	worktree "github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/tree"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
	pluginentry "github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/entry"
	pluginhost "github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/sdkserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/stdio"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/deliver/present"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/changes"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/observe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	sandboxlocal "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remoteexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/autoreview"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsercdp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsermcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/chatimport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/computermcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	forgebind "github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	forgecli "github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
	forgegithub "github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/github"
	forgegitlab "github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/gitlab"
	forgeui "github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
	xinspect "github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
	inspectprofile "github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/recall"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
	xstats "github.com/smartpcr/agent-plugin/src/harness/internal/x/stats"
	xworktree "github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
	worktreetools "github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree/tools"
)

// Boot is the boot family's items.
func Boot() []catalog.Item {
	return []catalog.Item{
		{Name: logging.Name, Component: logging.Component, Config: reflect.TypeFor[logging.Config]()},
		pluginstool.Item(),
	}
}

// Util is the util family's items.
func Util() []catalog.Item {
	return []catalog.Item{
		{Name: egress.Name, Component: egress.Component, Config: reflect.TypeFor[egress.Config](), Provides: []string{egress.Key.Name()}},
		{Name: "util.watch", Component: watch.Component, Config: reflect.TypeFor[watch.Options](), Provides: []string{watch.Key.Name()}},
	}
}

// Host is the host family's items: the sharing gate, and the host plane the web
// profile mounts (the listener, admission, assets, the route table, the runtime
// record, access, the stream hub, the conversation commands, the session routes, the workspace routes, the job routes, the settings and
// credential routes, the session file reader and its routes, the machine's applications and the "open in" route,
// the "Create your plugin" route, and the component inventory), and the
// optional OTLP log exporter (host.otlplog) and the typed reporting channels
// over it (host.report), which no profile loads and which have no default
// destination.
func Host() []catalog.Item {
	return []catalog.Item{
		{Name: sharing.Name, Component: sharing.Component, Config: reflect.TypeFor[sharing.Config](), Provides: []string{sharing.ConfiguredKey.Name()}},
		{Name: listen.Name, Component: listen.Component, Config: reflect.TypeFor[listen.Config](), Provides: []string{listen.Key.Name()}},
		{Name: auth.Name, Component: auth.Component, Config: reflect.TypeFor[auth.Config](), Provides: []string{auth.Key.Name()}},
		{Name: assets.Name, Component: assets.Component},
		{Name: web.Name, Component: web.Component, Config: reflect.TypeFor[web.Config](), Provides: []string{web.Key.Name()}},
		{Name: hostlaunch.Name, Component: hostlaunch.Component, Config: reflect.TypeFor[hostlaunch.Config](), Provides: []string{hostlaunch.Key.Name()}},
		{Name: access.Name, Component: access.Component, Provides: []string{access.Key.Name()}},
		{Name: stream.Name, Component: stream.Component, Provides: []string{stream.Key.Name()}},
		{Name: conversation.Name, Component: conversation.Component, Config: reflect.TypeFor[conversation.Config](), Provides: []string{conversation.Key.Name()}},
		{Name: sessions.Name, Component: sessions.Component, Config: reflect.TypeFor[sessions.Config]()},
		{Name: workspaces.Name, Component: workspaces.Component, Config: reflect.TypeFor[workspaces.Config]()},
		{Name: jobroutes.Name, Component: jobroutes.Component, Config: reflect.TypeFor[jobroutes.Config]()},
		{Name: settingroutes.Name, Component: settingroutes.Component},
		{Name: openpath.Name, Component: openpath.Component, Config: reflect.TypeFor[openpath.Config](), Provides: []string{openpath.Key.Name()}},
		{Name: openinroutes.Name, Component: openinroutes.Component},
		{Name: creator.Name, Component: creator.Component},
		{Name: wsfiles.Name, Component: wsfiles.Component, Config: reflect.TypeFor[wsfiles.Config](), Provides: []string{wsfiles.Key.Name()}},
		{Name: fileroutes.Name, Component: fileroutes.Component},
		{Name: userterm.Name, Component: userterm.Component, Config: reflect.TypeFor[userterm.Config](), Provides: []string{userterm.Key.Name()}},
		{Name: termroutes.Name, Component: termroutes.Component},
		{Name: inventory.Name, Component: inventory.Component, Provides: []string{inventory.Key.Name()}},
		{Name: inspect.Name, Component: inspect.Component, Provides: []string{inspect.Key.Name()}},
		{Name: inspect.RouteComponentName, Component: inspect.RouteComponent},
		otlplog.Item(),
		report.Item(),
	}
}

// Update is the update family's items: the web host's release check (C180),
// off by default in the web profile.
func Update() []catalog.Item { return []catalog.Item{update.CatalogItem()} }

// Dirbrowse is the dirbrowse family's items: the host's directory browser over the
// OS filesystem, which the web profile mounts.
func Dirbrowse() []catalog.Item {
	return []catalog.Item{
		{Name: dirlocal.Name, Component: dirlocal.Component, Config: reflect.TypeFor[dirbrowse.Config](), Provides: []string{dirbrowse.Key.Name()}},
	}
}

// Terminal is the terminal family's items: the world terminal service the
// shells and the person's browser terminals (host.userterm) open sessions on.
func Terminal() []catalog.Item { return []catalog.Item{terminal.Item()} }

// Shellexec is the shellexec family's release items: the persistent shell tool
// over the terminal service (shellexec.tools-persistent, C115), the minimal
// preset's shell. shellexec.tools, which needs a shell registry, stays testhook
// only (DSH-M2-GAPS R-10).
func Shellexec() []catalog.Item {
	return []catalog.Item{
		shelltools.PersistentItem(),
		{Name: remoteexec.Name, Component: remoteexec.Component, Config: reflect.TypeFor[remoteexec.Config](), Provides: []string{sandbox.ServiceKey.Name(), shellexec.Key.Name()}},
	}
}

// Storage is the storage family's items: the home database handle, shared with
// session.store, the user's saved default model over it, and the spill store and the pipeline's spill seat over it
// (storage.go, K16 of DSH-M2-GAPS), which no shipped profile mounts.
func Storage() []catalog.Item {
	return append([]catalog.Item{
		{Name: kv.Name, Component: kv.Component, Provides: []string{kv.DBKey.Name()}},
		{Name: settings.DefaultModelName, Component: settings.DefaultModelComponent, Provides: []string{settings.DefaultModelKey.Name()}},
	}, storageItems()...)
}

// UI is the ui family's items: the page shell, the product brand (mark, title and
// favicons), the stored view state, the live session list, the keyboard
// commands and their shortcut help, the kit's keyboard islands, the message
// composer (the draft store, which is also the session routes' drafts, its
// routes and the <dsh-composer> island), the directory chooser (its page and the
// <dsh-dirpick> island), the appearance (stylesheet, scheme,
// text size and font), the transcript and its tool cards, and the page's
// approvals, grant notices and questions.
func UI() []catalog.Item {
	return []catalog.Item{
		{Name: shell.Name, Component: shell.Component, Provides: []string{shell.Key.Name()}},
		{Name: brand.Name, Component: brand.Component, Config: reflect.TypeFor[brand.Config](), Provides: []string{brand.Key.Name()}},
		{Name: prefs.Name, Component: prefs.Component, Provides: []string{prefs.Key.Name()}},
		{Name: nav.Name, Component: nav.Component, Provides: []string{nav.Key.Name()}},
		{Name: keys.Name, Component: keys.Component, Provides: []string{keys.Key.Name()}},
		{Name: keyhelp.Name, Component: keyhelp.Component},
		{Name: menu.Name, Component: menu.Component, Provides: []string{menu.RegistryKey.Name()}},
		{Name: composer.Name, Component: composer.Component, Provides: []string{composer.Key.Name(), sessions.DraftsKey.Name(), complete.Key.Name()}},
		{Name: dirpick.Name, Component: dirpick.Component},
		{Name: theme.Name, Component: theme.Component, Config: reflect.TypeFor[theme.Config](), Provides: []string{theme.Key.Name()}},
		{Name: uisettings.Name, Component: uisettings.Component, Provides: []string{settingroutes.ViewKey.Name()}},
		{Name: setup.Name, Component: setup.Component, Config: reflect.TypeFor[setup.Config](), Provides: []string{setup.Key.Name()}},
		{Name: product.Name, Component: product.Component, Config: reflect.TypeFor[product.Config](), Provides: []string{product.Key.Name()}},
		{Name: transcript.Name, Component: transcript.Component, Config: reflect.TypeFor[transcript.Config](), Provides: []string{transcript.Key.Name()}},
		{Name: toolcard.Name, Component: toolcard.Component},
		{Name: workrun.Name, Component: workrun.Component},
		{Name: interaction.Name, Component: interaction.Component, Provides: []string{interaction.AnswererKey.Name()}},
		{Name: interaction.GrantsName, Component: interaction.GrantsComponent},
		{Name: interaction.QuestionsName, Component: interaction.QuestionsComponent, Provides: []string{question.Key.Name()}},
		{Name: docks.Name, Component: docks.Component},
		{Name: preview.Name, Component: preview.Component},
		{Name: sessionpanel.Name, Component: sessionpanel.Component},
		{Name: openin.Name, Component: openin.Component, Provides: []string{openin.ChoiceKey.Name()}},
		{Name: workjobs.Name, Component: workjobs.Component},
		{Name: workfiles.Name, Component: workfiles.Component},
		{Name: workpreset.Name, Component: workpreset.Component},
		{Name: worktree.Name, Component: worktree.Component},
		{Name: workboard.Name, Component: workboard.Component},
		{Name: worksched.Name, Component: worksched.Component},
		{Name: worktraj.Name, Component: worktraj.Component},
		{Name: trajvalues.Name, Component: trajvalues.Component, Config: reflect.TypeFor[trajvalues.Config](), Provides: []string{trajvalues.Key.Name()}},
		{Name: side.Name, Component: side.Component, Provides: []string{side.Key.Name()}},
		{Name: term.Name, Component: term.Component},
		usage.Item(),
	}
}

// Cycle C-3 (DH-S-12) is the working directory (C31), the filesystem seam (C32)
// and the policy resolver (C33): session.workdir validates through fs.local,
// sandbox.policy reads each session's directory from session.workdir and fs.ops
// fences the provider with sandbox.policy. The three families below are the one
// unit that lands them; each injects only what the others provide plus the
// process's session service (session.core) and fold registry (session.views).
// The session.views item (context.go) provides the registry, and core.yml
// mounts the unit in every profile (K14 of DSH-M2-GAPS).

// Session is the session family's items: the store (over the home boot
// provides), the scope table, the session service of the spine, the fold
// registry (session.views), session.workdir of cycle C-3, and the session
// titles (C56): session.title, mounted by base.yml (title-boot-wiring), and
// session.title.llm, the model call the sdk profile switches off; and the
// model's list_session and list_workspace (session.tools, DH-D-VIEW-7), which a
// preset mounts to offer them; session-log contribution (session.logupload,
// C177), which no profile mounts and whose setting is off; and the consented
// session upload over host.otlplog (session.upload, C176), which no shipped
// profile mounts.
// titles_test.go composes both from the catalogue, with and without the model.
func Session() []catalog.Item {
	return []catalog.Item{
		{Name: sqlite.Name, Component: sqlite.Component, Provides: []string{session.StoreKey.Name()}},
		{Name: "session.scope", Component: scope.Component, Provides: []string{scope.TableKey.Name()}},
		{Name: session.Name, Component: session.Component, Provides: []string{session.Key.Name()}},
		{Name: ViewsName, Component: sessionViews, Provides: []string{ViewsName}},
		{Name: workdir.Name, Component: workdir.Component, Provides: []string{workdir.Key.Name(), workdir.ServiceKey.Name()}},
		{Name: title.Name, Component: title.Component, Config: reflect.TypeFor[title.ComponentConfig](), Provides: []string{title.Key.Name()}},
		{Name: titlemodel.Name, Component: titlemodel.Component},
		{Name: qtools.Name, Component: qtools.Component, Config: reflect.TypeFor[qtools.Config]()},
		logupload.Item(),
		upload.Item(),
	}
}

// Agent is the agent family's items: the registry, the driver that fills its
// factory seat, and the preset registry and its declarations, which read the
// catalogue and evaluator boot provides (agentpreset.HostKey), and the persona
// preset child the shipped standard preset names (presets/standard.yml).
func Agent() []catalog.Item {
	return append([]catalog.Item{
		{Name: agent.Name, Component: agent.Component, Provides: []string{agent.Agents.Name()}},
		driver.Item(),
		persona.Item(),
	}, agentpreset.Items(nil)...)
}

// Jobs is the jobs family's items: the one registry of long-running work
// (jobs.registry, DH-D-JOBS-1), which journals every job to its owner's session
// and closes, on each agent created, the jobs a dead host left open (DH-D-JOBS-2),
// and the durable schedules and their firing service (schedule.service,
// DH-D-JOBS-4/-5), the session goal service (jobs.goal, DH-D-JOBS-7) and its
// round driver (jobs.goal-rounds, DH-D-JOBS-8), and plan mode (jobs.plan-mode,
// DH-D-JOBS-9), which holds the rounds while it is on.
func Jobs() []catalog.Item {
	return []catalog.Item{
		{Name: jobslocal.Name, Component: jobslocal.Component, Config: reflect.TypeFor[jobslocal.Config](), Provides: []string{jobs.Key.Name()}},
		schedule.Item(),
		goal.Item(),
		goalrounds.Item(),
		plan.Item(),
	}
}

// Subagent is the subagent family's items (A12): the delegation manager and the
// control tools over a tree (send_message, wait_agent, interrupt_agent,
// list_agents) and the external providers a target names as its runner,
// subagent.sdk-child and subagent.acp (DH-D-SUBAGENT-7), subagent.claude-code
// and subagent.codex (DH-D-SUBAGENT-8); optional.yml
// covers them until a shipped preset mounts them.
func Subagent() []catalog.Item {
	return []catalog.Item{
		{Name: subagent.Name, Component: subagent.Component, Config: reflect.TypeFor[subagent.Config](), Provides: []string{subagent.Key.Name()}},
		subagenttools.ControlItem(),
		sdkchild.Item(),
		acp.Item(),
		claudecode.Item(),
		codex.Item(),
	}
}

// Team is the team family's items (A12): the task board of a delegation tree
// and its task tools with the team policy (DH-D-SUBAGENT-9); optional.yml
// covers them until a shipped preset mounts them.
func Team() []catalog.Item {
	return []catalog.Item{team.Item(), teamtools.Item()}
}

// Workflow is the workflow family's items (A11): the foreground workflow engine
// (DH-D-PTC-2), the workflow tool and workflow_agent over it; optional.yml
// covers them until a shipped preset mounts them.
func Workflow() []catalog.Item {
	return []catalog.Item{workflowengine.Item(), workflowtools.Item(), workflowtools.AgentItem()}
}

// LLM is the llm family's items: the runtime, the claude-code and DeepSeek route
// items (routes.go), the keyless replay of a recorded session (DH-D-UTIL-7),
// which `dsh headless --replay` inserts, and the cloud routes a dsh_bedrock,
// dsh_vertex or dsh_azure build adds (cloud); no shipped profile mounts any of them.
func LLM() []catalog.Item {
	items := []catalog.Item{
		{Name: llm.Name, Component: llm.Component, Provides: []string{llm.RuntimeKey.Name(), transport.ContributionsKey.Name()}},
		catalogueItem(),
		claudeCodeItem(),
		deepSeekItem(),
		{Name: replay.Name, Component: replay.Component, Config: reflect.TypeFor[replay.Config]()},
	}
	items = append(items, keyedItems()...)
	return append(items, cloud...)
}

// Tools is the tools family's items: the tool registry and the prompt assembly.
func Tools() []catalog.Item { return items.Items() }

// FS is the fs family's items: the local provider, the operation service and the
// model-facing file tools (fs.tools), which the shipped standard preset names
// as a child, so no optional.yml row covers it (K16 of DSH-M2-GAPS).
func FS() []catalog.Item {
	return []catalog.Item{
		{Name: local.Name, Component: local.Component, Config: reflect.TypeFor[local.Options](), Provides: []string{fs.Key.Name()}},
		{Name: remotefs.Name, Component: remotefs.Component, Config: reflect.TypeFor[remotefs.Config](), Provides: []string{fs.Key.Name(), remotefs.ConnectionKey.Name()}},
		ops.Item(),
		observe.Item(),
		changes.Item(),
		fstools.Item(),
	}
}

// Tool is the tool family's items: the model-facing tools a preset names as a
// child, here ask_user_question (tool.ask-user, interaction-credentials.md sec. 5),
// the job tools, the todo and present tools and a delegation target
// (tool.subagent, one per target), tool.web (web_search and web_fetch),
// tool.inspect and tool.lsp (lsp), which optional.yml covers until the shipped
// presets layer carries them.
func Tool() []catalog.Item {
	return []catalog.Item{qtool.Item(), jobtools.Item(), scheduletools.Item(), goaltools.Item(), todo.CatalogItem(), present.CatalogItem(), subagenttools.TargetItem(), webtools.Item(), inspecttool.Item(), lsptool.Item()}
}

// MCP is the mcp family's items: the MCP fleet (mcp.fleet,
// DH-D-CONNECT-2/-3), which runs the configured servers and the hosted
// connectors and brings their tools, instructions and resources to the model.
func MCP() []catalog.Item { return []catalog.Item{mcp.Item()} }

// Connector is the connector family's items (DH-D-CONNECT-9, C192): the
// skill-set registrant (connector.skillset) and the CLI-account service
// (connector.cli). Hosted connectors are entries of mcp.fleet's configuration.
func Connector() []catalog.Item { return []catalog.Item{skillset.Item(), cliaccount.Item()} }

// LSP is the lsp family's items (C193, DH-D-CONNECT-5): the language-server
// service and the stdio provider, which runs each configured server confined;
// tool.lsp, the model-facing navigation, is in Tool. optional.yml covers them
// until a layer that offers code navigation mounts them.
func LSP() []catalog.Item { return []catalog.Item{lsp.Item(), lspstdio.Item()} }

// Plugin is the plugin family's items (C134, DH-D-EXT-4/-5): the plugin host
// (plugin.host), which runs and supervises installed plugins, and the per-plugin
// entry (plugin.entry@<name>) whose configuration is the grant record.
// optional.yml covers them until the plugin manager mounts them.
func Plugin() []catalog.Item {
	return []catalog.Item{pluginhost.Item(), pluginentry.Item()}
}

// Web is the web family's items (C132, DH-D-CONNECT-6/-7): the web service, the
// "http" fetch provider over egress and the sharing gate's web-fetch permits,
// whose tool.web (web_search and web_fetch) is in Tool. optional.yml covers them
// until a shipped layer mounts them.
func Web() []catalog.Item {
	return []catalog.Item{webconn.Item(), httpfetch.Item(), deepseekapi.Item(), deepseeksearch.Item()}
}

// Program is the program family's items: the script-calling mode (program.mode,
// DH-D-PTC-1), which a preset mounts as a child; optional.yml covers it until a
// shipped preset does.
func Program() []catalog.Item { return []catalog.Item{program.Item()} }

// Office is the office family's items (DH-D-MEDIA-1/-2, C142): the operator's
// LibreOffice as the engine and the bounded office service over it.
// office.tools (DH-D-MEDIA-4) is the model-facing consumer.
func Office() []catalog.Item {
	return []catalog.Item{soffice.Item(), officecore.Item(), officetools.Item()}
}

// Browser is the browser-use family's items (DH-D-MEDIA-5, C201): the seam with
// its one provider slot, one browser per session and the website approval. No
// shipped layer mounts it; optional.yml lists it.
func Browser() []catalog.Item { return []catalog.Item{browser.Item(), browsertools.Item()} }

// Computer is the computer-use family's items (DH-D-MEDIA-5): the seam with its one
// provider slot, desktop lease and app and window approval, and its tools. No
// provider is built in; x.computermcp registers one.
func Computer() []catalog.Item { return []catalog.Item{computer.Item(), computertools.Item()} }

// X is the experimental family's items (M5-OPT-1), each mounted only by its own
// default-off optional bundle, which no shipped profile stacks, and listed in
// optional.yml:
//   - x.browser.cdp (DH-D-XCUA-2, C204), the installed stable Chrome over the
//     DevTools pipe in the browser seam's slot, inserted by
//     bundles/x.browser-cdp.yml;
//   - x.browser.mcp (DH-D-XCUA-3, C205), a Node browser server (Playwright MCP
//     or Chrome DevTools MCP) in the browser seam's slot, inserted by
//     bundles/x.browser-mcp.yml;
//   - x.terminal.tools (DH-D-XHOOKS-8, C220), the model's terminals, which a person
//     can take over, inserted by bundles/x.termtools.yml;
//   - x.computer.mcp (X4, DH-D-XCUA-1, C203), the computer-use adapter, one
//     provider over the operator's computer-use MCP server, inserted by
//     bundles/x.computermcp.yml;
//   - x.webhook (C216, DH-D-XHOOKS-4), which starts sessions from verified
//     deliveries, and x.webhook.github (C217, DH-D-XHOOKS-5), the GitHub endpoint on
//     its dedicated listener, inserted by bundles/x.webhook.yml;
//   - x.hooks (C214, DH-D-XHOOKS-2), the Claude Code and Codex hook files a layer
//     lists, inserted by bundles/x.hooks.yml;
//   - x.autoreview (DH-D-XHOOKS-3, C215), the model review of every tool call in
//     the permission preset auto, inserted by bundles/x.autoreview.yml;
//   - x.ralph (DH-D-XHOOKS-6, C218), the fresh-agent loop, inserted by
//     bundles/x.ralph.yml, and x.oar (DH-D-XHOOKS-7, C219), the subagent runner over
//     an operator's OAR, which a layer inserts with the runtime it names;
//   - x.session-share (C228, DH-D-XSHARE-1), the read-only live session share, which
//     a layer inserts;
//   - x.worktree.service and x.worktree.tools (DH-D-XFORGE-1, C208), Git worktrees a
//     session enters and leaves, inserted by bundles/x.worktree.yml;
//   - x.forge.registry, x.forge.github, x.forge.gitlab, x.forge.bind and x.forge.ui
//     (C209 to C212), the status of a session's change requests read through the
//     user's own gh or glab, inserted by bundles/x.forge.yml;
//   - x.inspect.tree, x.inspect.http (DH-D-XINSPECT-1, C221), x.inspect.profile
//     (DH-D-XINSPECT-2, C222), x.inspect.log and x.stats (DH-D-XINSPECT-3, C223),
//     the owner's inspector, inserted by bundles/x.inspect.yml;
//   - x.recall.tools (DH-D-XINSPECT-6, C226), the model's search over the earlier
//     sessions of its workspace, inserted by bundles/x.session-recall.yml;
//   - x.timeline.tree and x.timeline.reports (DH-D-XINSPECT-4, -5, C225), the
//     weighted task tree and its timed reports, inserted by bundles/x.timeline.yml;
//   - x.chatimport (DH-D-XINSPECT-7, C227), the owner's form that imports a DeepSeek
//     website export, inserted by bundles/x.chat-import.yml.
func X() []catalog.Item {
	return append([]catalog.Item{
		browsercdp.Item(),
		browsermcp.Item(),
		terminalTools(),
		computermcp.Item(),
		webhook.Item(),
		webhookgithub.Item(),
		hooks.Item(),
		autoreview.Item(),
		{Name: sessionshare.Name, Component: sessionshare.Component, Config: reflect.TypeFor[sessionshare.Config](), Provides: []string{sessionshare.Key.Name()}},
		xworktree.Item(),
		worktreetools.Item(),
		{Name: forge.Name, Component: forge.Component, Config: reflect.TypeFor[forge.Config](), Provides: []string{forge.Key.Name()}},
		{Name: forgegithub.Name, Component: forgegithub.Component, Config: reflect.TypeFor[forgecli.Config]()},
		{Name: forgegitlab.Name, Component: forgegitlab.Component, Config: reflect.TypeFor[forgecli.Config]()},
		{Name: forgebind.Name, Component: forgebind.Component, Config: reflect.TypeFor[forgebind.Config](), Provides: []string{forgebind.Key.Name()}},
		forgeui.Item(),
		inspectprofile.Item(),
		xstats.Item(),
		recall.Item(),
		chatimport.Item(),
	}, append(append(xinspect.Items(), loops()...), timelines()...)...)
}

// Sandbox is the sandbox family's items: the resolver, whose item comes from ops,
// the one package allowed to import it, and the local seam (C37) the admin tree's
// `dsh sandbox status` reads.
func Sandbox() []catalog.Item {
	return []catalog.Item{
		ops.PolicyItem(),
		{Name: sandboxlocal.Name, Component: sandboxlocal.Component, Config: reflect.TypeFor[sandboxlocal.Config](), Provides: []string{sandbox.ServiceKey.Name()}},
	}
}

// Human is the human family's items: the secret store over the home's file
// backend, which `dsh secret set` writes through, and the interaction registry
// and approval service of a profile whose carrier owns neither (the web
// profile), and human.feedback, the session's local feedback. No item signs a
// person in to a model vendor (DH-ADR-41).
func Human() []catalog.Item {
	return []catalog.Item{
		{Name: secretfile.Name, Component: secretfile.Component, Config: reflect.TypeFor[secretfile.Config](), Provides: []string{secret.Key.Name()}},
		{Name: human.Name, Component: human.Component, Provides: []string{human.Key.Name()}},
		{Name: approval.Name, Component: approval.Component, Provides: []string{approval.Key.Name()}},
		feedback.CatalogItem(),
	}
}

// Permission is the permission family's items: the permission preset table
// (C34). Registered in the build catalogue so a layer's table is checked at
// config load (a default that names no preset is status 78). It waits on inject for
// human.approval, which the web layer mounts; without human.command it does all but
// the /permission command.
func Permission() []catalog.Item {
	return []catalog.Item{
		// The guard of the preset auto, which core.yml mounts in every profile.
		{Name: permission.GuardName, Component: permission.GuardComponent, Provides: []string{permission.SelectionsKey.Name()}},
		{Name: permission.Name, Component: permission.Component, Config: reflect.TypeFor[permission.Config](), Provides: []string{permission.Key.Name()}},
	}
}

// Wire is the wire family's items: the stdio stream owner, and the SDK server
// (the sdk profile's carrier) and the ACP agent (the acp profile's) over it.
func Wire() []catalog.Item {
	return []catalog.Item{
		{Name: stdio.Name, Component: stdio.Component, Config: reflect.TypeFor[stdio.Settings](), Provides: []string{stdio.Key.Name()}},
		{Name: sdkserver.Name, Component: sdkserver.Component, Config: reflect.TypeFor[sdkserver.Config](), Provides: []string{human.Key.Name(), approval.Key.Name(), command.Key.Name(), schedule.ActivatorKey.Name()}},
		{Name: acpserver.Name, Component: acpserver.Component, Provides: []string{human.Key.Name(), approval.Key.Name()}},
	}
}

// CLI is the cli family's items: the carrier of the headless profile.
func CLI() []catalog.Item {
	return []catalog.Item{
		{Name: headless.Name, Component: headless.Component, Config: reflect.TypeFor[headless.Config](), Provides: []string{human.Key.Name(), approval.Key.Name(), command.Key.Name()}},
	}
}

// extra is the items a testhook build adds (testhook.go); empty otherwise.
var extra []catalog.Item

// cloud is the llm family's cloud route items a dsh_bedrock, dsh_vertex or dsh_azure
// build adds (cloud_*.go, DH-D-LLM-7 to -9); empty in the default build (D-M5-3).
var cloud []catalog.Item

// Sets is every family's items.
func Sets() [][]catalog.Item {
	sets := [][]catalog.Item{Boot(), Host(), Util(), Session(), Agent(), Jobs(), Subagent(), Team(), Workflow(), Context(), Skill(), Compact(), LLM(), Tools(), FS(), Sandbox(), Human(), Tool(), MCP(), Connector(), LSP(), Plugin(), Web(), Program(), Office(), Browser(), Computer(), append(append(X(), FeatureGuide()...), Speech()...), Permission(), Wire(), CLI(), Storage(), UI(), Dirbrowse(), Terminal(), Shellexec(), Update()}
	if len(extra) > 0 {
		return append(sets, Translate(), Title(), extra)
	}
	return append(sets, Translate(), Title())
}

// Catalog builds the catalogue of this binary.
func Catalog() (*catalog.Catalog, error) { return catalog.Build(Sets()...) }
