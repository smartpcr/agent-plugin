package terminal

import (
	"context"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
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
// (M4-C-10). Backends and their consumers inject Key, so they unload first.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc := New(nil, Options{SendTimeout: cfg.SendTimeout, IdleSilence: cfg.IdleSilence})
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
	_, err := Key.Provide(ctx, svc)
	return err
})

// Item is the terminal.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
