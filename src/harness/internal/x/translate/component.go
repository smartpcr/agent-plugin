package translate

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Name is the component's catalogue name. The area names the seam `translate`;
// the catalogue's naming rule (DH-ADR-BOOT-13, catalog.CheckName) wants a
// family and a name, so it is translate.service.
const Name = "translate.service"

// Component is translate.service (X6): it registers the translations fold in the
// process's fold registry (views.Key) and provides the *Service under Key, whose
// Registry the provider components register in. Each session this host creates
// or opens has its unsettled requests settled interrupted first. Unloading it
// cancels the sends in flight and settles them before the fiber is gone; saved
// results stay in the log.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	s, err := New(reg, cfg)
	if err != nil {
		return err
	}
	if _, err := ctx.Effect("translate.close", func() (cordis.Disposer, error) {
		return func() error { s.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := session.Created.On(ctx, func(_ *cordis.Context, a session.CreatedArgs) error {
		if err := s.Recover(context.Background(), a.Session); err != nil {
			ctx.Logger().Warnf("translate: settle interrupted requests of session %s: %v", a.Session.ID(), err)
		}
		return nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(views.Key.Name()))
