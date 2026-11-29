//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_gallery_and_golden_pins.feature:
// C75 ui.gallery and the kit's golden pins (DH-T-UIKIT-1, DH-T-UIKIT-20;
// TC-08g, TC-14g). Proofs are golden: every kit example renders in-process
// and is compared byte for byte with the committed
// internal/ui/gallery/testdata/*.golden; the web profile composes to its
// section of the committed internal/boot/profile/testdata/composed.golden.
// No browser, no docker, nothing is skipped.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The committed fixtures, relative to this package's directory.
var (
	ggpGalleryGoldens = filepath.Join("..", "..", "..", "internal", "ui", "gallery", "testdata")
	ggpComposedGolden = filepath.Join("..", "..", "..", "internal", "boot", "profile", "testdata", "composed.golden")
)

// ggpOuterT is the suite's *testing.T: testkit.Tree needs a testing.TB, which
// godog's step context does not provide.
var ggpOuterT *testing.T

const ggpToken = "form-p1"

type ggpOwner struct{}

func (ggpOwner) ID() string                  { return "p1" }
func (ggpOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (ggpOwner) Context() context.Context    { return context.Background() }
func (ggpOwner) FormToken() string           { return ggpToken }

func ggpProvided[T any](_ T, err error) error { return err }

type ggpState struct {
	// Scenario: Gallery pins every partial.
	examples []ui.Example
	partials []string
	rendered map[string]string // golden name -> rendered bytes
	pages    map[string]string // "<scheme>/<lang>" -> served page body

	// Scenario: Gallery absent from the product profile.
	tree   []loader.EntryOptions
	listed []web.Info
	bare   *web.Routes
}

// ggpHost is a route table composed as the product composes the kit (shell,
// theme, ui.menu's islands, host/web), with ui.gallery loaded when withGallery.
func ggpHost(withGallery bool) (*web.Routes, error) {
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return ggpOwner{}, true }})
	root := testkit.Tree(ggpOuterT)
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		for _, err := range []error{
			ggpProvided(web.Key.Provide(ctx, routes)),
			ggpProvided(access.Key.Provide(ctx, access.NewService(ctx))),
			ggpProvided(stream.Key.Provide(ctx, stream.New())),
			ggpProvided(prefs.Key.Provide(ctx, prefs.NewMemory())),
		} {
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		return nil, fmt.Errorf("deps: %w", err)
	}
	type use struct {
		c   *cordis.Component
		cfg any
	}
	uses := []use{{shell.Component, cordis.None{}}, {theme.Component, theme.Config{}}, {menu.Component, cordis.None{}}}
	if withGallery {
		uses = append(uses, use{gallery.Component, cordis.None{}})
	}
	for _, u := range uses {
		f, err := root.Use(u.c, u.cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			return nil, fmt.Errorf("load %T: %w", u.c, err)
		}
	}
	return routes, nil
}

func ggpGet(h http.Handler, path, lang string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Language", lang)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func ggpSetScheme(h http.Handler, scheme theme.Appearance) error {
	form := url.Values{"_token": {ggpToken}, "appearance": {string(scheme)}, "size": {"14"}, "font": {"system"}}
	req := httptest.NewRequest(http.MethodPost, theme.RoutePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		return fmt.Errorf("POST %s appearance=%s = %d %s", theme.RoutePath, scheme, rec.Code, rec.Body)
	}
	return nil
}

func ggpReadGolden(name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(ggpGalleryGoldens, filepath.FromSlash(name)+".golden"))
	if err != nil {
		return "", fmt.Errorf("committed golden %s: %w", name, err)
	}
	return string(data), nil
}

// --- Scenario: Gallery pins every partial (TC-08g) ---

func (s *ggpState) theKitRegistry() error {
	s.examples = gallery.Kit()
	if len(s.examples) == 0 {
		return errors.New("the kit registry holds no example")
	}
	for _, n := range ui.Names() {
		if gallery.IsKit(n) {
			s.partials = append(s.partials, n)
		}
	}
	if len(s.partials) == 0 {
		return errors.New("no kit partial is registered under " + strings.Join(gallery.Kits, ", "))
	}
	return nil
}

func (s *ggpState) renderEveryPartial() error {
	s.rendered = map[string]string{}
	for _, e := range s.examples {
		var b strings.Builder
		for _, lang := range ui.Langs {
			h, err := e.HTML(ui.Req{Lang: lang})
			if err != nil {
				return fmt.Errorf("%s/%s (%s): %w", e.View, e.State, lang, err)
			}
			b.WriteString("<!-- " + lang + " -->\n" + h.String() + "\n")
		}
		s.rendered[e.View+"/"+e.State] = b.String()
	}
	for _, lang := range ui.Langs {
		h, err := gallery.Draw(ui.Req{Lang: lang})
		if err != nil {
			return fmt.Errorf("gallery fragment (%s): %w", lang, err)
		}
		s.rendered["page/"+lang] = h.String() + "\n"
	}
	routes, err := ggpHost(true)
	if err != nil {
		return err
	}
	s.pages = map[string]string{}
	for _, scheme := range []theme.Appearance{theme.Light, theme.Dark} {
		if err := ggpSetScheme(routes, scheme); err != nil {
			return err
		}
		for _, lang := range ui.Langs {
			rec := ggpGet(routes, gallery.RoutePattern, lang)
			if rec.Code != http.StatusOK {
				return fmt.Errorf("GET %s (%s, %s) = %d %s", gallery.RoutePattern, lang, scheme, rec.Code, rec.Body)
			}
			body := rec.Body.String()
			if !strings.Contains(body, `<html lang="`+lang+`"`) || !strings.Contains(body, `data-appearance="`+string(scheme)+`"`) {
				return fmt.Errorf("GET %s (%s, %s) is not drawn in that language and scheme:\n%.400s", gallery.RoutePattern, lang, scheme, body)
			}
			s.pages[string(scheme)+"/"+lang] = body
		}
	}
	return nil
}

func (s *ggpState) eachOutputEqualsGolden() error {
	var errs []error
	for name, got := range s.rendered {
		want, err := ggpReadGolden(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if want != got {
			errs = append(errs, fmt.Errorf("%s differs from its committed golden\n%s", name, golden.Diff(want, got)))
		}
	}
	// The served page, in every scheme, holds its language's pinned fragment.
	for key, body := range s.pages {
		lang := key[strings.IndexByte(key, '/')+1:]
		want, err := ggpReadGolden("page/" + lang)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !strings.Contains(body, strings.TrimSuffix(want, "\n")) {
			errs = append(errs, fmt.Errorf("GET %s (%s) does not hold the committed page/%s golden", gallery.RoutePattern, key, lang))
		}
	}
	if len(s.pages) != 2*len(ui.Langs) {
		errs = append(errs, fmt.Errorf("%d pages served, want light and dark in each of %v", len(s.pages), ui.Langs))
	}
	return errors.Join(errs...)
}

func (s *ggpState) noPartialLacksGolden() error {
	var errs []error
	has := map[string]bool{}
	for _, e := range s.examples {
		has[e.View] = true
		if _, err := os.Stat(filepath.Join(ggpGalleryGoldens, filepath.FromSlash(e.View+"/"+e.State)+".golden")); err != nil {
			errs = append(errs, fmt.Errorf("example %s/%s has no committed golden: %w", e.View, e.State, err))
		}
	}
	for _, p := range s.partials {
		if !has[p] {
			errs = append(errs, fmt.Errorf("registered partial %s has no example and so no golden", p))
		}
	}
	// No orphan: every committed golden is a registered example's or a page's.
	err := filepath.WalkDir(ggpGalleryGoldens, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".golden") {
			return err
		}
		rel, _ := filepath.Rel(ggpGalleryGoldens, path)
		k := strings.TrimSuffix(filepath.ToSlash(rel), ".golden")
		if _, ok := s.rendered[k]; !ok {
			errs = append(errs, fmt.Errorf("committed golden %s is no registered example's", k))
		}
		return nil
	})
	if err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// --- Scenario: Gallery absent from the product profile (TC-14g) ---

func ggpGoldenSection(name string) (string, error) {
	data, err := os.ReadFile(ggpComposedGolden)
	if err != nil {
		return "", err
	}
	headers := map[string]bool{}
	for _, d := range profile.Definitions() {
		headers["# "+d.Name] = true
	}
	var out []string
	in, found := false, false
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if headers[line] {
			if in {
				break
			}
			in = line == "# "+name
			found = found || in
			continue
		}
		if in && !strings.HasPrefix(line, "# ") {
			out = append(out, line)
		}
	}
	if !found {
		return "", fmt.Errorf("composed.golden has no section %s", name)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n"), nil
}

func ggpWalk(entries []loader.EntryOptions, fn func(loader.EntryOptions)) {
	for _, e := range entries {
		fn(e)
		ggpWalk(e.Children, fn)
	}
}

func (s *ggpState) theComposedProfile(name string) error {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == name {
			def = d
		}
	}
	if def.Name == "" {
		return fmt.Errorf("no %s profile definition", name)
	}
	layers, err := profile.BundleLayers(def)
	if err != nil {
		return err
	}
	tree, issues, err := profile.Compose(def, layers)
	if err != nil && herr.Kind(err) != profile.ReasonMissingRequired {
		return fmt.Errorf("compose %s: %w", name, err)
	}
	if len(issues) > 0 {
		return fmt.Errorf("compose %s: %v", name, issues)
	}
	want, err := ggpGoldenSection(name)
	if err != nil {
		return err
	}
	got, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		return err
	}
	if string(got) != want {
		return fmt.Errorf("%s composes differently from its section of composed.golden\n%s", name, golden.Diff(want, string(got)))
	}
	s.tree = tree
	return nil
}

func (s *ggpState) theRouteTableIsListed() error {
	routes, err := ggpHost(false)
	if err != nil {
		return err
	}
	s.bare = routes
	s.listed = routes.List()
	if len(s.listed) == 0 {
		return errors.New("the product route table lists no route")
	}
	return nil
}

func (s *ggpState) containsNoRoute(name string) error {
	var errs []error
	ggpWalk(s.tree, func(e loader.EntryOptions) {
		if e.Name == gallery.Name || e.ID == gallery.Name {
			errs = append(errs, fmt.Errorf("the web profile mounts %s (%s)", e.ID, e.Name))
		}
	})
	cat, err := builtin.Catalog()
	if err != nil {
		return fmt.Errorf("release catalogue: %w", err)
	}
	if _, ok := cat.Resolve(gallery.Name); ok {
		errs = append(errs, fmt.Errorf("the release catalogue resolves %s", gallery.Name))
	}
	for _, i := range s.listed {
		if i.Name == name || strings.HasPrefix(i.Name, name+".") || strings.HasPrefix(i.Pattern, gallery.RoutePattern) {
			errs = append(errs, fmt.Errorf("the product route table lists %s %s %s", i.Name, i.Method, i.Pattern))
		}
	}
	if rec := ggpGet(s.bare, gallery.RoutePattern, "en"); rec.Code != http.StatusNotFound {
		errs = append(errs, fmt.Errorf("GET %s on the product route table = %d, want 404", gallery.RoutePattern, rec.Code))
	}
	return errors.Join(errs...)
}

func (s *ggpState) testProfileContainsIt(component string) error {
	if component != gallery.Name {
		return fmt.Errorf("component %q is not ui.gallery (%s)", component, gallery.Name)
	}
	routes, err := ggpHost(true)
	if err != nil {
		return err
	}
	list := routes.List()
	if !slices.ContainsFunc(list, func(i web.Info) bool {
		return i.Name == gallery.RouteName && i.Method == http.MethodGet && i.Pattern == gallery.RoutePattern
	}) {
		return fmt.Errorf("the route table with %s does not list %s GET %s", component, gallery.RouteName, gallery.RoutePattern)
	}
	if rec := ggpGet(routes, gallery.RoutePattern, "en"); rec.Code != http.StatusOK {
		return fmt.Errorf("GET %s with %s = %d, want 200", gallery.RoutePattern, component, rec.Code)
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_gallery_and_golden_pins(ctx *godog.ScenarioContext) {
	s := &ggpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = ggpState{}
		return c, nil
	})

	ctx.Step(`^the kit registry$`, s.theKitRegistry)
	ctx.Step(`^the gallery test renders every partial in every state, language and scheme$`, s.renderEveryPartial)
	ctx.Step(`^each output equals its committed golden$`, s.eachOutputEqualsGolden)
	ctx.Step(`^no registered partial lacks a golden$`, s.noPartialLacksGolden)

	ctx.Step(`^the composed "([^"]*)" profile$`, s.theComposedProfile)
	ctx.Step(`^the route table is listed$`, s.theRouteTableIsListed)
	ctx.Step(`^it contains no "([^"]*)" route$`, s.containsNoRoute)
	ctx.Step(`^the test profile with "([^"]*)" contains it$`, s.testProfileContainsIt)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_gallery_and_golden_pins(t *testing.T) {
	ggpOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_gallery_and_golden_pins,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_gallery_and_golden_pins.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("gallery and golden pins scenarios failed")
	}
}
