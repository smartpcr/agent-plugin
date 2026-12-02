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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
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

// composed is the shipped web items mounted over a real tool registry, egress
// recorder and sharing gate, against one loopback httptest page.
type composed struct {
	ts    tools.Service
	srv   *httptest.Server
	rec   *egresstest.Recorder
	hits  atomic.Int32
	fetch *cordis.Fiber
}

// compose mounts web.service, web.fetch.http with fetchCfg, and tool.web with toolCfg; a
// non-nil sb is provided as the sandbox policy resolver first.
func compose(t *testing.T, fetchCfg httpfetch.Config, toolCfg webtools.Config, sb sandbox.Resolver) *composed {
	t.Helper()
	c := &composed{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c.hits.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("local page"))
	}))
	t.Cleanup(c.srv.Close)
	c.rec = egresstest.New(t, c.srv.URL)

	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	if _, err := egress.Key.Provide(root, c.rec.Service()); err != nil {
		t.Fatal(err)
	}
	optIn := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.WebFetch: {Enabled: true, Origins: []string{c.srv.URL}}}}
	if _, err := sharing.Key.Provide(root, sharing.New(optIn, nil)); err != nil {
		t.Fatal(err)
	}
	if sb != nil {
		if _, err := sandbox.ResolverKey.Provide(root, sb); err != nil {
			t.Fatal(err)
		}
	}
	use(t, root, scope.Component, cordis.None{})
	use(t, root, core.Component, cordis.None{})
	use(t, root, web.Item().Component, web.Config{})
	c.fetch = use(t, root, httpfetch.Item().Component, fetchCfg)
	use(t, root, webtools.Item().Component, toolCfg)

	g, err := root.Inject([]string{tools.Key.Name()}, func(x *cordis.Context) (err error) {
		c.ts, err = tools.Key.Get(x)
		return err
	})
	if err != nil || g.Wait() != nil {
		t.Fatalf("inject: %v", err)
	}
	return c
}

// The shipped items compose: web.service, web.fetch.http over egress and the
// sharing gate, and tool.web over the tool registry. The running registry then
// offers web_fetch (and not web_search, which has no provider) while the fetch
// provider is mounted, and the composed policy listener refuses a session with
// no sandbox policy to read web/network-denied before anything is sent.
func TestComponentsOfferWebFetch(t *testing.T) {
	c := compose(t, httpfetch.Config{}, webtools.Config{}, nil)
	ts, srv, rec, fetch := c.ts, c.srv, c.rec, c.fetch
	hits := &c.hits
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

// web.fetch.http's allowDestinations reach the composed policy listener: an
// exempted loopback destination is fetched without an Ask, a private one the
// operator did not exempt still raises the Ask (here nobody can answer it, so
// it ends at the approval stage, unsent), and metadata stays forbidden.
func TestComposedExemptionsSkipTheAsk(t *testing.T) {
	c := compose(t, httpfetch.Config{AllowDestinations: []string{"127.0.0.1"}}, webtools.Config{},
		&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Network: true})

	ok, res := step(t, c.ts, "", webtools.FetchName, `{"url":"`+c.srv.URL+`/page"}`)
	if !ok || res.IsError || !strings.Contains(res.Text, "local page") || res.Approval != "" {
		t.Fatalf("exempt loopback: offered %v, %+v; want the page with no approval", ok, res)
	}
	ok, res = step(t, c.ts, "", webtools.FetchName, `{"url":"http://10.1.2.3/page"}`)
	if !ok || !res.IsError || res.Stage != tools.StageApproval {
		t.Fatalf("non-exempt private: %+v; want it to stop at the approval stage", res)
	}
	ok, res = step(t, c.ts, "", webtools.FetchName, `{"url":"http://169.254.169.254/latest"}`)
	if !ok || !res.IsError || res.Stage != tools.StagePolicy || !strings.Contains(res.Text, "web/forbidden-address") {
		t.Fatalf("metadata: %+v; want web/forbidden-address at the policy", res)
	}
	if got := c.hits.Load(); got != 1 {
		t.Fatalf("the page saw %d requests; want only the exempt one", got)
	}
}

// tool.web's fetchApproval: always reaches the composed policy: even an
// operator-exempted destination asks (nobody can answer here, so it stops at
// the approval stage, unsent).
func TestComposedFetchApprovalAlways(t *testing.T) {
	c := compose(t, httpfetch.Config{AllowDestinations: []string{"127.0.0.1"}}, webtools.Config{FetchApproval: webtools.ApprovalAlways},
		&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Network: true})
	ok, res := step(t, c.ts, "", webtools.FetchName, `{"url":"`+c.srv.URL+`/page"}`)
	if !ok || !res.IsError || res.Stage != tools.StageApproval || c.hits.Load() != 0 {
		t.Fatalf("always: %+v, hits %d; want it stopped at the approval stage, unsent", res, c.hits.Load())
	}
}
