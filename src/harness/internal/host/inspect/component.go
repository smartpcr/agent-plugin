package inspect

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// RouteName and RoutePath are the owner-only route that answers the directory
// (no provider) or one query: ?provider=&method=&input=<json>. RouteComponentName
// is the component that serves it.
const (
	RouteName          = "inspect.query"
	RoutePath          = "/api/inspect"
	RouteComponentName = "host.inspect.route"
)

// Component is host.inspect: it provides the registry under Key with the
// first-party providers over its tree, each registered as its effect. It needs no
// service: each provider looks its source up on every query, so a composition
// without host.web (headless, SDK) still serves harness_inspect.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	reg := NewRegistry()
	for _, p := range Builtin(FromTree(ctx)) {
		if _, err := reg.Register(ctx, p); err != nil {
			return err
		}
	}
	_, err := Key.Provide(ctx, reg)
	return err
})

// RouteComponent is host.inspect.route: the owner-only route over host.inspect's
// registry, mounted only where host.web is.
var RouteComponent = cordis.Define(RouteComponentName, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Route(reg))
	return err
}, cordis.WithInject(Key.Name(), web.Key.Name()))

// Route is the owner-only GET route over in. Only the owner reaches it; it reads
// and answers JSON, never caches.
func Route(in Inspector) web.Route {
	return web.Route{Name: RouteName, Method: http.MethodGet, Pattern: RoutePath, Kind: web.Fragment, Access: access.Owner(),
		Handle: func(rq *web.Request) web.Response {
			if !rq.Principal().IsOwner() {
				return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "inspection is the owner's"}
			}
			u := rq.URL()
			q := u.Query()
			if q.Get("provider") == "" {
				return answer(json.Marshal(in.Directory()))
			}
			var input json.RawMessage
			if s := q.Get("input"); s != "" {
				input = json.RawMessage(s)
			}
			out, err := in.Query(Request{Provider: q.Get("provider"), Method: q.Get("method"), Input: input})
			if err != nil {
				return problem(err)
			}
			return answer(out, nil)
		}}
}

func answer(b []byte, err error) web.Response {
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
}

func problem(err error) web.Response {
	switch herr.Kind(err) {
	case ReasonUnknownProvider, ReasonUnknownMethod, ReasonUnknownTarget:
		return &web.Problem{Status: http.StatusNotFound, Detail: err.Error()}
	case ReasonInvalidInput:
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: err.Error()}
	case ReasonUnavailable:
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: err.Error(), RetryAfter: 1}
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}
