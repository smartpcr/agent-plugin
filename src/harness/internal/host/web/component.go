package web

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
)

// Name is the component's catalogue name.
const Name = "host.web"

// Prefix is the listener mount the table serves under: every path no longer mount
// (assets, sign-in) claims.
const Prefix = "/"

// Key is the route table.
var Key = cordis.NewServiceKey[*Routes]("host.web")

// Component is host.web: it mounts a new table on the listener, Required except for
// a Public route's class, so a route runs only after admission with the peer in its
// request context. The listener's own refusals and the launch exchange's security
// headers come from the table, so only host/web writes them (rule 3). It
// provides the table under Key. Unloading it removes the mount, and every component
// that registered routes depends on Key, so its routes leave first. Every request is
// decided by the host.access service the tree provides (C58 depends on C59), so a
// kind or policy registered on access.Key is the one the mounted table filters by.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	l, err := listen.Key.Get(ctx)
	if err != nil {
		return err
	}
	acc, err := access.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes := New(cfg, Options{Log: ctx.Logger().Errorf, Origin: l.Origin, Access: acc})
	if err := l.Mount(ctx, listen.Mount{Prefix: Prefix, Classify: routes.Classify, Stream: routes.Streams,
		UncompressedFor: routes.Uncompressed, Headers: routes.Headers, Refuse: routes.Refuse, Serve: routes}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, routes)
	return err
}, cordis.WithInject(listen.Key.Name(), access.Key.Name()))
