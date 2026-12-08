// Package files registers its routes from its component's apply function.
package files

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

type config struct{ Routes *web.Routes }

func apply(ctx *cordis.Context, c config) error { return register(ctx, c.Routes) }

func register(ctx *cordis.Context, r *web.Routes) error {
	return r.Handle(ctx, web.Route{Path: "/files"})
}

var Component = cordis.Define("host.files", apply)
