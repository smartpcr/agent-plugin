package browsermcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// capture is the browser service, keeping the provider registered with it.
type capture struct {
	browser.Service
	p browser.Provider
}

func (c *capture) Register(p browser.Provider) (func(), error) {
	c.p = p
	return c.Service.Register(p)
}

// Mounted, the component starts each server without the variables the secret
// store names, though no credential pattern matches them; a plain variable
// still reaches it. The stub lists a tool env_NAME for each variable it got.
func TestComponentWithholdsNamedSecrets(t *testing.T) {
	const ref, named, plain = "secret://browsermcp/test-pat", "BROWSERMCP_TEST_PAT", "BROWSERMCP_TEST_PLAIN"
	t.Setenv(named, "ghp-dummy-never-leaks")
	t.Setenv(plain, "1")
	bin := stubmcp.Build(t)
	seam, err := browser.New(browser.Options{})
	if err != nil {
		t.Fatal(err)
	}
	svc := &capture{Service: seam}
	store := secret.NewStore()
	store.Name(secret.MustParse(ref))
	dirs := workdirtest.New()
	dir := t.TempDir()
	dirs.Set("s1", dir, dir)

	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	for _, provide := range []func() error{
		func() error { _, err := browser.Key.Provide(root, svc); return err },
		func() error { _, err := egress.Key.Provide(root, egress.New(egress.Config{})); return err },
		func() error { _, err := sharing.Key.Provide(root, sharing.New(sharing.Config{}, nil)); return err },
		func() error {
			g, err := sharing.Key.Get(root)
			if err != nil {
				return err
			}
			_, err = sharing.ConfiguredKey.Provide(root, g)
			return err
		},
		func() error { _, err := workdir.Key.Provide(root, workdir.Lookup(dirs)); return err },
		func() error { _, err := secret.Key.Provide(root, store); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(Component, Config{Recipe: "playwright", Command: bin, Args: []string{"-env-tools", named + "," + plain}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	p, ok := svc.p.(*Provider)
	if !ok {
		t.Fatalf("the component registered %T, want *Provider", svc.p)
	}
	b, err := p.Open(t.Context(), browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	var got []string
	for _, tl := range p.fleet.Tools(b.(*session).name) {
		got = append(got, tl.Name)
	}
	if slices.Contains(got, "env_"+named) || !slices.Contains(got, "env_"+plain) {
		t.Fatalf("server lists %v, want env_%s and not env_%s, which the store names", got, plain, named)
	}
}

// A key press reaches the server, and the page it leaves is the session's.
func TestPressKeyReachesTheServer(t *testing.T) {
	bin := stubmcp.Build(t)
	_, eg := fixture(t)
	b := open(t, newProvider(t, stubOptions(t, bin, eg)))
	ctx := t.Context()
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	if err := b.PressKey(ctx, "", "Escape"); err != nil {
		t.Fatalf("press Escape: %v", err)
	}
	if _, err := b.Snapshot(ctx, "", browser.SnapshotOptions{}); err != nil {
		t.Fatalf("snapshot after the key: %v", err)
	}
}

// The configuration round-trips through JSON with its timeout as text and
// refuses a timeout given as a number, an unknown recipe and a negative one;
// the catalogue item names the component.
func TestConfigAndItem(t *testing.T) {
	headless := false
	c := Config{Recipe: "chrome-devtools", Args: []string{"--x"}, Headless: &headless, CallTimeout: time.Second}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"callTimeout":"1s"`) {
		t.Errorf("encoded %s, want the timeout as text", b)
	}
	var back Config
	if err := json.Unmarshal(b, &back); err != nil || back.Recipe != c.Recipe || back.headless() || back.CallTimeout != time.Second {
		t.Fatalf("round trip of %s = %+v, %v", b, back, err)
	}
	if err := json.Unmarshal([]byte(`{"recipe":"playwright","callTimeout":5}`), &back); err == nil {
		t.Error("decoded a timeout given as a number")
	}
	if err := (Config{Recipe: "lynx"}).Validate(); err == nil || !strings.Contains(err.Error(), "chrome-devtools, playwright") {
		t.Errorf("unknown recipe = %v, want the recipe names", err)
	}
	if err := (Config{Recipe: "playwright", CallTimeout: -time.Second}).Validate(); err == nil {
		t.Error("accepted a negative callTimeout")
	}
	if it := Item(); it.Name != Name || it.Component != Component || it.Config == nil {
		t.Fatalf("item %+v", it)
	}
}

// GatePermits hands out the gate's web-fetch permit for an opted-in origin,
// released by the function it returns, and the gate's refusal for another.
func TestGatePermits(t *testing.T) {
	g := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.WebFetch: {Enabled: true, Origins: []string{"https://example.com"}},
	}}, nil)
	permits := GatePermits(g, t.Context())
	p, release, err := permits(t.Context(), "https://example.com")
	if err != nil || p == nil || release == nil {
		t.Fatalf("opted-in origin = %v, %v", p, err)
	}
	release()
	if _, _, err := permits(t.Context(), "https://other.example"); !herr.Has(err, sharing.ReasonOriginNotAllowed) {
		t.Fatalf("other origin = %v, want %s", err, sharing.ReasonOriginNotAllowed)
	}
}

// The Chrome DevTools recipe reads a take_snapshot answer's nodes, title and
// URL, a list_pages answer's tabs, and an evaluate_script answer's value.
func TestDevToolsAnswers(t *testing.T) {
	ps := parseDevTools("# take_snapshot\r\nuid=1_0 RootWebArea \"Login\" url=\"https://example.com/login\"\r\n  uid=1_1 textbox \"User\"\n  uid=1_2 button \"Go\"\nnot a node\n")
	if ps.title != "Login" || ps.url != "https://example.com/login" || len(ps.nodes) != 3 {
		t.Fatalf("parsed %+v", ps)
	}
	if n := ps.nodes[1]; n.ref != "1_1" || !n.field || ps.nodes[2].field || strings.HasSuffix(ps.nodes[0].line, "\r") {
		t.Fatalf("nodes %+v; want 1_1 a field, 1_2 not, and no CR kept", ps.nodes)
	}
	tabs := tabsDevTools("## Pages\n0: https://example.com/ [selected]\n1: about:blank\nother\n")
	if len(tabs) != 2 || !tabs[0].Active || tabs[1].Active || tabs[1].URL != "about:blank" {
		t.Fatalf("tabs %+v", tabs)
	}
	for in, want := range map[string]string{
		"Script ran.\n```json\n\n[true,false]\n```\n": "[true,false]",
		"```json\n\n":    "",
		"  plain 42  \n": "plain 42",
	} {
		if got := jsonSection(in); got != want {
			t.Errorf("jsonSection(%q) = %q, want %q", in, got, want)
		}
	}
}

// The guard proxy refuses a request that is not an absolute http URL, a
// CONNECT with no port or on a connection it cannot take over, and a document
// whose origin holds no permit, recording the refusal for the adapter. A
// forgotten origin asks for its permit again, and a closed proxy hands out no
// client.
func TestProxyRefusals(t *testing.T) {
	allow := func(context.Context, browser.DocumentRequest) error { return nil }
	px, err := startProxy(allow, Options{Egress: egress.New(egress.Config{}), Permits: grant(t, "http://refused.example")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = px.close() })
	serve := func(r *http.Request) int {
		w := httptest.NewRecorder()
		px.ServeHTTP(w, r)
		return w.Code
	}
	if c := serve(httptest.NewRequest(http.MethodGet, "/relative", nil)); c != http.StatusBadRequest {
		t.Errorf("relative URL = %d, want 400", c)
	}
	if c := serve(httptest.NewRequest(http.MethodConnect, "noport.example", nil)); c != http.StatusBadRequest {
		t.Errorf("CONNECT with no port = %d, want 400", c)
	}
	if c := serve(httptest.NewRequest(http.MethodConnect, "site.example:443", nil)); c != http.StatusInternalServerError {
		t.Errorf("CONNECT on a connection that cannot be taken over = %d, want 500", c)
	}
	doc := httptest.NewRequest(http.MethodGet, "http://refused.example/", nil)
	doc.Header.Set("Accept", "text/html")
	if c := serve(doc); c != http.StatusNoContent {
		t.Errorf("document without a permit = %d, want 204", c)
	}
	if err := px.take(); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Errorf("recorded refusal = %v, want %s", err, browser.ReasonNavigationRefused)
	}

	u, _ := url.Parse("http://site.example/page")
	first, err := px.client(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := px.client(t.Context(), u); err != nil || again != first {
		t.Fatalf("second client = %p, %v; want the held %p", again, err, first)
	}
	px.forget(u)
	px.forget(u)
	if next, err := px.client(t.Context(), u); err != nil || next == first {
		t.Fatalf("client after forget = %p, %v; want a new one", next, err)
	}
	if err := px.close(); err != nil {
		t.Fatal(err)
	}
	other, _ := url.Parse("http://other.example/")
	if _, err := px.client(t.Context(), other); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("client of a closed proxy = %v, want the closed error", err)
	}
}
