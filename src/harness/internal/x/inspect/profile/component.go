package profile

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
)

// Name is the component's catalogue name.
const Name = "x.inspect.profile"

// Config is x.inspect.profile's configuration.
type Config struct {
	// Enabled is the profiles' own switch, apart from the bundle's: off, no route
	// exists. A shipped group turns all its entries on, so it is not an entry's.
	Enabled bool `json:"enabled,omitempty"`
	// MaxSeconds (60, and no more) is the longest profile.
	MaxSeconds int `json:"maxSeconds,omitempty"`
}

// Item is the x.inspect.profile catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}

// Component is x.inspect.profile (C222): the owner-only download of one profile.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if cfg.MaxSeconds < 0 || cfg.MaxSeconds > MaxSeconds {
		return fmt.Errorf("%s: maxSeconds must be 1 to %d", Name, MaxSeconds)
	}
	if !cfg.Enabled {
		return nil
	}
	l, err := listen.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Route(&Profiler{Local: func() bool { return l.Mode() == listen.Local }, MaxSeconds: cfg.MaxSeconds}))
	return err
}, cordis.WithInject(listen.Key.Name(), web.Key.Name()))

type query struct {
	Kind    string `json:"kind"`
	Seconds int    `json:"seconds,omitempty"`
}

// Route is the owner-only download of p's profiles. A request that ends, or the
// component's unload, ends the capture.
func Route(p *Profiler) web.Route {
	return web.Route{Name: "debug.profile", Method: http.MethodGet, Pattern: inspect.ProfilePath, Kind: web.Download, Access: access.Owner(),
		Form: new(query), Limits: web.Limits{HandlerTimeout: time.Duration(p.max())*time.Second + 30*time.Second},
		Handle: inspect.Owner(func(rq *web.Request) web.Response {
			q, ok := rq.Form().(*query)
			if !ok {
				return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
			}
			b, err := p.Capture(rq.Context(), q.Kind, q.Seconds)
			if err != nil {
				return problem(rq.Context(), err)
			}
			name := q.Kind + ".pprof"
			if q.Kind == "trace" {
				name = "trace.out"
			}
			return web.Bytes("application/octet-stream", bytes.NewReader(b), web.CacheControl("no-store"), web.Disposition(name))
		})}
}

func problem(ctx context.Context, err error) web.Response {
	kind := herr.Kind(err)
	p := &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	switch {
	case kind == ReasonLocalOnly:
		p = &web.Problem{Status: http.StatusForbidden}
	case kind == ReasonBusy:
		p = &web.Problem{Status: http.StatusConflict}
	case kind == ReasonTooLarge:
		p = &web.Problem{Status: http.StatusRequestEntityTooLarge}
	case kind == reasonInvalid:
		p = &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
	case ctx.Err() != nil:
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the profile was cut short", RetryAfter: 1}
	default:
		return p
	}
	p.Reason, p.Detail = string(kind), err.Error()
	return p
}
