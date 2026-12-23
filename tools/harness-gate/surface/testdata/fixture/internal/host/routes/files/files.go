// Package files registers its routes from its component's apply function,
// and one more on a raw mux List() cannot see: a registrar with no name too.
package files

import (
	"net/http"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

type config struct{ Routes *web.Routes }

func apply(ctx *cordis.Context, c config) error { return register(ctx, c.Routes) }

func register(ctx *cordis.Context, r *web.Routes) error {
	return r.Handle(ctx, web.Route{Path: "/files"})
}

var Component = cordis.Define("host.files", apply)

func Mux(m *http.ServeMux) { m.Handle("/raw", http.NotFoundHandler()) }
