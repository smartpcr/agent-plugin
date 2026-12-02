package menu

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.menu"

// The kit's keyboard island tags.
const (
	TagDialog   = "k-dialog"
	TagDock     = "k-dock"
	TagMenu     = "k-menu"
	TagPanes    = "k-panes"
	TagTabs     = "k-tabs"
	TagTip      = "k-tip"
	TagCombobox = "k-combobox"
)

// modules are the islands' modules in ui/assets.
var modules = map[string]string{
	TagCombobox: assets.KitCombobox,
	TagDialog:   assets.KitDialog,
	TagDock:     assets.KitDock,
	TagMenu:     assets.KitMenu,
	TagPanes:    assets.KitPanes,
	TagTabs:     assets.KitTabs,
	TagTip:      assets.KitTip,
}

// Islands are the kit's keyboard islands: unframed, with no policy beyond the
// base. Their partials draw the element around complete markup, which is the
// fallback; drawn bare by the shell an island holds nothing.
func Islands() []shell.Island {
	out := make([]shell.Island, 0, len(modules))
	for _, tag := range []string{TagCombobox, TagDialog, TagDock, TagMenu, TagPanes, TagTabs, TagTip} {
		out = append(out, shell.Island{Tag: tag, Module: shell.AssetModule(modules[tag]), Fallback: bare})
	}
	return out
}

func bare(context.Context, ui.Req, shell.Scope) (ui.SafeHTML, error) { return ui.SafeHTML{}, nil }

// Component is ui.menu: it registers Islands on C1's shell, so each joins the
// page's import map and policy and its element is upgraded where it is drawn.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	for _, is := range Islands() {
		if err := sh.AddIsland(ctx, is); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(shell.Key.Name()))
