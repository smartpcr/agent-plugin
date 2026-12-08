// Package fixtureroutes is the test-only catalogue item host.archcheck.fixture
// (Stage 1.3, P-2): it registers POST routes whose patterns a static reader
// cannot see -- one built by a helper, others by a loop over a slice -- so the
// archcheck tests show the run-time route collector reads them.
// TestRouteSurface never inserts it.
package fixtureroutes

import (
	"net/http"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// Name is the item's catalogue name.
const Name = "host.archcheck.fixture"

// Base is the prefix of the loop-built patterns, HelperPattern the pattern of
// the helper-built one.
const (
	Base          = "/api/archcheck-fixture"
	HelperPattern = "/api/archcheck-fixture-helper"
)

// Loop are the last segments of the loop-built patterns.
var Loop = []string{"alpha", "beta"}

// Item is the catalogue item.
var Item = catalog.Item{Name: Name, Component: Component}

// Component registers Routes as its effect.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes()...)
	return err
}, cordis.WithInject(web.Key.Name()))

// Routes are the helper-built route and one loop-built route per Loop value.
func Routes() []web.Route {
	out := []web.Route{route("fixture.helper", HelperPattern)}
	for _, v := range Loop {
		out = append(out, route("fixture."+v, Base+"/"+v))
	}
	return out
}

func route(name, pattern string) web.Route {
	return web.Route{Name: name, Method: http.MethodPost, Pattern: pattern, Kind: web.Action,
		Access: access.Owner(), Handle: func(*web.Request) web.Response { return web.NoContent() }}
}
