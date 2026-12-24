package keys

import (
	"context"
	"html/template"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.keys"

// KeymapPref is the name of the keymap preference.
const KeymapPref = "keys.keymap"

// Key is the command registry; a component that offers a command injects it and
// calls Register.
var Key = cordis.NewServiceKey[*Registry]("ui.keys")

// Defaults are the commands ui.keys registers itself; every other command is
// registered by the component that performs it.
var Defaults = []Command{
	{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: ScopeGlobal},
	{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+Enter", Scope: "composer"},
}

// Script is the page script that dispatches a key to the command #ui-keys binds
// it to (ui/assets keys.js), which every page loads with ui.keys mounted.
func Script() web.Script {
	return web.Script{URL: assets.URL(assets.Keys), Integrity: assets.Integrity(assets.Keys)}
}

var scriptView = ui.Register[web.Script]("keys.script", template.Must(ui.Template("keys.head").Parse(
	`{{define "keys.script"}}<script src="{{.URL}}" integrity="{{.Integrity}}" defer></script>{{end}}`)))

// Head is the shell.head contribution that loads Script on every page; its hash
// is admitted by the page policy once Script is registered on host.web.
func Head() shell.Contribution {
	return shell.Contribution{Region: shell.RegionHead, ID: "keys.script",
		Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return scriptView.HTML(rq, Script())
		}}
}

// Component is ui.keys: it declares the keymap preference on the shared store,
// provides the registry under Key with Defaults registered, registers the
// rebinding action (Route) and the dispatcher script (Script, loaded by Head)
// on the host.web table, and declares and
// fills the shell's #ui-keys region (shell.RegionKeys) with the table for the
// request's principal. A change of the commands refreshes the shell; a
// rebinding does through the preference store.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	km, err := prefs.Declare(ctx, KeymapPref, Keymap{})
	if err != nil {
		return err
	}
	r := New(km, OnChange(sh.Refresh))
	for _, c := range Defaults {
		if err := r.Register(ctx, c); err != nil {
			return err
		}
	}
	if err := sh.Declare(ctx, shell.Region{Name: shell.RegionKeys, Kind: shell.One,
		Doc: "#ui-keys: the shortcut table the stream script dispatches from"}); err != nil {
		return err
	}
	if err := sh.Contribute(ctx, shell.ForAdmitted(shell.Contribution{Region: shell.RegionKeys, ID: "keys.table",
		Render: func(ctx context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return r.Table(ctx, rq)
		}})); err != nil {
		return err
	}
	if _, err := routes.Scripts(ctx, Script()); err != nil {
		return err
	}
	if err := sh.Contribute(ctx, Head()); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, r.Route(ctx.Logger().Errorf)); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, r)
	return err
}, cordis.WithInject(shell.Key.Name(), prefs.Key.Name(), web.Key.Name()))
