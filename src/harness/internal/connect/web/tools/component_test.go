package webtools_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	webtools "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

func use(t *testing.T, ctx *cordis.Context, c *cordis.Component, cfg any) *cordis.Fiber {
	t.Helper()
	f, err := ctx.Use(c, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatalf("%s: %v", c.Name(), err)
	}
	return f
}

// The shipped items compose: web.service, web.fetch.http over egress and the
// sharing gate, and tool.web over the tool registry. The running registry then
// offers web_fetch (and not web_search, which has no provider) while the fetch
// provider is mounted, and the composed policy listener refuses a session with
// no sandbox policy to read web/network-denied before anything is sent.
func TestComponentsOfferWebFetch(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	rec := egresstest.New(t, srv.URL)

	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	if _, err := egress.Key.Provide(root, rec.Service()); err != nil {
		t.Fatal(err)
	}
	if _, err := sharing.Key.Provide(root, sharing.New(sharing.Config{}, nil)); err != nil {
		t.Fatal(err)
	}
	use(t, root, scope.Component, cordis.None{})
	use(t, root, core.Component, cordis.None{})
	use(t, root, web.Item().Component, web.Config{})
	fetch := use(t, root, httpfetch.Item().Component, httpfetch.Config{})
	use(t, root, webtools.Item().Component, cordis.None{})

	var ts tools.Service
	g, err := root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		ts, err = tools.Key.Get(c)
		return err
	})
	if err != nil || g.Wait() != nil {
		t.Fatalf("inject: %v", err)
	}
	offered := func() []string {
		v, err := ts.Resolve(context.Background(), tools.Target{Agent: who})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		var names []string
		for _, d := range tools.Declared(v) {
			names = append(names, d.Name())
		}
		return names
	}
	if got := offered(); !slices.Contains(got, webtools.FetchName) || slices.Contains(got, webtools.SearchName) {
		t.Fatalf("offered %v; want web_fetch and no web_search", got)
	}
	ok, res := step(t, ts, "", webtools.FetchName, `{"url":"`+srv.URL+`/page"}`)
	if !ok || !res.IsError || res.By != webtools.PolicyName || !strings.Contains(res.Text, webtools.ReasonNetworkDenied) {
		t.Fatalf("with no sandbox policy: offered %v, %+v; want web/network-denied", ok, res)
	}
	if hits.Load() != 0 || len(rec.Requests()) != 0 {
		t.Fatalf("a refused fetch reached the network: %d hits", hits.Load())
	}

	fetch.Dispose()
	if got := offered(); slices.Contains(got, webtools.FetchName) {
		t.Fatalf("offered %v after web.fetch.http unloaded", got)
	}
}
