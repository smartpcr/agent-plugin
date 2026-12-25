package brand_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/brand"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// iconRef is a literal glyph-sprite id anywhere in the ui tree's sources.
var iconRef = regexp.MustCompile(`dsh-icon-[a-z0-9-]+`)

// TC-14a: every icon the kit references is a symbol of the glyph sprite and
// every glyph is referenced; the brand's mark is the artwork sprite's one
// symbol; no id is in two sprites, and each sprite is a manifest row with its
// source and licence.
//
//dsh:test DH-T-UIKIT-18
func TestEveryIconIsInTheSprite(t *testing.T) {
	glyphs, err := assets.Symbols(assets.Glyphs)
	if err != nil {
		t.Fatal(err)
	}
	var kitIcons []string
	for _, i := range kit.Icons() {
		kitIcons = append(kitIcons, string(i))
	}
	slices.Sort(kitIcons)
	if sorted := slices.Sorted(slices.Values(glyphs)); !slices.Equal(kitIcons, sorted) {
		t.Errorf("kit icons %v, glyph sprite %v: want the same set", kitIcons, sorted)
	}

	// A literal id written outside kit.Icons (a template, a script) is a reference too.
	err = filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".svg") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, id := range iconRef.FindAllString(string(b), -1) {
			if !slices.Contains(glyphs, id) {
				t.Errorf("%s references %q, which the glyph sprite lacks", p, id)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	art, err := assets.Symbols(assets.Artwork)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{brand.Default().Mark}; !slices.Equal(art, want) {
		t.Errorf("artwork sprite %v, want exactly the referenced marks %v", art, want)
	}
	if dup := slices.ContainsFunc(art, func(id string) bool { return slices.Contains(glyphs, id) }); dup {
		t.Errorf("an id is in both sprites: %v, %v", glyphs, art)
	}

	rows := assets.Manifest()
	for _, p := range append(slices.Clone(assets.Sprites), assets.Favicon, assets.FaviconDark) {
		i := slices.IndexFunc(rows, func(r assets.Row) bool { return r.Path == p })
		if i < 0 {
			t.Errorf("%s has no manifest row", p)
			continue
		}
		if rows[i].Source == "" || rows[i].Licence == "" {
			t.Errorf("%s: manifest row %+v lacks its source or licence", p, rows[i])
		}
	}
}

// TC-08g: the header shows the name dsh and the neutral mark, a link home named
// in the request's language.
//
//dsh:test DH-T-UIKIT-18
func TestHeaderShowsTheProductName(t *testing.T) {
	var b strings.Builder
	for _, lang := range []string{"en", "zh"} {
		h, err := brand.Header(ui.Req{Lang: lang}, brand.Default())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(h.String(), `<span class="brand-name">dsh</span>`) || !strings.Contains(h.String(), "#mark-default") {
			t.Errorf("%s header %q lacks the name dsh or the neutral mark", lang, h)
		}
		b.WriteString("== " + lang + " ==\n" + h.String() + "\n")
	}
	golden.Assert(t, "header", b.String())
}

// A share viewer, whom the home page refuses, gets the name and mark without the
// link; the owner keeps it.
func TestHeaderLinksHomeOnlyForWhoMayOpenIt(t *testing.T) {
	for _, c := range []struct {
		name string
		p    access.Principal
		link bool
	}{{"owner", access.OwnerPrincipal(), true}, {"share viewer", access.Principal{Kind: access.KindShareViewer, ID: "s1"}, false}} {
		h, err := brand.Header(ui.Req{Lang: "en", Principal: ui.Principal{Kind: c.p.Kind, ID: c.p.ID}}, brand.Default())
		if err != nil {
			t.Fatal(err)
		}
		got := h.String()
		if !strings.Contains(got, `<span class="brand-name">dsh</span>`) || !strings.Contains(got, "#mark-default") {
			t.Errorf("%s: %q lacks the name or the mark", c.name, got)
		}
		if strings.Contains(got, "<a") != c.link || strings.Contains(got, `href="/"`) != c.link || strings.Contains(got, "aria-label") != c.link {
			t.Errorf("%s: %q, want a link home %t", c.name, got, c.link)
		}
	}
}

// The name and mark are configuration over the defaults; a blank, over-long or
// control-character name and a mark the artwork sprite lacks are refused.
//
//dsh:test DH-T-UIKIT-19
func TestConfigOverridesAndRefuses(t *testing.T) {
	if id, err := brand.New(brand.Config{}); err != nil || id != brand.Default() {
		t.Errorf("zero config = %+v, %v; want the defaults", id, err)
	}
	if id, err := brand.New(brand.Config{Name: "acme"}); err != nil || id.Name != "acme" || id.Mark != brand.DefaultMark {
		t.Errorf("name override = %+v, %v", id, err)
	}
	for _, cfg := range []brand.Config{{Name: "   "}, {Name: strings.Repeat("x", brand.MaxName+1)}, {Name: "a\nb"}, {Mark: "fish-logo"}, {Mark: string(kit.IconClose)}} {
		if _, err := brand.New(cfg); err == nil {
			t.Errorf("%+v was admitted", cfg)
		}
	}
	if _, err := brand.Header(ui.Req{}, brand.Identity{Name: "dsh", Mark: "nope"}); err == nil {
		t.Error("Header drew a mark the sprite lacks")
	}
}

// No upstream brand ships (NG-M3-4): the embedded assets and the catalogue carry
// neither upstream's product name nor its logo.
//
//dsh:test DH-T-UIKIT-19
func TestNoUpstreamBrand(t *testing.T) {
	deny := []string{"deepseek", "fishlogo", "fish-logo"}
	check := func(where, s string) {
		for _, d := range deny {
			if strings.Contains(strings.ToLower(s), d) {
				t.Errorf("%s carries %q", where, d)
			}
		}
	}
	for _, r := range assets.Manifest() {
		b, err := fs.ReadFile(assets.Files(), r.Path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(r.Path, ".svg") {
			check(r.Path, string(b))
		}
		check(r.Path+" source", r.Source)
	}
	for _, lang := range []string{"en", "zh"} {
		for k, v := range msg.Table(lang) {
			check(lang+" "+string(k), v)
		}
	}
}

// Component provides the identity and places the mark in #header and the
// favicon set in <head>.
//
//dsh:test DH-T-UIKIT-18
func TestComponentContributes(t *testing.T) {
	root, s := testkit.Tree(t), shell.New()
	f, err := root.Apply("shell", func(c *cordis.Context) error {
		for _, r := range []shell.Region{{Name: shell.RegionHead, Kind: shell.List}, {Name: shell.RegionHeader, Kind: shell.List}} {
			if err := s.Declare(c, r); err != nil {
				return err
			}
		}
		_, err := shell.Key.Provide(c, s)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	b, err := root.Apply("brand", func(c *cordis.Context) error {
		u, err := c.Use(brand.Component, brand.Config{Name: "acme"})
		if err != nil {
			return err
		}
		return u.Wait()
	})
	if err != nil || b.Wait() != nil {
		t.Fatal(err, b.Wait())
	}
	rq := ui.Req{Lang: "en"}
	header := s.RenderRegion(context.Background(), rq, shell.RegionHeader, shell.Scope{}, ui.SafeHTML{}).String()
	if !strings.Contains(header, `<span class="brand-name">acme</span>`) || !strings.Contains(header, `aria-label="acme home"`) {
		t.Errorf("#header = %q, want the configured name", header)
	}
	head := s.RenderRegion(context.Background(), rq, shell.RegionHead, shell.Scope{}, ui.SafeHTML{}).String()
	for _, p := range []string{assets.Favicon, assets.FaviconDark} {
		if !strings.Contains(head, `href="`+assets.URL(p)+`"`) {
			t.Errorf("<head> = %q, want a link to %s", head, assets.URL(p))
		}
	}

	// The whole page follows the configured name: <title> and #header, in en and zh.
	title := func(lang string) string {
		var w strings.Builder
		if err := s.Render(context.Background(), &w, ui.Req{Lang: lang, Tab: "t"}, shell.Page{Title: "T"}); err != nil {
			t.Fatal(err)
		}
		return w.String()
	}
	for lang, home := range map[string]string{"en": "acme home", "zh": "acme 首页"} {
		page := title(lang)
		for _, want := range []string{"<title>T · acme</title>", `aria-label="` + home + `"`, `<span class="brand-name">acme</span>`,
			`<svg class="brand-mark" width="24" height="24"`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s page lacks %s:\n%s", lang, want, page)
			}
		}
		if strings.Contains(page, "<title>T · dsh</title>") {
			t.Errorf("%s page still titles dsh", lang)
		}
	}

	bad, err := root.Apply("bad", func(c *cordis.Context) error {
		u, err := c.Use(brand.Component, brand.Config{Mark: "missing"})
		if err != nil {
			return err
		}
		return u.Wait()
	})
	if err == nil && bad.Wait() == nil {
		t.Error("a mark the sprite lacks was admitted")
	}

	// Unloading ui.brand gives the title back to the catalogue's product name.
	b.Dispose()
	if page := title("en"); !strings.Contains(page, "<title>T · dsh</title>") {
		t.Errorf("after unload the title is not dsh:\n%s", page)
	}
}

// The web app manifest (DH-D-WEBAPP-4): standalone, with start and scope
// relative to its own address so they stay inside any path prefix; its icons,
// the touch icon included, are the sizes their PNG headers state; the head
// links the manifest and the touch icon; and no embedded script registers a
// service worker.
//
//dsh:test DH-T-WEBAPP-7
func TestWebAppManifest(t *testing.T) {
	tree := assets.Files()
	b, err := fs.ReadFile(tree, assets.WebManifest)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name, ID, Display string
		StartURL          string `json:"start_url"`
		Scope             string
		Icons             []struct{ Src, Sizes, Type, Purpose string }
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "dsh" || m.Display != "standalone" || m.StartURL != "../" || m.Scope != "../" || m.ID != "../" {
		t.Errorf("manifest = %+v, want dsh, standalone, start, scope and id ../", m)
	}

	// The manifest is served under the assets mount; its relative addresses
	// resolve to the root under it, and under a path prefix to the prefix.
	for _, prefix := range []string{"", "/dsh"} {
		base, err := url.Parse("http://h" + prefix + assets.URL(assets.WebManifest))
		if err != nil {
			t.Fatal(err)
		}
		if got := base.ResolveReference(&url.URL{Path: m.StartURL}).Path; got != prefix+"/" {
			t.Errorf("under %q start_url resolves to %s", prefix, got)
		}
		for _, ic := range m.Icons {
			if got := base.ResolveReference(&url.URL{Path: ic.Src}).Path; !strings.HasPrefix(got, prefix+assets.Mount) {
				t.Errorf("under %q icon %s resolves to %s, outside the mount", prefix, ic.Src, got)
			}
		}
	}

	pngSize := func(p string) int {
		t.Helper()
		b, err := fs.ReadFile(tree, p)
		if err != nil {
			t.Fatal(err)
		}
		c, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil || c.Width != c.Height {
			t.Fatalf("%s: %+v, %v; want a square PNG", p, c, err)
		}
		return c.Width
	}
	want := map[string]struct {
		size    int
		purpose string
	}{assets.Icon192: {192, "any"}, assets.Icon512: {512, "any"}, assets.IconMaskable: {512, "maskable"}}
	if len(m.Icons) != len(want) {
		t.Errorf("manifest lists %d icons, want %d", len(m.Icons), len(want))
	}
	for p, w := range want {
		i := slices.IndexFunc(m.Icons, func(ic struct{ Src, Sizes, Type, Purpose string }) bool {
			return assets.Mount+ic.Src == assets.URL(p)
		})
		if i < 0 {
			t.Errorf("manifest does not list %s at %s", p, assets.URL(p))
			continue
		}
		ic := m.Icons[i]
		if got := pngSize(p); got != w.size || ic.Sizes != fmt.Sprintf("%dx%d", got, got) || ic.Type != "image/png" || ic.Purpose != w.purpose {
			t.Errorf("%s: %d pixels, manifest says %+v; want %d and %s", p, got, ic, w.size, w.purpose)
		}
	}
	if got := pngSize(assets.TouchIcon); got != 180 {
		t.Errorf("touch icon is %d pixels, want 180", got)
	}

	head, err := brand.Head(ui.Req{Lang: "en"})
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{`<link rel="manifest" href="` + assets.URL(assets.WebManifest) + `">`,
		`<link rel="apple-touch-icon" href="` + assets.URL(assets.TouchIcon) + `">`} {
		if !strings.Contains(head.String(), link) {
			t.Errorf("<head> = %s, want %s", head, link)
		}
	}

	for _, r := range assets.Manifest() {
		if path.Ext(r.Path) != ".js" {
			continue
		}
		b, err := fs.ReadFile(tree, r.Path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "serviceWorker") {
			t.Errorf("%s names serviceWorker: the product registers no service worker", r.Path)
		}
	}
}
