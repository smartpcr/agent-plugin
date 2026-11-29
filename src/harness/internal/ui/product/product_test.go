package product_test

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/brand"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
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

// pages are the bodies the product draws over the tree, in en and zh: the full
// page with ui.shell, ui.theme and ui.brand loaded through their components, a
// framed island's frame document, and each kit icon through its registered view.
func pages(t *testing.T) []string {
	t.Helper()
	q := query.New(memstore.New())
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	root := testkit.Tree(t)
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
	apply("island", func(ctx *cordis.Context) error {
		s, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		return s.AddIsland(ctx, shell.Island{Tag: framedTag,
			Module: shell.Module{URL: "/islands/audit.js", Integrity: ui.Integrity([]byte("export default class extends HTMLElement {}"))},
			Policy: web.FramePolicy{"worker-src blob:"},
			Fallback: func(context.Context, ui.Req, shell.Scope) (ui.SafeHTML, error) {
				return ui.SafeHTML{}, nil
			}})
	}, shell.Key.Name())

	var out []string
	for _, lang := range ui.Langs {
		for _, target := range []string{"/", shell.FramePath(framedTag)} {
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
	t.Logf("embedded tree: %d bytes of %d", size, product.MaxEmbeddedBytes)
	if product.MaxEmbeddedBytes != 2_097_152 {
		t.Errorf("MaxEmbeddedBytes = %d; raising it above 2 MiB needs a recorded reason (DH-ADR-WEBAPP-7)", product.MaxEmbeddedBytes)
	}

	padded := fstest.MapFS{}
	err = fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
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
	pad := make([]byte, product.MaxEmbeddedBytes+1-size)
	padded["pad.bin"] = &fstest.MapFile{Data: pad}
	row := assets.Row{Path: "pad.bin", Hash: assets.Sum(pad), Bytes: int64(len(pad)), Source: "dsh", Version: "1", Licence: "MIT"}
	if got, err := product.Size(padded); err != nil || got != product.MaxEmbeddedBytes+1 {
		t.Fatalf("padded size = %d, %v; want %d", got, err, product.MaxEmbeddedBytes+1)
	}
	err = product.Audit(padded, append(rows, row), append(drawn, row.URL())...)
	if !errors.Is(err, product.ErrOverBudget) || strings.Count(err.Error(), "\n") != 0 {
		t.Errorf("padded tree: %v, want only %v", err, product.ErrOverBudget)
	}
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
			return rows, append(urls(rows, "app.js", "lib/lib.js"), assets.Mount+"0123456789abcdef-gone.js")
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
		{"external URL", "app.js names an external URL", func(tree fstest.MapFS, rows []assets.Row) ([]assets.Row, []string) {
			tree["app.js"] = &fstest.MapFile{Data: []byte("fetch('https://example.com/x');\n")}
			rows = rowsOf(t, tree)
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

// An SVG's namespace declaration is a name, not an address, so it passes.
func TestNamespaceIsNotAnExternalURL(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"></svg>`)
	tree := fstest.MapFS{"a.svg": {Data: svg}}
	rows := rowsOf(t, tree)
	if err := product.Audit(tree, rows, rows[0].URL()); err != nil {
		t.Error(err)
	}
	tree["a.svg"] = &fstest.MapFile{Data: append(svg, []byte(`<!-- see http://example.com -->`)...)}
	rows = rowsOf(t, tree)
	if err := product.Audit(tree, rows, rows[0].URL()); err == nil || !strings.Contains(err.Error(), "external URL") {
		t.Errorf("an SVG naming http://example.com: %v", err)
	}
}
