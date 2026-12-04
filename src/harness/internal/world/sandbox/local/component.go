package local

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the catalogue name of Component.
const Name = "sandbox.local"

// Component is sandbox.local: the local sandbox seam over this platform's chain
// (Platform), probed on load and provided under sandbox.ServiceKey. Its config is
// Config; an empty Home is the launch's home (home.Key), when there is one. On
// unload the service is closed, which removes the canary directory it created.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if cfg.Home == "" {
		if layout, ok := home.Key.Lookup(ctx); ok {
			cfg.Home = layout.Root()
		}
	}
	chain := Platform()
	if db, ok := homeDB(ctx); ok {
		for _, b := range chain {
			if u, ok := b.(dbUser); ok {
				if err := u.useDB(ctx.Lifetime(), db); err != nil {
					return err
				}
			}
		}
	} else {
		// The home database is optional and may be mounted after this seam
		// (sdk mounts session.store but not storage.db): a backend that keeps
		// state there finds it at the first start that needs it.
		for _, b := range chain {
			if w, ok := b.(dbWaiter); ok {
				w.dbLater(func() (kv.DB, bool) { return homeDB(ctx) })
			}
		}
	}
	svc, err := New(ctx.Lifetime(), cfg, chain)
	if err != nil {
		return err
	}
	if _, err := ctx.Effect("sandbox service", func() (cordis.Disposer, error) {
		return svc.Close, nil
	}); err != nil {
		_ = svc.Close()
		return err
	}
	_, err = sandbox.ServiceKey.Provide(ctx, svc)
	return err
})

// homeDB is the home database: storage.db when mounted, else the session store
// it shares (storage.db is that store, not a second connection).
func homeDB(ctx *cordis.Context) (kv.DB, bool) {
	if db, ok := kv.DBKey.Lookup(ctx); ok && db != nil {
		return db, true
	}
	if st, ok := session.StoreKey.Lookup(ctx); ok {
		if db, ok := st.(kv.DB); ok && db != nil {
			return db, true
		}
	}
	return nil, false
}
