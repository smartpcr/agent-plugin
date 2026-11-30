//go:build testhook

package builtin

import (
	"bytes"
	"context"
	"html/template"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// TestFeatureName is the catalogue name of the testhook UI feature: it places a
// nav item (#testkit-feature-nav) on shell.nav and registers the unframed island
// <dsh-testkit-feature>, drawn beside it, so a built-binary test can unload and
// load a feature live and watch both leave and return on an open page without a
// reload (DH-E-UICORE-1).
const TestFeatureName = "ui.testkit-feature"

// TestFeatureTag is the feature's island element; TestFeatureNavID the nav item.
const (
	TestFeatureTag   = "dsh-testkit-feature"
	TestFeatureNavID = "testkit-feature-nav"
)

// testFeatureModulePath is where the island's module is served.
const testFeatureModulePath = "/ui/testkit-feature/feature.js"

// testFeatureModule marks the element it upgrades, so a test sees the module ran.
var testFeatureModule = []byte(`export default class extends HTMLElement {
  connectedCallback() { this.dataset.upgraded = 'yes'; }
}
`)

type testFeatureView struct{ Island ui.SafeHTML }

var (
	testFeatureNav = ui.Register[testFeatureView]("testkit-feature/nav", template.Must(ui.Template("testkit-feature.nav").Parse(
		`{{define "testkit-feature/nav"}}<p id="` + TestFeatureNavID + `"><a href="#main">testkit feature</a></p>{{.Island.HTML}}{{end}}`)))
	testFeatureFallback = ui.Register[struct{}]("testkit-feature/fallback", template.Must(ui.Template("testkit-feature.fallback").Parse(
		`{{define "testkit-feature/fallback"}}<span class="testkit-feature">testkit island</span>{{end}}`)))
)

var testFeature = cordis.Define(TestFeatureName, func(ctx *cordis.Context, _ struct{}) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, web.Route{Name: "testkit-feature.module", Method: http.MethodGet, Pattern: testFeatureModulePath,
		Kind: web.Download, Access: access.On(), Handle: func(*web.Request) web.Response {
			return web.Bytes("text/javascript; charset=utf-8", bytes.NewReader(testFeatureModule), web.CacheControl("no-store"))
		}}); err != nil {
		return err
	}
	if err := sh.AddIsland(ctx, shell.Island{
		Tag:    TestFeatureTag,
		Module: shell.Module{URL: testFeatureModulePath, Integrity: ui.Integrity(testFeatureModule)},
		Fallback: func(_ context.Context, rq ui.Req, _ shell.Scope) (ui.SafeHTML, error) {
			return testFeatureFallback.HTML(rq, struct{}{})
		},
	}); err != nil {
		return err
	}
	return sh.Contribute(ctx, shell.Contribution{Region: shell.RegionNav, ID: "testkit-feature.nav", Order: 90,
		Render: func(c context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return testFeatureNav.HTML(rq, testFeatureView{Island: sh.RenderIsland(c, rq, TestFeatureTag, sc)})
		}})
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))

func init() {
	extra = append(extra, catalog.Item{Name: TestFeatureName, Component: testFeature})
}
