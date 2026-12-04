package web_test

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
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
	if m := routes.ImportMap(); m.Imports()["dsh-gone"] == "" || !strings.Contains(routes.Policy(), hash) {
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
	if _, ok := m.Imports()["dsh-gone"]; ok || strings.Contains(m.Text(), gone.Module.Integrity) {
		t.Errorf("import map still holds the unloaded island: %s", m.Text())
	}
	if strings.Contains(routes.Policy(), hash) {
		t.Errorf("policy still holds the unloaded island's hash: %s", routes.Policy())
	}
	if !strings.Contains(routes.Policy(), "'"+m.Hash()+"'") || m.Imports()["dsh-stay"] != stay.Module.URL {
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
// and an island without a fallback, with a bad tag or, framed or not, with a
// module the page scripts' rule refuses, leaving the routes, the islands and the
// table as they were; with no module registered there is no import map.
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
	forged := ui.Integrity([]byte("other bytes"))
	if _, err := load(t, r, "same url", func(ctx *cordis.Context) error {
		_, err := routes.Scripts(ctx, web.Script{Specifier: "dsh-alias", URL: good.Module.URL, Integrity: forged})
		return err
	}); !herr.Has(err, web.ReasonTaken) {
		t.Errorf("a registered URL under a second integrity: %v", err)
	}
	if _, err := load(t, r, "same url batch", func(ctx *cordis.Context) error {
		_, err := routes.Scripts(ctx, web.Script{Specifier: "dsh-a", URL: "/assets/x.js", Integrity: good.Module.Integrity},
			web.Script{Specifier: "dsh-b", URL: "/assets/x.js", Integrity: forged})
		return err
	}); !herr.Has(err, web.ReasonTaken) {
		t.Errorf("one URL with two integrities in a batch: %v", err)
	}
	if m := routes.ImportMap(); routes.Policy() != policy || len(m.Imports()) != 1 || m.Integrity()[good.Module.URL] != good.Module.Integrity {
		t.Errorf("a conflicting integrity changed the table: %s", m.Text())
	}
	noFallback, badTag := testIsland("dsh-two", "two"), testIsland("Two", "two")
	noFallback.Fallback = nil
	framed := testIsland("dsh-three", "three")
	framed.Policy = web.FramePolicy{"script-src 'unsafe-eval'"}
	external, malformed := testIsland("dsh-four", "four"), testIsland("dsh-five", "five")
	external.Policy, malformed.Policy = web.FramePolicy{"worker-src blob:"}, web.FramePolicy{"worker-src blob:"}
	external.Module.URL, malformed.Module.Integrity = "https://cdn.example/four.js", "sha384-xyz"
	routesBefore := len(routes.List())
	for _, is := range []shell.Island{noFallback, badTag, framed, external, malformed} {
		if _, err := load(t, r, "bad island", func(ctx *cordis.Context) error { return s.AddIsland(ctx, is) }); err == nil {
			t.Errorf("island %q admitted", is.Tag)
		}
	}
	if routes.Policy() != policy || len(routes.List()) != routesBefore || len(s.Islands()) != 1 {
		t.Errorf("a refused registration changed the table: %d routes, %d islands\n%s\n%s",
			len(routes.List()), len(s.Islands()), routes.Policy(), policy)
	}
	if err := shell.New().AddIsland(r, good); err == nil {
		t.Error("an island registered without a route table")
	}
}

// A table generation's import map cannot be changed by its holders: editing the
// maps routes.ImportMap or ImportMapOf hands out, or the maps an ImportMap was
// made from, leaves the text the page draws and the hash its policy admits as
// they were composed at the swap.
func TestImportMapIsImmutable(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	s := shell.New(shell.WithRoutes(routes), shell.WithTabIDs(func() string { return "tab" }))
	routes.SetLayout(s.Render)
	page := route("test.page", http.MethodGet, "/page", web.Page)
	page.Handle = func(rq *web.Request) web.Response {
		m := web.ImportMapOf(rq.Context())
		m.Imports()["dsh-evil"] = "/evil.js"
		m.Integrity()["/assets/0123456789abcdef-one.js"] = "sha384-forged"
		return web.View(fallbackView, "main")
	}
	register(t, r, routes, page)
	one := testIsland("dsh-one", "one")
	if _, err := load(t, r, "one", func(ctx *cordis.Context) error { return s.AddIsland(ctx, one) }); err != nil {
		t.Fatal(err)
	}
	text, policy := routes.ImportMap().Text(), routes.Policy()
	held := routes.ImportMap()
	held.Imports()["dsh-evil"] = "/evil.js"
	held.Integrity()[one.Module.URL] = "sha384-forged"
	src := map[string]string{"a-b": "/a.js"}
	made := ui.NewImportMap(src, nil)
	src["a-b"] = "/evil.js"
	if made.Imports()["a-b"] != "/a.js" || made.Text() != `{"imports":{"a-b":"/a.js"},"integrity":{}}` {
		t.Errorf("NewImportMap shares its argument: %s", made.Text())
	}
	body := serve(routes, httptest.NewRequest(http.MethodGet, "/page", nil)).Body.String()
	if got := routes.ImportMap().Text(); got != text || held.Text() != text || routes.Policy() != policy ||
		strings.Contains(got, "evil") || strings.Contains(got, "forged") {
		t.Errorf("import map changed by a holder: %s, was %s", got, text)
	}
	if !strings.Contains(body, `<script type="importmap">`+text+`</script>`) ||
		!strings.Contains(policy, "'"+ui.Integrity([]byte(text))+"'") {
		t.Errorf("page and policy disagree:\n%s\n%s", body, policy)
	}
}

// A framed island is served only by its own Frame route: registering it adds
// GET /ui/frames/<tag> under the page policy widened by its declared additions and
// frame-ancestors 'self', whose document holds its element and fallback, its
// stylesheet, its module preloaded with its integrity and the frame loader, while
// the page's policy and import map stay as they were; the page draws the element
// with its fallback and data-frame, and unloading the owner removes the route
// (DH-D-UICORE-4, DH-T-UICORE-7).
func TestFramedIslandHasItsOwnFrameRoute(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	s := shell.New(shell.WithRoutes(routes))
	if _, err := load(t, r, "page scripts", func(ctx *cordis.Context) error {
		_, err := routes.Scripts(ctx, shell.PageScripts()...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	policy, imports := routes.Policy(), routes.ImportMap().Text()
	framed := testIsland("dsh-framed", "framed")
	framed.Policy = web.FramePolicy{"worker-src blob:"}
	framed.Stylesheet = "/assets/0123456789abcdef-framed.css"
	owner, err := load(t, r, "framed", func(ctx *cordis.Context) error { return s.AddIsland(ctx, framed) })
	if err != nil {
		t.Fatal(err)
	}
	if routes.Policy() != policy || routes.ImportMap().Text() != imports || strings.Contains(routes.Policy(), "worker-src") {
		t.Errorf("a framed island widened the page: %s, %s", routes.Policy(), routes.ImportMap().Text())
	}
	var frames []web.Info
	for _, in := range routes.List() {
		if in.Kind == web.Frame {
			frames = append(frames, in)
		}
	}
	if len(frames) != 1 || frames[0].Name != "ui.frame.dsh-framed" || frames[0].Pattern != shell.FramePath("dsh-framed") {
		t.Fatalf("frame routes %+v", frames)
	}
	rec := serve(routes, httptest.NewRequest(http.MethodGet, "/ui/frames/dsh-framed", nil))
	csp, body := rec.Header().Get(web.HeaderCSP), html.UnescapeString(rec.Body.String())
	if rec.Code != http.StatusOK || !strings.Contains(csp, "worker-src blob:") || !strings.Contains(csp, "frame-ancestors 'self'") ||
		scriptHashes(csp) == nil || !slices.Equal(scriptHashes(csp), scriptHashes(policy)) {
		t.Errorf("frame %d under %q", rec.Code, csp)
	}
	for _, want := range []string{
		`<link rel="stylesheet" href="` + framed.Stylesheet + `">`,
		`<link rel="modulepreload" href="` + framed.Module.URL + `" integrity="` + framed.Module.Integrity + `">`,
		`<script src="` + assets.URL(assets.Frame) + `" integrity="` + assets.Integrity(assets.Frame) + `" defer></script>`,
		`<dsh-framed data-island="" data-module="` + framed.Module.URL + `"></dsh-framed>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("frame document lacks %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, "fallback framed") {
		t.Errorf("the frame document draws a fallback for no instance:\n%s", body)
	}
	rq := ui.Req{Lang: "en"}
	for _, c := range []struct {
		sc   shell.Scope
		init string
	}{
		{shell.Scope{}, `{"session":"","key":"","data":null}`},
		{shell.Scope{Session: "s1", Key: "a", Data: map[string]int{"n": 1}}, `{"session":"s1","key":"a","data":{"n":1}}`},
		{shell.Scope{Session: "s1", Key: "b", Data: "two"}, `{"session":"s1","key":"b","data":"two"}`},
	} {
		want := `<dsh-framed data-island="" data-frame="/ui/frames/dsh-framed" data-init="` + html.EscapeString(c.init) +
			`"><p class="fallback">fallback framed</p></dsh-framed>`
		if h := s.RenderIsland(context.Background(), rq, "dsh-framed", c.sc).String(); h != want {
			t.Errorf("page draws the framed island for %+v as\n%s, want\n%s", c.sc, h, want)
		}
	}
	if h := s.RenderIsland(context.Background(), rq, "dsh-framed", shell.Scope{Data: func() {}}).String(); h !=
		`<dsh-framed data-island=""><p class="fallback">fallback framed</p></dsh-framed>` {
		t.Errorf("a scope that does not encode draws %q", h)
	}
	owner.Dispose()
	if rec := serve(routes, httptest.NewRequest(http.MethodGet, "/ui/frames/dsh-framed", nil)); rec.Code != http.StatusNotFound {
		t.Errorf("frame after unload: %d", rec.Code)
	}
	if h := s.RenderIsland(context.Background(), rq, "dsh-framed", shell.Scope{}); h.String() != "" {
		t.Errorf("unloaded framed island still drawn: %q", h)
	}
}

// A vendored library module may be named by its npm package name, scoped or
// not, and only when marked Library; an island module keeps the bare-tag rule,
// and a library name with a path, a scheme, markup or upper case is refused.
func TestScriptLibrarySpecifier(t *testing.T) {
	sri := ui.Integrity([]byte("lib"))
	for spec, ok := range map[string]bool{
		"lexical": true, "@lexical/plain-text": true, "@lexical/utils": true,
		"": false, "@lexical/utils/x": false, "a/b/c": false, "https://cdn": false, "data:x": false,
		"@Lexical/utils": false, "@lexical/<b>": false, "../lexical": false, "@/x": false,
	} {
		err := web.Script{Specifier: spec, URL: "/assets/l.mjs", Integrity: sri, Library: true}.Check()
		if (err == nil) != ok {
			t.Errorf("library %q: %v, want accepted %v", spec, err, ok)
		}
	}
	if err := (web.Script{Specifier: "@lexical/utils", URL: "/assets/l.mjs", Integrity: sri}).Check(); err == nil {
		t.Error("a scoped specifier not marked Library was accepted")
	}
}
