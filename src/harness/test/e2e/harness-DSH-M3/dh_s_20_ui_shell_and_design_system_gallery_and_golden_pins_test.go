//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_gallery_and_golden_pins.feature:
// C75 ui.gallery and the kit's golden pins (DH-T-UIKIT-1, DH-T-UIKIT-20;
// TC-08g, TC-14g). TC-08g is golden: every kit example renders in-process and
// is compared byte for byte with the committed
// internal/ui/gallery/testdata/*.golden. TC-14g composes the web profile to
// its section of the committed internal/boot/profile/testdata/composed.golden,
// then boots that profile for real in this process (boot.Process, port 0, a
// keyless fake model) and lists host/web's live route table, without and with
// ui.gallery inserted. No browser, no docker, nothing is skipped.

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
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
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
	tree   []loader.EntryOptions // profile.Compose of the web definition
	booted []loader.EntryOptions // the tree the real web boot composed
	listed []web.Info            // the booted product's route table
}

// ggpSteps are the real boot steps, keeping the composed tree.
type ggpSteps struct {
	boot.Real
	tree *[]loader.EntryOptions
}

func (c ggpSteps) Compose(ctx context.Context, s *boot.State) error {
	err := c.Real.Compose(ctx, s)
	*c.tree = s.Composed
	return err
}

const (
	ggpRouteName   = "x.ggp-route"
	ggpCaptureName = "x.ggp-routes"
	ggpBootWait    = 60 * time.Second
)

// ggpBootWeb boots the real composed web profile in this process (boot.Process)
// under a fresh temp home and returns its route table, listed once the launch
// is ready, and the tree the boot composed. The overlay binds port 0, opens no
// browser and inserts a keyless fake model route and a component that captures
// host/web's route table; withGallery also inserts ui.gallery, the item the
// testhook catalogue of dev and test builds adds (builtin/testhook.go), which
// is what a test profile with ui.gallery mounts.
func ggpBootWeb(withGallery bool) ([]web.Info, []loader.EntryOptions, error) {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == profile.Web {
			def = d
		}
	}
	if def.Name == "" {
		return nil, nil, errors.New("no web profile definition")
	}
	tmp, err := os.MkdirTemp("", "dshg-") // short: web's control socket path is bounded
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	layer := "- insert:\n    - id: ggp-route\n      name: " + ggpRouteName + "\n    - id: ggp-routes\n      name: " + ggpCaptureName + "\n"
	if withGallery {
		layer += "    - id: " + gallery.Name + "\n      name: " + gallery.Name + "\n"
	}
	layer += "- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n" +
		"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n"
	overlay := filepath.Join(tmp, "ggp.yml")
	if err := os.WriteFile(overlay, []byte(layer), 0o600); err != nil {
		return nil, nil, err
	}
	transport := fakemodel.NewTransport(ggpOuterT)
	route := catalog.Item{Name: ggpRouteName, Component: cordis.Define(ggpRouteName, func(ctx *cordis.Context, _ cordis.None) error {
		rt, err := llm.RuntimeKey.Get(ctx)
		if err != nil {
			return err
		}
		_, err = ctx.Effect(ggpRouteName, func() (cordis.Disposer, error) {
			reg, err := rt.Register(ggpRouteName, llm.Route{ID: "ggp-fake", Models: []llm.Model{{Name: fakemodel.ModelName}},
				Adapter: fakemodel.NewAdapter(transport)})
			if err != nil {
				return nil, err
			}
			return func() error { reg.Close(); return nil }, nil
		})
		return err
	}, cordis.WithInject(llm.RuntimeKey.Name()))}
	captured := make(chan *web.Routes, 1)
	capture := catalog.Item{Name: ggpCaptureName, Component: cordis.Define(ggpCaptureName, func(ctx *cordis.Context, _ cordis.None) error {
		routes, err := web.Key.Get(ctx)
		if err != nil {
			return err
		}
		select {
		case captured <- routes:
		default:
		}
		return nil
	}, cordis.WithInject(web.Key.Name()))}
	extra := []catalog.Item{route, capture}
	if withGallery {
		extra = append(extra, catalog.Item{Name: gallery.Name, Component: gallery.Component})
	}
	cat, err := catalog.Build(append(builtin.Sets(), extra)...)
	if err != nil {
		return nil, nil, fmt.Errorf("catalogue: %w", err)
	}
	var tree []loader.EntryOptions
	app := launch.NewApp()
	stderr := &testkit.Buffer{}
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", profile.Web}, Cwd: tmp, Home: filepath.Join(tmp, "home"),
			Profile: profile.Web, Overlays: []string{overlay}},
		Profile: def,
		Catalog: cat,
		Steps:   ggpSteps{tree: &tree},
		App:     app,
		Stderr:  stderr,
	}
	done := make(chan int, 1)
	go func() { done <- boot.Process(context.Background(), opts) }()
	stop := func() error {
		app.Stop(launch.Completed, output.OK)
		select {
		case status := <-done:
			if status != output.OK {
				return fmt.Errorf("web stopped with %d, want %d:\n%s", status, output.OK, stderr.String())
			}
			return nil
		case <-time.After(ggpBootWait):
			return fmt.Errorf("web did not stop:\n%s", stderr.String())
		}
	}
	select {
	case <-app.Ready():
	case status := <-done:
		return nil, nil, fmt.Errorf("web ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(ggpBootWait):
		return nil, nil, errors.Join(fmt.Errorf("web never reached ready:\n%s", stderr.String()), stop())
	}
	var listed []web.Info
	select {
	case routes := <-captured:
		listed = routes.List()
	default:
		return nil, nil, errors.Join(errors.New("the booted web profile never handed over its route table"), stop())
	}
	if err := stop(); err != nil {
		return nil, nil, err
	}
	return listed, tree, nil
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
	listed, booted, err := ggpBootWeb(false)
	if err != nil {
		return err
	}
	s.listed, s.booted = listed, booted
	// The listing is the assembled product's: the shell's and theme's routes,
	// which the web profile mounts, are in it.
	if !slices.ContainsFunc(s.listed, func(i web.Info) bool { return i.Pattern == theme.RoutePath }) {
		return fmt.Errorf("the booted web route table %v lacks ui.theme's %s: it is not the product's", ggpPatterns(s.listed), theme.RoutePath)
	}
	return nil
}

func ggpPatterns(list []web.Info) []string {
	var out []string
	for _, i := range list {
		out = append(out, i.Method+" "+i.Pattern)
	}
	return out
}

func (s *ggpState) containsNoRoute(name string) error {
	var errs []error
	for label, tree := range map[string][]loader.EntryOptions{"the composed web profile": s.tree, "the booted web profile": s.booted} {
		ggpWalk(tree, func(e loader.EntryOptions) {
			if e.Name == gallery.Name || e.ID == gallery.Name {
				errs = append(errs, fmt.Errorf("%s mounts %s (%s)", label, e.ID, e.Name))
			}
		})
	}
	if len(s.booted) == 0 {
		errs = append(errs, errors.New("the web boot composed no tree"))
	}
	cat, err := builtin.Catalog()
	if err != nil {
		return fmt.Errorf("release catalogue: %w", err)
	}
	if _, ok := cat.Resolve(gallery.Name); ok {
		errs = append(errs, fmt.Errorf("the release catalogue resolves %s", gallery.Name))
	}
	for _, i := range s.listed {
		if i.Name == name || strings.HasPrefix(i.Name, name+".") || strings.HasPrefix(i.Pattern, gallery.RoutePattern) {
			errs = append(errs, fmt.Errorf("the booted web route table lists %s %s %s", i.Name, i.Method, i.Pattern))
		}
	}
	return errors.Join(errs...)
}

func (s *ggpState) testProfileContainsIt(component string) error {
	if component != gallery.Name {
		return fmt.Errorf("component %q is not ui.gallery (%s)", component, gallery.Name)
	}
	list, booted, err := ggpBootWeb(true)
	if err != nil {
		return err
	}
	var mounted bool
	ggpWalk(booted, func(e loader.EntryOptions) { mounted = mounted || (e.Name == gallery.Name && !e.Disabled) })
	if !mounted {
		return fmt.Errorf("the test profile's booted tree does not mount %s", component)
	}
	if !slices.ContainsFunc(list, func(i web.Info) bool {
		return i.Name == gallery.RouteName && i.Method == http.MethodGet && i.Pattern == gallery.RoutePattern
	}) {
		return fmt.Errorf("the test profile with %s does not list %s GET %s: %v", component, gallery.RouteName, gallery.RoutePattern, ggpPatterns(list))
	}
	// Apart from the gallery's own routes, it is the product's table.
	var rest []string
	for _, i := range list {
		if i.Name != gallery.RouteName && !strings.HasPrefix(i.Name, gallery.RouteName+".") {
			rest = append(rest, i.Method+" "+i.Pattern)
		}
	}
	if want := ggpPatterns(s.listed); !slices.Equal(rest, want) {
		return fmt.Errorf("the test profile's other routes %v differ from the product's %v", rest, want)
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
