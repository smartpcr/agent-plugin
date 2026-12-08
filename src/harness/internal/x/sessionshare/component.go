package sessionshare

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Key is the component's service: the live share registry.
var Key = cordis.NewServiceKey[*Registry](Name)

// Changed is raised with a share when it is created, joined or ends, so the
// owner's badge, session-list mark and panel update.
var Changed = cordis.NewEvent[Share](Name + ".changed")

// Component is x.session-share (C228), off by default: no shipped profile mounts
// it (bundles/optional.yml). Loading it first signs out every share-viewer
// browser session a previous run left (live shares are memory only, so none can
// still be valid), then opens the registry over the home database, registers it
// as the share-viewer access policy, and registers the share routes. When a share
// ends its principal is invalidated, so open streams re-check and close, and its
// browser session is deleted. Unloading it ends every share as unloaded.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	l, err := listen.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	acc, err := access.Key.Get(ctx)
	if err != nil {
		return err
	}
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	signIn, err := auth.Key.Get(ctx)
	if err != nil {
		return err
	}
	log := ctx.Logger()
	var reg *Registry
	if _, err := ctx.Effect("share registry", func() (cordis.Disposer, error) {
		if _, err := signIn.SignOutPrincipals(ctx.Lifetime(), PrincipalKind, ""); err != nil {
			return nil, err
		}
		var err error
		reg, err = New(ctx.Lifetime(), db, Options{Config: cfg, Origin: l.Origin(), Transport: l,
			OnEnd: func(sh Share) {
				p := sh.Principal()
				acc.Invalidate(&p)
				if _, err := signIn.SignOutPrincipals(context.Background(), PrincipalKind, p.ID); err != nil {
					log.Errorf("%s: share %s ended, but its viewer's browser session was not deleted: %v", Name, sh.ID, err)
				}
				Changed.Notify(ctx, sh)
			},
			OnError: func(err error) { log.Errorf("%s: %v", Name, err) }})
		if err != nil {
			return nil, err
		}
		return func() error { return reg.Close(context.Background()) }, nil
	}); err != nil {
		return err
	}
	if err := acc.RegisterPolicy(ctx, PrincipalKind, reg); err != nil {
		return err
	}
	h := &handlers{reg: reg, signIn: signIn, changed: func(sh Share) { Changed.Notify(ctx, sh) }, log: log.Errorf}
	if _, err := routes.Handle(ctx, h.routes()...); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, reg)
	return err
}, cordis.WithInject(listen.Key.Name(), web.Key.Name(), access.Key.Name(), kv.DBKey.Name(), auth.Key.Name()))

var _ Transport = listen.Listener(nil)
