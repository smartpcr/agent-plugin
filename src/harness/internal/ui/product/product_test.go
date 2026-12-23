package product_test

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/brand"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
)

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return context.Background() }
func (owner) FormToken() string           { return "form-p1" }

func provided[T any](_ T, err error) error { return err }

// framedTag is the framed island the audit registers so the frame document,
// which loads the frame loader, is drawn.
const framedTag = "dsh-audit"

// auditSession is the session the audit opens, so the session page, where the
// transcript and its approvals are drawn, is audited as well as the home page.
const auditSession = "s1"

// seedSession creates auditSession in st with one user and one assistant
// message, so its page draws a transcript.
func seedSession(t *testing.T, root *cordis.Context, st *memstore.Store) {
	t.Helper()
	ctx := context.Background()
	h, err := session.NewService(root, st, session.Config{}).Create(ctx, nil,
		session.CreateOptions{Header: session.Header{ID: auditSession, Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	for _, draft := range []func() (event.Draft, error){
		func() (event.Draft, error) {
			m, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hello"))
			if err != nil {
				return event.Draft{}, err
			}
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
		},
		func() (event.Draft, error) {
			m, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.TextBlock("hi"))
			if err != nil {
				return event.Draft{}, err
			}
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
		},
	} {
		d, err := draft()
		if err == nil {
			_, err = h.Append(ctx, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

// pages are the bodies the product draws over the tree, in en and zh: every
// web.Page route (home and a seeded session's page, with its transcript) with
// ui.shell, ui.theme and ui.brand loaded through their components, a framed
// island's frame document, and each kit icon through its registered view.
func pages(t *testing.T) []string {
	t.Helper()
	st := memstore.New()
	q := query.New(st)
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	root := testkit.Tree(t)
	seedSession(t, root, st)
	apply := func(name string, fn func(*cordis.Context) error, inject ...string) {
		t.Helper()
		f, err := root.Apply(name, fn, inject...)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	use := func(c *cordis.Component, cfg any) {
		t.Helper()
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	apply("deps", func(ctx *cordis.Context) error {
		for _, err := range []error{
			provided(web.Key.Provide(ctx, routes)),
			provided(access.Key.Provide(ctx, access.NewService(ctx))),
			provided(stream.Key.Provide(ctx, stream.New())),
			provided(prefs.Key.Provide(ctx, prefs.NewMemory())),
		} {
			if err != nil {
				return err
			}
		}
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	})
	use(shell.Component, cordis.None{})
	use(theme.Component, theme.Config{})
	use(brand.Component, brand.Config{})
	// The keyboard commands and the kit's keyboard islands, which the web
	// profile mounts: their modules are in the page's import map.
	use(keys.Component, cordis.None{})
	use(menu.Component, cordis.None{})
	apply("island", func(ctx *cordis.Context) error {
		s, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		// The dictation island, which x.voice-input registers.
		if err := s.AddIsland(ctx, voiceinput.Island()); err != nil {
			return err
		}
		// The island borrows a tree file as its module, so the frame document it
		// draws loads only manifest files, as a product island's must.
		return s.AddIsland(ctx, shell.Island{Tag: framedTag, Module: shell.AssetModule(assets.Frame),
			Policy: web.FramePolicy{"worker-src blob:"},
			Fallback: func(context.Context, ui.Req, shell.Scope) (ui.SafeHTML, error) {
				return ui.SafeHTML{}, nil
			}})
	}, shell.Key.Name())

	var out []string
	for _, lang := range ui.Langs {
		for _, target := range []string{"/", "/sessions/" + auditSession, shell.FramePath(framedTag)} {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set("Accept-Language", lang)
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s (%s) = %d %s", target, lang, rec.Code, rec.Body)
			}
			out = append(out, rec.Body.String())
		}
		for _, icon := range kit.Icons() {
			h, err := kit.Views.Icon.HTML(ui.Req{Lang: lang}, icon)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, h.String())
		}
	}
	return out
}

// The embedded tree as the product draws it: every file has one manifest row
// with its hash, source, version and licence; every file is loaded by a page or
// is a vendored file's licence; no body names another origin or a source map;
// and its total size is within product.MaxEmbeddedBytes. A copy padded one byte
// over the budget fails the same audit for its size alone (TC-14a).
//
//dsh:test DH-T-WEBAPP-3
func TestEmbeddedTreeIsCompleteAndUnderBudget(t *testing.T) {
	tree, rows, drawn := assets.Files(), assets.Manifest(), pages(t)
	if err := product.Audit(tree, rows, drawn...); err != nil {
		t.Fatal(err)
	}
	size, err := product.Size(tree)
	if err != nil {
		t.Fatal(err)
	}
	m, err := product.ManifestBytes(rows)
	if err != nil {
		t.Fatal(err)
	}
	totals, err := product.Measure(tree, rows)
	if err != nil || totals.Files != size || totals.Manifest != m || totals.Total() != size+m {
		t.Fatalf("Measure = %+v, %v; want files %d and manifest %d", totals, err, size, m)
	}
	t.Logf("embedded tree: files %d bytes, manifest %d bytes, %d of %d", totals.Files, totals.Manifest, totals.Total(), product.MaxEmbeddedBytes)
	if product.MaxEmbeddedBytes != 2_097_152 {
		t.Errorf("MaxEmbeddedBytes = %d; raising it above 2 MiB needs a recorded reason (DH-ADR-WEBAPP-7)", product.MaxEmbeddedBytes)
	}

	// At the budget the padded copy passes; one byte over, it fails for its
	// size alone, the manifest's own bytes counted.
	for _, total := range []int64{product.MaxEmbeddedBytes, product.MaxEmbeddedBytes + 1} {
		padded, all, loads := padTo(t, tree, rows, total)
		err = product.Audit(padded, all, append(drawn, loads)...)
		switch {
		case total <= product.MaxEmbeddedBytes && err != nil:
			t.Errorf("padded to %d: %v", total, err)
		case total > product.MaxEmbeddedBytes && (!errors.Is(err, product.ErrOverBudget) || strings.Count(err.Error(), "\n") != 0):
			t.Errorf("padded to %d: %v, want only %v", total, err, product.ErrOverBudget)
		}
	}
}

// padTo copies tree with a pad.bin and its row sized so the files and the
// manifest total exactly total bytes, and a page body that loads pad.bin.
func padTo(t *testing.T, tree fs.FS, rows []assets.Row, total int64) (fstest.MapFS, []assets.Row, string) {
	t.Helper()
	padded := fstest.MapFS{}
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(tree, p)
		padded[p] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	size, err := product.Size(tree)
	if err != nil {
		t.Fatal(err)
	}
	// The pad's row holds its length, so its length and the manifest's settle
	// together.
	var n int64
	for range 8 {
		pad := make([]byte, n)
		all := append(append([]assets.Row(nil), rows...),
			assets.Row{Path: "pad.bin", Hash: assets.Sum(pad), Bytes: n, Source: "dsh", Version: "1", Licence: "MIT"})
		m, err := product.ManifestBytes(all)
		if err != nil {
			t.Fatal(err)
		}
		if size+n+m == total {
			padded["pad.bin"] = &fstest.MapFile{Data: pad}
			return padded, all, `<link rel="preload" href="` + all[len(all)-1].URL() + `">`
		}
		n = total - size - m
	}
	t.Fatalf("no pad reaches %d bytes", total)
	return nil, nil, ""
}

//go:embed testdata/stray
var stray embed.FS

// rowsOf are first-party manifest rows matching every file of tree.
func rowsOf(t *testing.T, tree fs.FS) []assets.Row {
	t.Helper()
	var rows []assets.Row
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(tree, p)
		rows = append(rows, assets.Row{Path: p, Hash: assets.Sum(b), Bytes: int64(len(b)), Source: "dsh", Version: "1", Licence: "MIT"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// A fixture tree whose extra.js has a manifest row but no page loads it fails
// the audit naming extra.js, and only it (TC-14a).
//
//dsh:test DH-T-WEBAPP-3
func TestStrayAssetFails(t *testing.T) {
	tree, err := fs.Sub(stray, "testdata/stray")
	if err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, tree)
	var page, extra string
	for _, r := range rows {
		switch r.Path {
		case "page.js":
			page = `<script src="` + r.URL() + `"></script>`
		case "extra.js":
			extra = `<script src="` + r.URL() + `"></script>`
		}
	}
	err = product.Audit(tree, rows, page)
	if err == nil || !strings.Contains(err.Error(), "extra.js") || strings.Contains(err.Error(), "page.js") {
		t.Fatalf("audit = %v, want a failure naming extra.js alone", err)
	}
	if err := product.Audit(tree, rows, page, extra); err != nil {
		t.Errorf("with extra.js loaded too: %v", err)
	}
	// extra.js named where no browser loads it is still unreferenced: in a
	// comment, in text, in a script's body and as a link to navigate to.
	u := strings.TrimSuffix(strings.TrimPrefix(extra, `<script src="`), `"></script>`)
	for _, named := range []string{"<!-- " + extra + " -->", "<p>" + u + "</p>", "<script>const u = '" + u + "';</script>", `<a href="` + u + `">x</a>`} {
		err := product.Audit(tree, rows, page, named)
		if err == nil || !strings.Contains(err.Error(), "extra.js is embedded but no page") {
			t.Errorf("extra.js only named in %s: audit = %v, want it unreferenced", named, err)
		}
	}
}

// An icon is referenced when a web app manifest a page links lists it by its
// served name; a manifest listing an address no row names fails.
//
//dsh:test DH-T-WEBAPP-7
func TestManifestIconsAreReferenced(t *testing.T) {
	icon := []byte("png")
	iconRow := assets.Row{Path: "i.png", Hash: assets.Sum(icon), Bytes: int64(len(icon)), Source: "dsh", Version: "1", Licence: "MIT"}
	served := strings.TrimPrefix(iconRow.URL(), assets.Mount)
	for _, c := range []struct{ src, want string }{{served, ""}, {"missing.png", "loads missing.png, which no manifest row names"}} {
		m := []byte(`{"icons":[{"src":"` + c.src + `"}]}`)
		tree := fstest.MapFS{"i.png": {Data: icon}, "app.webmanifest": {Data: m}}
		mRow := assets.Row{Path: "app.webmanifest", Hash: assets.Sum(m), Bytes: int64(len(m)), Source: "dsh", Version: "1", Licence: "MIT"}
		err := product.Audit(tree, []assets.Row{mRow, iconRow}, `<link rel="manifest" href="`+mRow.URL()+`">`)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("icon %s: audit = %v, want %q", c.src, err, c.want)
		}
	}
}

// Loads reads what a browser or the island loaders fetch: the load attributes,
// whatever their spelling, and import map addresses; never text, comments or
// navigation.
func TestLoads(t *testing.T) {
	page := `<!doctype html><html><head>
<link rel="stylesheet" href="/a.css"><link rel="icon" href="/i.svg">
<script type="importmap">{"imports":{"x":"/m/x.js"},"scopes":{"/s/":{"y":"/m/y.js"}}}</script>
<script src="/b.js" defer></script><!-- <script src="/hidden.js"></script> --></head>
<body><a href="/nav">n</a><form action="/post"></form><div hx-get="/route" data-frame="/ui/frames/x"></div>
<img src="/c.png" srcset="/c1.png 1x, /c2.png 2x"><svg><use href="/s.svg#g"></use><use xlink:href="/t.svg#h"></use></svg>
<dsh-x data-module="/d.js" data-stylesheet="/d.css"></dsh-x><script>fetch("/inline.js")</script>
<p>/assets/0123456789abcdef-text.js</p></body></html>`
	got, err := product.Loads(page)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/a.css", "/i.svg", "/m/x.js", "/m/y.js", "/b.js", "/c.png", "/c1.png", "/c2.png", "/s.svg#g", "/t.svg#h", "/d.js", "/d.css"}
	if !slices.Equal(got, want) {
		t.Errorf("Loads = %q\nwant    %q", got, want)
	}
}

// Each other rule fails on its own: a page loading a file with no row, a
// vendored file without its licence, an external address, a source map, a
// changed file, a file without a row and a row without a licence.
func TestAuditRefuses(t *testing.T) {
	js := []byte("document.title = 'x';\n")
	lib := []byte("lib\n")
	licence := []byte("licence text\n")
	ok := func() (fstest.MapFS, []assets.Row) {
		tree := fstest.MapFS{"app.js": {Data: js}, "lib/lib.js": {Data: lib}, "lib/LICENSE": {Data: licence}}
		rows := rowsOf(t, tree)
		for i := range rows {
			if strings.HasPrefix(rows[i].Path, "lib/") {
				rows[i].Source = "upstream lib 1.0"
			}
		}
		return tree, rows
	}
	urls := func(rows []assets.Row, paths ...string) []string {
		var out []string
		for _, r := range rows {
			for _, p := range paths {
				if r.Path == p {
					out = append(out, `<script src="`+r.URL()+`"></script>`)
				}
			}
		}
		return out
	}
	tree, rows := ok()
	if err := product.Audit(tree, rows, urls(rows, "app.js", "lib/lib.js")...); err != nil {
		t.Fatalf("valid fixture: %v", err)
	}
	cases := []struct {
		name, want string
		edit       func(fstest.MapFS, []assets.Row) ([]assets.Row, []string)
	}{
		{"unknown asset", "no manifest row names", func(_ fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			return rows, append(urls(rows, "app.js", "lib/lib.js"), `<script src="`+assets.Mount+`0123456789abcdef-gone.js"></script>`)
		}},
		{"unhashed asset name", "a page loads /assets/app.js,", func(_ fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			return rows, append(urls(rows, "app.js", "lib/lib.js"), `<script src="/assets/app.js"></script>`)
		}},
		{"malformed hash", "which no manifest row names", func(_ fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			bad := strings.ToUpper(strings.TrimPrefix(rows[0].URL(), assets.Mount)[:16]) + "-app.js"
			return rows, append(urls(rows, "app.js", "lib/lib.js"), `<link rel="modulepreload" href="`+assets.Mount+bad+`">`)
		}},
		{"module outside the tree", "a page loads /islands/x.js,", func(_ fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			return rows, append(urls(rows, "app.js", "lib/lib.js"), `<dsh-x data-island data-module="/islands/x.js"></dsh-x>`)
		}},
		{"another origin", "a page loads https://cdn.example/x.js,", func(_ fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			return rows, append(urls(rows, "app.js", "lib/lib.js"), `<script src="https://cdn.example/x.js"></script>`)
		}},
		{"import map outside the tree", "a page loads /m/x.js,", func(_ fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			return rows, append(urls(rows, "app.js", "lib/lib.js"), `<script type="importmap">{"imports":{"x":"/m/x.js"}}</script>`)
		}},
		{"no licence", "vendored lib/lib.js has no licence", func(tree fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			delete(tree, "lib/LICENSE")
			var kept []assets.Row
			for _, r := range rows {
				if r.Path != "lib/LICENSE" {
					kept = append(kept, r)
				}
			}
			return kept, urls(kept, "app.js", "lib/lib.js")
		}},
		{"external URL", "app.js names an external URL", func(tree fstest.MapFS, _ []assets.Row) ([]assets.Row, []string) {
			tree["app.js"] = &fstest.MapFile{Data: []byte("fetch('https://example.com/x');\n")}
			rows := rowsOf(t, tree)
			for i := range rows {
				if strings.HasPrefix(rows[i].Path, "lib/") {
					rows[i].Source = "upstream lib 1.0"
				}
			}
			return rows, urls(rows, "app.js", "lib/lib.js")
		}},
		{"source map", "app.js.map is or names a source map", func(tree fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			tree["app.js.map"] = &fstest.MapFile{Data: []byte("{}")}
			rows = append(rows, assets.Row{Path: "app.js.map", Hash: assets.Sum([]byte("{}")), Bytes: 2, Source: "dsh", Version: "1", Licence: "MIT"})
			return rows, urls(rows, "app.js", "lib/lib.js", "app.js.map")
		}},
		{"changed file", "app.js differs from its manifest row", func(tree fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			tree["app.js"] = &fstest.MapFile{Data: []byte("document.title = 'y';\n")}
			return rows, urls(rows, "app.js", "lib/lib.js")
		}},
		{"no row", "extra.css has no manifest row", func(tree fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			tree["extra.css"] = &fstest.MapFile{Data: []byte("p{}")}
			return rows, urls(rows, "app.js", "lib/lib.js")
		}},
		{"no licence named", "app.js's manifest row has no source, version or licence", func(_ fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			for i := range rows {
				if rows[i].Path == "app.js" {
					rows[i].Licence = ""
				}
			}
			return rows, urls(rows, "app.js", "lib/lib.js")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tree, rows := ok()
			rows, drawn := c.edit(tree, rows)
			err := product.Audit(tree, rows, drawn...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("audit = %v, want %q", err, c.want)
			}
		})
	}
}

// The SVG, XLink and XHTML namespace declarations are the only http:// a body
// may hold; any other http:// or https://, a namespace name used anywhere but
// in an xmlns declaration included, fails.
func TestOnlyNamespaceDeclarationsMayNameHTTP(t *testing.T) {
	audit := func(body string) error {
		tree := fstest.MapFS{"a.svg": {Data: []byte(body)}}
		rows := rowsOf(t, tree)
		return product.Audit(tree, rows, `<img src="`+rows[0].URL()+`">`)
	}
	for _, ok := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
		`<svg xmlns='http://www.w3.org/2000/svg' xmlns:xlink="http://www.w3.org/1999/xlink"></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><foreignObject><div xmlns="http://www.w3.org/1999/xhtml"></div></foreignObject></svg>`,
		`<svg xmlns:h = "http://www.w3.org/1999/xhtml"></svg>`,
		`<svg xmlns="http&#58;//www.w3.org/2000/svg"></svg>`,
	} {
		if err := audit(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"><!-- see http://example.com --></svg>`,
		`<svg xmlns="http://example.com/ns"></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svgx"></svg>`,
		`<svg xmlns="https://www.w3.org/2000/svg"></svg>`,
		`<svg><a href="http://www.w3.org/1999/xlink">x</a></svg>`,
		`<svg data-ns="http://www.w3.org/2000/svg"></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" data-xmlns="http://www.w3.org/2000/svg"></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" data-xmlns:x="http://www.w3.org/1999/xlink"></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><!-- xmlns="http://www.w3.org/2000/svg" --></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><text>xmlns="http://www.w3.org/1999/xhtml"</text></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><![CDATA[ xmlns:h="http://www.w3.org/1999/xhtml" ]]></svg>`,
		`<?pi xmlns="http://www.w3.org/2000/svg"?><svg xmlns="http://www.w3.org/2000/svg"></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><text>http&#58;//example.com</text></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"`,
	} {
		if err := audit(bad); err == nil || !strings.Contains(err.Error(), "a.svg names an external URL") {
			t.Errorf("%s: audit = %v, want an external URL", bad, err)
		}
	}
	tree := fstest.MapFS{"a.js": {Data: []byte(`// xmlns="http://www.w3.org/2000/svg"`)}}
	rows := rowsOf(t, tree)
	if err := product.Audit(tree, rows, `<script src="`+rows[0].URL()+`"></script>`); err == nil || !strings.Contains(err.Error(), "a.js names an external URL") {
		t.Errorf("a.js: audit = %v, want an external URL", err)
	}
}
