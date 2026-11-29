package prefs

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.prefs"

// Key is the shared preference store; a component that declares a preference
// injects it.
var Key = cordis.NewServiceKey[*Store]("ui.prefs")

// Component is ui.prefs: it opens the store over the home database (storage.db)
// and provides it under Key. Every change refreshes the shell, so each open page
// redraws its regions through the shell source with the new value; a stored
// value that reads as its default is logged to the fiber's logger.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	log := ctx.Logger()
	var s *Store
	if _, err := ctx.Effect("namespace "+Namespace, func() (cordis.Disposer, error) {
		var err error
		s, err = Open(ctx.Lifetime(), db, WithLog(log.Warnf), OnChange(func(string) { sh.Refresh() }))
		if err != nil {
			return nil, err
		}
		return func() error { s.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(kv.DBKey.Name(), shell.Key.Name()))
