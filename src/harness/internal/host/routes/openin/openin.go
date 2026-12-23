// Package openin is the "open in" route of a registered workspace (DH-D-HOST-9):
// it hands a workspace directory to a catalogued application of the machine the
// host runs on. Its component registers it only while host.openpath is eligible,
// so on a remote, SSH or display-less host the address answers 404; where it is
// registered only the owner uses it, whatever a registered policy allows.
package openin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/openpath"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	view "github.com/smartpcr/agent-plugin/src/harness/internal/ui/openin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the component's catalogue name.
const Name = "host.routes.openin"

// RouteList answers the applications found on this machine.
const RouteList = "openpath.apps"

var refusals = map[herr.Reason]struct {
	status int
	key    msg.Key
}{
	openpath.ReasonOwnerLocal:   {http.StatusForbidden, msg.OpeninOwnerLocal},
	openpath.ReasonUnregistered: {http.StatusUnprocessableEntity, msg.OpeninUnregistered},
	openpath.ReasonUnknownApp:   {http.StatusNotFound, msg.OpeninUnknownApp},
	openpath.ReasonPath:         {http.StatusUnprocessableEntity, msg.OpeninPathRefused},
	openpath.ReasonFailed:       {http.StatusServiceUnavailable, msg.OpeninFailed},
}

// Routes are openpath.apps and workspace.open-in over s. chosen, when not nil,
// remembers the application a person opened last.
func Routes(s openpath.Service, chosen func(ctx context.Context, who access.Principal, app string) error, log func(string, ...any)) []web.Route {
	fail := func(rq *web.Request, err error) web.Response {
		if log != nil {
			log("routes/openin: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
		}
		for reason, r := range refusals {
			if herr.Has(err, reason) {
				p := &web.Problem{Status: r.status, Key: r.key, Reason: string(reason)}
				switch reason {
				case openpath.ReasonOwnerLocal:
					p.Code = web.CodeDenied
				case openpath.ReasonFailed:
					p.RetryAfter = 1
				}
				return p
			}
		}
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	// ownerLocal keeps both routes to the owner whatever a registered access
	// policy allows: a LAN or viewer principal never reaches s.
	ownerLocal := func(next func(*web.Request) web.Response) func(*web.Request) web.Response {
		return func(rq *web.Request) web.Response {
			if !rq.Principal().IsOwner() {
				return fail(rq, herr.New(openpath.ReasonOwnerLocal, "the principal is not the owner"))
			}
			return next(rq)
		}
	}
	return []web.Route{
		{Name: RouteList, Method: http.MethodGet, Pattern: "/open-in", Kind: web.Fragment, Access: access.Owner(),
			Handle: ownerLocal(func(rq *web.Request) web.Response {
				apps, err := s.Apps(rq.Context())
				if err != nil {
					return fail(rq, err)
				}
				b, err := json.Marshal(apps)
				if err != nil {
					return fail(rq, err)
				}
				return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
			})},
		{Name: view.RouteOpen, Method: http.MethodPost, Pattern: "/workspaces/{wid}/open-in/{app}", Kind: web.Action,
			Access: access.Owner(access.Workspace("wid"), access.Opaque("app")),
			Handle: ownerLocal(func(rq *web.Request) web.Response {
				ctx, id, app := rq.Context(), rq.Workspace("wid"), rq.Param("app")
				w, err := s.Workspace(ctx, id)
				if err != nil {
					return fail(rq, err)
				}
				dir := w.Path
				u := rq.URL()
				if p := u.Query().Get(view.PathParam); p != "" {
					dir = p
					in, _, err := s.Locate(ctx, dir)
					if err != nil {
						return fail(rq, err)
					}
					if in.ID != id {
						return fail(rq, herr.New(openpath.ReasonUnregistered, "the path is in another workspace"))
					}
				}
				if err := s.Open(ctx, rq.Principal(), app, dir); err != nil {
					return fail(rq, err)
				}
				if chosen != nil {
					if err := chosen(ctx, rq.Principal(), app); err != nil && log != nil {
						log("routes/openin: remember %s: %v", app, err)
					}
				}
				label := app
				if apps, err := s.Apps(ctx); err == nil {
					if i := slices.IndexFunc(apps, func(a openpath.App) bool { return a.ID == app }); i >= 0 {
						label = apps[i].Label
					}
				}
				return web.View(view.OpenedView, view.Opened{Label: label})
			})},
	}
}

// Component is host.routes.openin.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	s, err := openpath.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	if !s.Eligible() {
		return nil
	}
	chosen := func(c context.Context, who access.Principal, app string) error {
		p, ok := view.ChoiceKey.Lookup(ctx)
		if !ok {
			return nil
		}
		return p.Set(c, who, app)
	}
	_, err = routes.Handle(ctx, Routes(s, chosen, ctx.Logger().Errorf)...)
	return err
}, cordis.WithInject(openpath.Key.Name(), web.Key.Name()))
