package web_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var fallbackViews = ui.Template("web.test.island")

func init() {
	template := `{{define "web.test.island.fallback"}}<p class="fallback">{{.}}</p>{{end}}`
	if _, err := fallbackViews.Parse(template); err != nil {
		panic(err)
	}
}

var fallbackView = ui.Register[string]("web.test.island.fallback", fallbackViews)

// testIsland is an island whose module is the bytes "export default class
// extends HTMLElement {} // name", served under a hashed /assets/ URL, with a
// fallback paragraph reading name.
func testIsland(tag, name string) shell.Island {
	sum := ui.Integrity([]byte("export default class extends HTMLElement {} // " + name))
	return shell.Island{
		Tag:    tag,
		Module: shell.Module{URL: "/assets/0123456789abcdef-" + name + ".js", Integrity: sum},
		Fallback: func(_ context.Context, rq ui.Req, _ shell.Scope) (ui.SafeHTML, error) {
			return fallbackView.HTML(rq, "fallback "+name)
		},
	}
}

// scriptHashes are the hash sources of csp's script-src, in order.
func scriptHashes(csp string) []string {
	var out []string
	for _, d := range strings.Split(csp, "; ") {
		if rest, ok := strings.CutPrefix(d, "script-src "); ok {
			for _, src := range strings.Fields(rest) {
				if strings.HasPrefix(src, "'sha384-") {
					out = append(out, src)
				}
			}
		}
	}
	return out
}

// An island registered by a feature group joins the import map and the CSP; when
// the group unloads, the next swap's import map and CSP no longer hold its hash,
// its fallback is not drawn, and a page drawn after carries no import map for it,
// while the other island stays (TC-08a, F8).
func TestIslandUnloadRemovesItsHash(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	s := shell.New(shell.WithRoutes(routes), shell.WithTabIDs(func() string { return "tab" }))
	routes.SetLayout(s.Render)
	page := route("test.page", http.MethodGet, "/page", web.Page)
	page.Handle = func(rq *web.Request) web.Response {
		return web.View(fallbackView, "main")
	}
	register(t, r, routes, page)
	stay, gone := testIsland("dsh-stay", "stay"), testIsland("dsh-gone", "gone")
	if _, err := load(t, r, "stays", func(ctx *cordis.Context) error { return s.AddIsland(ctx, stay) }); err != nil {
		t.Fatal(err)
	}
	feature, err := load(t, r, "feature", func(ctx *cordis.Context) error { return s.AddIsland(ctx, gone) })
	if err != nil {
		t.Fatal(err)
	}
	rq := ui.Req{Lang: "en"}
	hash := "'" + gone.Module.Integrity + "'"
	if m := routes.ImportMap(); m.Imports["dsh-gone"] == "" || !strings.Contains(routes.Policy(), hash) {
		t.Fatalf("registered island missing: map %s, policy %s", m.Text(), routes.Policy())
	}
	drawn := s.RenderIsland(context.Background(), rq, "dsh-gone", shell.Scope{}).String()
	if drawn != `<dsh-gone data-island=""><p class="fallback">fallback gone</p></dsh-gone>` {
		t.Errorf("island drawn as %q", drawn)
	}
	body := serve(routes, httptest.NewRequest(http.MethodGet, "/page", nil)).Body.String()
	if !strings.Contains(body, `<script type="importmap">`+routes.ImportMap().Text()+`</script>`) {
		t.Errorf("page does not carry its generation's import map:\n%s", body)
	}

	feature.Dispose()
	m := routes.ImportMap()
	if _, ok := m.Imports["dsh-gone"]; ok || strings.Contains(m.Text(), gone.Module.Integrity) {
		t.Errorf("import map still holds the unloaded island: %s", m.Text())
	}
	if strings.Contains(routes.Policy(), hash) {
		t.Errorf("policy still holds the unloaded island's hash: %s", routes.Policy())
	}
	if !strings.Contains(routes.Policy(), "'"+m.Hash()+"'") || m.Imports["dsh-stay"] != stay.Module.URL {
		t.Errorf("the staying island lost its place: map %s, policy %s", m.Text(), routes.Policy())
	}
	if h := s.RenderIsland(context.Background(), rq, "dsh-gone", shell.Scope{}); h.String() != "" {
		t.Errorf("unloaded island still drawn: %q", h)
	}
	rec := serve(routes, httptest.NewRequest(http.MethodGet, "/page", nil))
	if body := rec.Body.String(); strings.Contains(body, "dsh-gone") || strings.Contains(body, gone.Module.Integrity) ||
		rec.Header().Get(web.HeaderCSP) != routes.Policy() {
		t.Errorf("page after unload still names the island:\n%s", body)
	}
}

// Scripts refuses a script it cannot admit, a module specifier registered twice,
// and an island without a fallback or with a bad tag, leaving the table as it was;
// with no module registered there is no import map and no hash for one.
func TestScriptsRefuse(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	good := testIsland("dsh-one", "one")
	bad := []web.Script{
		{URL: "https://cdn.example/x.js", Integrity: good.Module.Integrity},
		{URL: "/x.js", Integrity: "sha256-abc"},
		{URL: "/x.js", Integrity: good.Module.Integrity, Specifier: "a/b"},
	}
	for _, b := range bad {
		_, err := load(t, r, "bad", func(ctx *cordis.Context) error { _, err := routes.Scripts(ctx, b); return err })
		if !herr.Has(err, web.ReasonInvalid) {
			t.Errorf("%+v: %v", b, err)
		}
	}
	if routes.Policy() != ui.BasePolicy || !routes.ImportMap().Empty() {
		t.Errorf("a refused script changed the table: %s", routes.Policy())
	}
	s := shell.New(shell.WithRoutes(routes))
	if _, err := load(t, r, "one", func(ctx *cordis.Context) error { return s.AddIsland(ctx, good) }); err != nil {
		t.Fatal(err)
	}
	policy := routes.Policy()
	again := testIsland("dsh-one", "other")
	if _, err := load(t, r, "twice", func(ctx *cordis.Context) error {
		_, err := routes.Scripts(ctx, web.Script{Specifier: again.Tag, URL: again.Module.URL, Integrity: again.Module.Integrity})
		return err
	}); !herr.Has(err, web.ReasonTaken) {
		t.Errorf("second dsh-one: %v", err)
	}
	noFallback, badTag := testIsland("dsh-two", "two"), testIsland("Two", "two")
	noFallback.Fallback = nil
	framed := testIsland("dsh-three", "three")
	framed.Policy = web.FramePolicy{"script-src 'unsafe-eval'"}
	for _, is := range []shell.Island{noFallback, badTag, framed} {
		if _, err := load(t, r, "bad island", func(ctx *cordis.Context) error { return s.AddIsland(ctx, is) }); err == nil {
			t.Errorf("island %q admitted", is.Tag)
		}
	}
	if routes.Policy() != policy {
		t.Errorf("a refused registration changed the policy:\n%s\n%s", routes.Policy(), policy)
	}
	if err := shell.New().AddIsland(r, good); err == nil {
		t.Error("an island registered without a route table")
	}
}
