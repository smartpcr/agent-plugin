package side

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the component's catalogue name.
const Name = "ui.side"

// Component is ui.side: it opens the tab store over the home database,
// provides the kind registry under Key with FileKind registered, contributes
// Asides to ui.shell and adds Routes on host.web.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	tabs, err := Open(ctx.Lifetime(), db)
	if err != nil {
		return err
	}
	s := Surface{Kinds: &Registry{}, Tabs: tabs, Log: ctx.Logger().Errorf}
	if err := s.Kinds.Register(ctx, FileKind); err != nil {
		return err
	}
	for _, c := range s.Asides() {
		if err := sh.Contribute(ctx, c); err != nil {
			return err
		}
	}
	if _, err := routes.Handle(ctx, s.Routes()...); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s.Kinds)
	return err
}, cordis.WithInject(kv.DBKey.Name(), web.Key.Name(), shell.Key.Name()))
