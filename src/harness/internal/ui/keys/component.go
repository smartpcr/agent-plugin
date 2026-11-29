package keys

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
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

// Component is ui.keys: it declares the keymap preference on the shared store,
// provides the registry under Key with Defaults registered, registers the
// rebinding action (Route) on the host.web table, and declares and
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
	if err := sh.Contribute(ctx, shell.Contribution{Region: shell.RegionKeys, ID: "keys.table",
		Render: func(ctx context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return r.Table(ctx, rq)
		}}); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, r.Route(ctx.Logger().Errorf)); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, r)
	return err
}, cordis.WithInject(shell.Key.Name(), prefs.Key.Name(), web.Key.Name()))
