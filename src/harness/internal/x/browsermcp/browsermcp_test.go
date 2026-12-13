package browsermcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// fixture serves stubmcp's Site on a test listener and returns an egress
// service whose proxy setting routes every host there, as the site's hosts.
func fixture(t *testing.T) (*stubmcp.Site, *egress.Service) {
	t.Helper()
	site := &stubmcp.Site{}
	srv := httptest.NewServer(site)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return site, egress.New(egress.Config{Proxy: http.ProxyURL(u)})
}

// grant is a permit source granting every origin but those refused.
func grant(t *testing.T, refused ...string) Permits {
	return func(_ context.Context, origin string) (egress.Permit, func(), error) {
		if slices.Contains(refused, origin) {
			return nil, nil, herr.Newf(sharing.ReasonOriginNotAllowed, "%s is not opted in", origin)
		}
		return permit.New(t, PermitKind, origin), func() {}, nil
	}
}

// stubOptions run the stub browser recipe in the playwright recipe's place.
func stubOptions(t *testing.T, bin string, eg *egress.Service) Options {
	return Options{
		Config:  Config{Recipe: "playwright", Command: bin},
		Launch:  sandbox.Trusted("test fixture"),
		Egress:  eg,
		Permits: grant(t),
	}
}

func newProvider(t *testing.T, o Options) *Provider {
	t.Helper()
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The provider driving the stub browser recipe (service:stub-mcp) as its
// server, built once for every case.
//
//dsh:test DH-T-XCUA-6
func TestStubBrowserServer(t *testing.T) {
	bin := stubmcp.Build(t)
	t.Run("conforms", func(t *testing.T) { conforms(t, bin) })
	t.Run("guard-proxy-refuses-ungranted-origin", func(t *testing.T) { refusesUngrantedOrigin(t, bin) })
	t.Run("one-server-per-session", func(t *testing.T) { oneServerPerSession(t, bin) })
	t.Run("origin-without-permit", func(t *testing.T) { originWithoutPermit(t, bin) })
}

// The stub browser MCP in the slot passes the browser conformance suite: the
// guard proxy refuses the metadata redirect and the cross-origin form post,
// and drops the download.
func conforms(t *testing.T, bin string) {
	_, eg := fixture(t)
	o := stubOptions(t, bin, eg)
	conformance.Run(t, conformance.Suite{
		New: func() browser.Provider { return newProvider(t, o) },
		Fixture: conformance.Fixture{
			Public:           stubmcp.SitePublic,
			Login:            stubmcp.SiteLogin,
			MetadataRedirect: stubmcp.SiteRedirect,
			Download:         stubmcp.SiteDownload,
		},
	})
}

// With no grant for b.example, the guard proxy refuses a request to it before
// the site receives it, whether the model navigates there or the page's link
// takes the browser there.
func refusesUngrantedOrigin(t *testing.T, bin string) {
	site, eg := fixture(t)
	p := newProvider(t, stubOptions(t, bin, eg))
	var (
		mu    sync.Mutex
		asked []string
	)
	guard := func(_ context.Context, r browser.DocumentRequest) error {
		mu.Lock()
		asked = append(asked, r.URL)
		mu.Unlock()
		if strings.HasPrefix(r.URL, stubmcp.SiteOther) {
			return herr.New(browser.ReasonNavigationRefused, "no grant for http://b.example")
		}
		return nil
	}
	ctx := t.Context()
	b, err := p.Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}, Guard: guard})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	if _, err := b.Navigate(ctx, "", stubmcp.SiteOther); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("navigate to b.example: %v, want navigation-refused", err)
	}
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sn.Refs) < 2 {
		t.Fatalf("snapshot refs %v, want the page's two links", sn.Refs)
	}
	if err := b.Click(ctx, "", browser.Target{Ref: sn.Refs[1]}); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("click to b.example: %v, want navigation-refused", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(asked, stubmcp.SiteOther) {
		t.Fatalf("the proxy never asked the guard about b.example: %v", asked)
	}
	if n := site.Hits("b.example"); n != 0 {
		t.Fatalf("b.example received %d requests, want none", n)
	}
	if pg, err := b.Page(ctx, ""); err != nil || pg.URL != stubmcp.SitePublic {
		t.Fatalf("after the refusal the tab shows %q (%v), want the page it showed", pg.URL, err)
	}
}

// An origin the sharing gate gives no permit is refused at the proxy as a
// navigation, and the site receives nothing, though the guard allowed it.
func originWithoutPermit(t *testing.T, bin string) {
	site, eg := fixture(t)
	o := stubOptions(t, bin, eg)
	o.Permits = grant(t, "http://b.example")
	b, err := newProvider(t, o).Open(t.Context(), browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	if _, err := b.Navigate(t.Context(), "", stubmcp.SiteOther); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("navigate to b.example without a permit: %v, want navigation-refused", err)
	}
	if n := site.Hits("b.example"); n != 0 {
		t.Fatalf("b.example received %d requests, want none", n)
	}
	if _, err := b.Navigate(t.Context(), "", stubmcp.SitePublic); err != nil {
		t.Fatalf("a.example, which holds a permit: %v", err)
	}
}

// Each session gets its own server; closing one stops only its own.
func oneServerPerSession(t *testing.T, bin string) {
	_, eg := fixture(t)
	p := newProvider(t, stubOptions(t, bin, eg))
	ctx := t.Context()
	a, err := p.Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s2", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if n := p.Running(); n != 2 {
		t.Fatalf("%d servers running for two sessions", n)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n := p.Running(); n != 1 {
		t.Fatalf("%d servers running after one session closed", n)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n := p.Running(); n != 0 {
		t.Fatalf("%d servers running after both closed", n)
	}
}

// Without node on PATH the provider is unavailable and names what to install
// (DH-LIB-PLAYWRIGHTMCP-R4); attach mode is never offered.
func TestUnavailableWithoutNode(t *testing.T) {
	for _, r := range RecipeNames() {
		p := newProvider(t, Options{Config: Config{Recipe: r, ServerEntry: "cli.js"}, Environ: []string{"PATH=" + t.TempDir()}, Egress: egress.New(egress.Config{}), Permits: grant(t)})
		err := p.Check()
		if !herr.Has(err, browser.ReasonUnavailable) || !strings.Contains(err.Error(), "Node") {
			t.Fatalf("%s: check %v, want unavailable naming Node", r, err)
		}
		if _, err := p.Open(t.Context(), browser.OpenRequest{Mode: browser.ModeAttach}); !herr.Has(err, browser.ReasonUnavailable) {
			t.Fatalf("%s: attach %v, want unavailable", r, err)
		}
	}
	if _, err := New(Options{Config: Config{Recipe: "selenium"}, Egress: egress.New(egress.Config{}), Permits: grant(t)}); err == nil {
		t.Fatal("an unknown recipe was accepted")
	}
	if _, err := New(Options{Config: Config{Recipe: "playwright"}}); err == nil {
		t.Fatal("a provider without egress was accepted")
	}
}

// Each recipe points its browser at the guard proxy, from config, and the
// playwright recipe hides the server's own PLAYWRIGHT_MCP_ settings.
func TestRecipeArguments(t *testing.T) {
	off := false
	c := Config{Headless: &off, ExecutablePath: "/opt/chrome"}
	const px = "http://127.0.0.1:9"
	for _, tc := range []struct {
		recipe string
		want   []string
	}{
		{"playwright", []string{"--isolated", "--executable-path", "/opt/chrome", "--proxy-server", px}},
		{"chrome-devtools", []string{"--isolated", "--headless=false", "--executable-path", "/opt/chrome", "--chrome-arg=--proxy-server=" + px}},
	} {
		args := recipes[tc.recipe].args(c, px)
		for _, w := range tc.want {
			if !slices.Contains(args, w) {
				t.Errorf("%s args %v lack %q", tc.recipe, args, w)
			}
		}
		if slices.Contains(args, "--headless") {
			t.Errorf("%s args %v run headless with headless: false", tc.recipe, args)
		}
	}
	if !slices.Contains(recipes["playwright"].args(Config{}, px), "--headless") {
		t.Error("playwright is not headless by default")
	}
	d := dropPrefix{prefix: recipes["playwright"].dropEnv}
	if !d.IsSecretName("PLAYWRIGHT_MCP_PROXY_SERVER") || d.IsSecretName("PATH") {
		t.Error("the playwright recipe does not drop exactly the PLAYWRIGHT_MCP_ variables")
	}
}
