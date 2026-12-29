package forge

import (
	"context"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Name is the component's catalogue name; `x.forge` is its bundle's group id,
// which may not also name a component (DH-ADR-BOOT-13).
const Name = "x.forge.registry"

// Namespace holds the last snapshot of each change request, by RefKey.
const Namespace = "forge.snapshots"

// Config is the component's configuration; a zero field takes its default.
type Config struct {
	// ActiveInterval (30s) is the poll period while checks run or mergeability
	// is unknown, IdleInterval (120s) otherwise.
	ActiveInterval time.Duration `json:"activeInterval,omitempty"`
	IdleInterval   time.Duration `json:"idleInterval,omitempty"`
	// MaxBackoff (10m) caps the wait after failures; at least ActiveInterval.
	MaxBackoff time.Duration `json:"maxBackoff,omitempty"`
	// FetchTimeout (30s) bounds one call of a provider.
	FetchTimeout time.Duration `json:"fetchTimeout,omitempty"`
}

func (c Config) withDefaults() (Config, error) {
	for _, f := range []struct {
		name string
		v    *time.Duration
		def  time.Duration
	}{
		{"activeInterval", &c.ActiveInterval, 30 * time.Second},
		{"idleInterval", &c.IdleInterval, 120 * time.Second},
		{"maxBackoff", &c.MaxBackoff, 10 * time.Minute},
		{"fetchTimeout", &c.FetchTimeout, 30 * time.Second},
	} {
		if *f.v < 0 {
			return c, fmt.Errorf("forge: %s must be positive, not %s", f.name, *f.v)
		}
		if *f.v == 0 {
			*f.v = f.def
		}
	}
	if c.MaxBackoff < c.ActiveInterval {
		return c, fmt.Errorf("forge: maxBackoff %s is below activeInterval %s", c.MaxBackoff, c.ActiveInterval)
	}
	return c, nil
}

// stored is one record of forge.snapshots.
type stored struct {
	Snapshot  Snapshot  `json:"snapshot"`
	FetchedAt time.Time `json:"fetched_at"`
}

// Component is x.forge.registry (C209): it opens forge.snapshots in the home
// database and provides the Service under Key. Unloading it ends every read in
// flight before the fiber is gone.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return err
	}
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	ns, err := kv.Open(context.Background(), db, kv.Spec[stored]{Namespace: Namespace, Version: 1, Authority: kv.Derived})
	if err != nil {
		return err
	}
	s := newService(ctx, cfg, ns)
	if _, err := ctx.Effect("forge.poll", func() (cordis.Disposer, error) {
		s.start()
		return func() error { s.close(); return nil }, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, Service(s))
	return err
}, cordis.WithInject(kv.DBKey.Name()))
