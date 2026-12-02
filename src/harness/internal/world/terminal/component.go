package terminal

import (
	"context"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the component's catalogue name.
const Name = "terminal.service"

// Config configures terminal.service; zero fields take Options' defaults.
type Config struct {
	SendTimeout time.Duration `json:"sendTimeout,omitempty"`
	IdleSilence time.Duration `json:"idleSilence,omitempty"`
	// CloseTimeout bounds the unload's wait for every session to close (10s).
	CloseTimeout time.Duration `json:"closeTimeout,omitempty"`
}

// Component is terminal.service: it provides the Service under Key and, when it
// unloads (the host stops), shuts it down, closing and awaiting every session
// (M4-C-10). It listens to sandbox.ModeChanging with Service.Fence, so a
// session's mode cannot change under its open terminals. Backends and their
// consumers inject Key, so they unload first.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc := New(nil, Options{SendTimeout: cfg.SendTimeout, IdleSilence: cfg.IdleSilence, Warn: ctx.Logger().Warnf})
	wait := cfg.CloseTimeout
	if wait <= 0 {
		wait = 10 * time.Second
	}
	if _, err := ctx.Effect(Name, func() (cordis.Disposer, error) {
		return func() error {
			sctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			return svc.Shutdown(sctx)
		}, nil
	}); err != nil {
		return err
	}
	if _, err := sandbox.ModeChanging.On(ctx, func(_ *cordis.Context, c sandbox.ModeChange) error {
		return svc.Fence(c)
	}); err != nil {
		return err
	}
	_, err := Key.Provide(ctx, svc)
	return err
})

// Item is the terminal.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
