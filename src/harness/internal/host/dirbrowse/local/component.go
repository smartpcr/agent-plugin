package local

import (
	"context"
	"os"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// Name is the component's catalogue name.
const Name = "dirbrowse.local"

// Component is dirbrowse.local: the browser over the OS filesystem, provided under
// dirbrowse.Key. Its roots are Config.Roots, the user's home and the workspaces
// registered in the home database (kv.DBKey), read on each call so that a
// workspace added later is a root at once.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg dirbrowse.Config) error {
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := workspace.Open(ctx.Lifetime(), db)
	if err != nil {
		return err
	}
	userHome, _ := os.UserHomeDir()
	b, err := New(Options{Config: cfg, Home: userHome, Workspaces: func(ctx context.Context) ([]string, error) {
		ws, err := reg.List(ctx)
		if err != nil {
			return nil, err
		}
		paths := make([]string, 0, len(ws))
		for _, w := range ws {
			paths = append(paths, w.Path)
		}
		return paths, nil
	}, Warn: ctx.Logger().Warnf})
	if err != nil {
		return err
	}
	_, err = dirbrowse.Key.Provide(ctx, dirbrowse.Browser(b))
	return err
}, cordis.WithInject(kv.DBKey.Name()))
