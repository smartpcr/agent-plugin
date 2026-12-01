//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_stylesheet_tokens_and_appearance.feature:
// Stage 3.10, ui.theme (C73). The stylesheet is read from the embedded asset
// tree, parsed into its cascade layers here, and compared byte for byte with the
// committed internal/ui/theme/testdata/style.golden (TC-08g). The appearance is
// proven through the real component: ui.theme and the shell are loaded on a
// cordis tree over an in-memory preference store, the principal's choice is
// posted to ui.theme's route, and the page served by GET / is read (TC-09a).
// Nothing skips.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// staThemeTestdata is internal/ui/theme/testdata, from this package's directory.
var staThemeTestdata = filepath.Join("..", "..", "..", "internal", "ui", "theme", "testdata")

// ---- a small CSS structure parser (comments dropped, strings and parens kept) ----

type staRule struct {
	prelude   string
	statement bool
	decls     []staDecl
	rules     []*staRule
}

type staDecl struct{ prop, value string }

type staParser struct {
	src string
	pos int
}

func staParse(src string) ([]*staRule, error) {
	var b strings.Builder
	for s := src; s != ""; {
		i := strings.Index(s, "/*")
		if i < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i])
		j := strings.Index(s[i+2:], "*/")
		if j < 0 {
			return nil, fmt.Errorf("css: an unclosed comment")
		}
		b.WriteByte(' ')
		s = s[i+2+j+2:]
	}
	p := &staParser{src: b.String()}
	rules, decls, err := p.items(true)
	if err != nil {
		return nil, err
	}
	if len(decls) > 0 {
		return nil, fmt.Errorf("css: declaration %q outside any rule", decls[0].prop)
	}
	return rules, nil
}

func (p *staParser) until() (string, byte, error) {
	start, depth := p.pos, 0
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == '"' || c == '\'':
			end := strings.IndexByte(p.src[p.pos+1:], c)
			if end < 0 {
				return "", 0, fmt.Errorf("css: an unclosed string")
			}
			p.pos += end + 2
			continue
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && (c == ';' || c == '{' || c == '}'):
			text := strings.TrimSpace(p.src[start:p.pos])
			p.pos++
			return text, c, nil
		}
		p.pos++
	}
	return strings.TrimSpace(p.src[start:]), 0, nil
}

func (p *staParser) items(top bool) ([]*staRule, []staDecl, error) {
	var rules []*staRule
	var decls []staDecl
	for {
		text, stop, err := p.until()
		if err != nil {
			return nil, nil, err
		}
		switch stop {
		case 0:
			if !top {
				return nil, nil, fmt.Errorf("css: an unclosed block")
			}
			if text != "" {
				return nil, nil, fmt.Errorf("css: trailing text %q", text)
			}
			return rules, decls, nil
		case '{':
			inner, innerDecls, err := p.items(false)
			if err != nil {
				return nil, nil, err
			}
			rules = append(rules, &staRule{prelude: staSquash(text), decls: innerDecls, rules: inner})
		case ';', '}':
			if text != "" {
				if strings.HasPrefix(text, "@") {
					rules = append(rules, &staRule{prelude: staSquash(text), statement: true})
				} else {
					prop, value, ok := strings.Cut(text, ":")
					if !ok {
						return nil, nil, fmt.Errorf("css: %q is not a declaration", text)
					}
					decls = append(decls, staDecl{prop: strings.TrimSpace(prop), value: staSquash(value)})
				}
			}
			if stop == '}' {
				if top {
					return nil, nil, fmt.Errorf("css: a stray }")
				}
				return rules, decls, nil
			}
		}
	}
}

func staSquash(s string) string { return strings.Join(strings.Fields(s), " ") }

func staWalk(r *staRule, fn func(prelude string, d staDecl)) {
	for _, d := range r.decls {
		fn(r.prelude, d)
	}
	for _, c := range r.rules {
		staWalk(c, fn)
	}
}

var (
	staColourLiteral = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(|` +
		`\b(white|black|red|green|blue|yellow|orange|purple|pink|gray|grey|silver|maroon|navy|teal|olive|lime|aqua|fuchsia|cyan|magenta)\b`)
	staVarRef      = regexp.MustCompile(`var\(--[a-z0-9-]+`)
	staTokenRead   = regexp.MustCompile(`var\((--[a-z0-9-]+)`)
	staColourProps = regexp.MustCompile(`^(color|background|background-color|fill|stroke|[a-z-]+-color)$`)
	staTokenValue  = regexp.MustCompile(`^(var\(--ui-[a-z0-9-]+(, ?var\(--ui-[a-z0-9-]+\))?\)|currentColor|transparent|inherit|none)$`)
	staLightDark   = regexp.MustCompile(`^light-dark\(var\(--ui-static-[a-z0-9-]+\), var\(--ui-static-[a-z0-9-]+\)\)$`)
)

func staLiteral(v string) bool {
	return staColourLiteral.MatchString(staVarRef.ReplaceAllString(v, "var("))
}

// staLayers indexes the layer blocks of rules by name.
func staLayers(rules []*staRule) map[string]*staRule {
	out := map[string]*staRule{}
	for _, r := range rules {
		if name, ok := strings.CutPrefix(r.prelude, "@layer "); ok && !r.statement {
			out[name] = r
		}
	}
	return out
}

// staKitPaintsOnlyTokens lists every kit declaration that paints a colour not
// drawn from a token.
func staKitPaintsOnlyTokens(kit *staRule) []string {
	var bad []string
	staWalk(kit, func(prelude string, d staDecl) {
		if staColourProps.MatchString(d.prop) && !staTokenValue.MatchString(d.value) {
			bad = append(bad, fmt.Sprintf("%s { %s: %s }", prelude, d.prop, d.value))
		}
	})
	return bad
}

// ---- state ----

type staState struct {
	cleanups []func()

	// Layers and tokens pinned
	src    string
	rules  []*staRule
	layers map[string]*staRule

	// Appearance preference applied
	routes *web.Routes
	page   string
}

func (s *staState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// ---- Layers and tokens pinned (TC-08g) ----

func (s *staState) theEmbeddedStylesheet() error {
	b, err := fs.ReadFile(assets.Files(), assets.Style)
	if err != nil {
		return fmt.Errorf("read embedded %s: %w", assets.Style, err)
	}
	if len(b) == 0 {
		return fmt.Errorf("embedded %s is empty", assets.Style)
	}
	s.src = string(b)
	return nil
}

func (s *staState) theLayerTestParsesIt() error {
	rules, err := staParse(s.src)
	if err != nil {
		return fmt.Errorf("parse %s: %w", assets.Style, err)
	}
	s.rules, s.layers = rules, staLayers(rules)
	return nil
}

func (s *staState) itDeclaresExactlyTheLayersInOrder(list string) error {
	want := strings.Split(list, ", ")
	if len(want) != 6 {
		return fmt.Errorf("the scenario names %d layers, want six", len(want))
	}
	if len(s.rules) == 0 || !s.rules[0].statement || s.rules[0].prelude != "@layer "+strings.Join(want, ", ") {
		first := "(none)"
		if len(s.rules) > 0 {
			first = s.rules[0].prelude
		}
		return fmt.Errorf("the first rule is %q, want the statement @layer %s", first, list)
	}
	var order []string
	for _, r := range s.rules[1:] {
		name, ok := strings.CutPrefix(r.prelude, "@layer ")
		if !ok || r.statement {
			return fmt.Errorf("top-level rule %q is outside a layer", r.prelude)
		}
		order = append(order, name)
	}
	if !slices.Equal(order, want) {
		return fmt.Errorf("the layer blocks are %q, want each of %q once in order", order, want)
	}
	return nil
}

func (s *staState) onlyTheTokensLayerWritesAColourLiteral() error {
	var bad []string
	aliases := 0
	for name, l := range s.layers {
		staWalk(l, func(prelude string, d staDecl) {
			switch {
			case name != "tokens" && staLiteral(d.value):
				bad = append(bad, fmt.Sprintf("%s: %s { %s: %s }", name, prelude, d.prop, d.value))
			case name == "tokens" && strings.HasPrefix(d.prop, "--ui-") && !strings.HasPrefix(d.prop, "--ui-static-") && staLiteral(d.value):
				bad = append(bad, fmt.Sprintf("tokens alias %s = %s is a literal", d.prop, d.value))
			}
			if name == "tokens" {
				for _, scale := range []string{"--ui-bg-", "--ui-label-", "--ui-border-", "--ui-state-"} {
					if strings.HasPrefix(d.prop, scale) {
						aliases++
						if !staLightDark.MatchString(d.value) {
							bad = append(bad, fmt.Sprintf("tokens alias %s = %s is not light-dark() of two static tokens", d.prop, d.value))
						}
					}
				}
			}
		})
	}
	if aliases < 12 {
		bad = append(bad, fmt.Sprintf("the tokens layer has only %d colour aliases", aliases))
	}
	if len(bad) > 0 {
		return fmt.Errorf("colour outside the token scheme:\n  %s", strings.Join(bad, "\n  "))
	}
	return nil
}

func (s *staState) everyColourInComesFromAToken(layer string) error {
	l, ok := s.layers[layer]
	if !ok {
		return fmt.Errorf("the stylesheet has no %s layer", layer)
	}
	painted := 0
	staWalk(l, func(_ string, d staDecl) {
		if staColourProps.MatchString(d.prop) {
			painted++
		}
	})
	if painted == 0 {
		return fmt.Errorf("the %s layer paints no colour: the check would hold vacuously", layer)
	}
	if bad := staKitPaintsOnlyTokens(l); len(bad) > 0 {
		return fmt.Errorf("%s paints colours that are not tokens:\n  %s", layer, strings.Join(bad, "\n  "))
	}
	return nil
}

func (s *staState) everyTokenTheStylesheetReadsIsDefined() error {
	defined := map[string]bool{}
	for _, l := range s.layers {
		staWalk(l, func(_ string, d staDecl) {
			if strings.HasPrefix(d.prop, "--") {
				defined[d.prop] = true
			}
		})
	}
	for _, tok := range []string{"--ui-space-1", "--ui-radius-xs", "--ui-text-base", "--ui-motion-fast", "--ui-font-body"} {
		if !defined[tok] {
			return fmt.Errorf("the tokens layer has no %s", tok)
		}
	}
	var missing []string
	for name, l := range s.layers {
		staWalk(l, func(prelude string, d staDecl) {
			for _, m := range staTokenRead.FindAllStringSubmatch(d.value, -1) {
				if !defined[m[1]] {
					missing = append(missing, fmt.Sprintf("%s: %s { %s } reads %s", name, prelude, d.prop, m[1]))
				}
			}
		})
	}
	if len(missing) > 0 {
		return fmt.Errorf("undefined tokens read:\n  %s", strings.Join(missing, "\n  "))
	}
	return nil
}

// The check is not vacuous: the same kit with one literal colour planted fails.
func (s *staState) aKitRulePaintingALiteralColourIsCaught() error {
	kitStart := strings.Index(s.src, "@layer kit {")
	if kitStart < 0 {
		return fmt.Errorf("the stylesheet has no \"@layer kit {\" block to plant into")
	}
	at := kitStart + len("@layer kit {")
	mutated := s.src[:at] + "\n  .sta-planted { color: #ff0000; }\n" + s.src[at:]
	rules, err := staParse(mutated)
	if err != nil {
		return fmt.Errorf("parse the planted stylesheet: %w", err)
	}
	bad := staKitPaintsOnlyTokens(staLayers(rules)["kit"])
	if len(bad) != 1 || !strings.Contains(bad[0], ".sta-planted") {
		return fmt.Errorf("the planted literal was reported as %q, want exactly .sta-planted", bad)
	}
	return nil
}

func (s *staState) theFileEqualsAndItsManifestRow(name string) error {
	file := filepath.Join(staThemeTestdata, name)
	want, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read committed golden %s: %w", filepath.ToSlash(file), err)
	}
	if string(want) != s.src {
		return fmt.Errorf("the embedded stylesheet differs from %s:\n%s", filepath.ToSlash(file), golden.Diff(string(want), s.src))
	}
	sum := sha256.Sum256([]byte(s.src))
	for _, r := range assets.Manifest() {
		if r.Path != assets.Style {
			continue
		}
		if r.Hash != hex.EncodeToString(sum[:]) || r.Bytes != int64(len(s.src)) {
			return fmt.Errorf("manifest row %s = %s %d bytes, the file is %x %d bytes", r.Path, r.Hash, r.Bytes, sum, len(s.src))
		}
		return assets.Check()
	}
	return fmt.Errorf("the manifest has no row for %s", assets.Style)
}

// ---- Appearance preference applied (TC-09a) ----

type staOwner struct{}

func (staOwner) ID() string                  { return "sta-p1" }
func (staOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (staOwner) Context() context.Context    { return context.Background() }
func (staOwner) FormToken() string           { return "sta-form" }

func staProvide[T any](_ T, err error) error { return err }

func (s *staState) uiThemeIsLoadedWithTheShell() error {
	q := query.New(memstore.New())
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return staOwner{}, true }})
	root := cordis.New(cordis.WithExporters())
	s.cleanups = append(s.cleanups, root.Dispose)
	f, err := root.Apply("sta-deps", func(ctx *cordis.Context) error {
		for _, err := range []error{
			staProvide(web.Key.Provide(ctx, routes)),
			staProvide(access.Key.Provide(ctx, access.NewService(ctx))),
			staProvide(stream.Key.Provide(ctx, stream.New())),
			staProvide(prefs.Key.Provide(ctx, prefs.NewMemory())),
		} {
			if err != nil {
				return err
			}
		}
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	})
	if err != nil {
		return err
	}
	if err := f.Wait(); err != nil {
		return err
	}
	if sf, err := root.Use(shell.Component, cordis.None{}); err != nil {
		return err
	} else if err := sf.Wait(); err != nil {
		return err
	}
	if tf, err := root.Use(theme.Component, theme.Config{}); err != nil {
		return err
	} else if err := tf.Wait(); err != nil {
		return err
	}
	s.routes = routes
	return nil
}

func (s *staState) home() (string, error) {
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		return "", fmt.Errorf("GET / = %d %s", rec.Code, rec.Body)
	}
	return rec.Body.String(), nil
}

func (s *staState) choose(appearance string) error {
	form := url.Values{"_token": {"sta-form"}, "appearance": {appearance}, "size": {"14"}, "font": {"system"}}
	req := httptest.NewRequest(http.MethodPost, theme.RoutePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Referer", "http://example.com/")
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		return fmt.Errorf("POST %s appearance=%s = %d %s, want 303", theme.RoutePath, appearance, rec.Code, rec.Body)
	}
	return nil
}

// The principal first chooses another appearance, which must be drawn, so the
// target that follows is proven a change of the stored preference.
func (s *staState) aPrincipalWithAppearance(appearance string) error {
	if err := theme.Appearance(appearance).Validate(); err != nil {
		return err
	}
	other := map[string]string{"dark": "light", "light": "system", "system": "dark"}[appearance]
	if err := s.choose(other); err != nil {
		return err
	}
	page, err := s.home()
	if err != nil {
		return err
	}
	if !strings.Contains(page, `data-appearance="`+other+`"`) {
		return fmt.Errorf("after choosing %s the page is not drawn %s:\n%.300s", other, other, page)
	}
	return s.choose(appearance)
}

func (s *staState) theShellRenders() error {
	page, err := s.home()
	s.page = page
	return err
}

func (s *staState) htmlCarriesAppearanceAndColorScheme(appearance, scheme string) error {
	wantHTML := `<html lang="en" dir="ltr" data-appearance="` + appearance + `" data-text-size="14" data-font="system">`
	wantMeta := `<meta name="color-scheme" content="` + scheme + `">`
	if !strings.Contains(s.page, wantHTML) {
		return fmt.Errorf("the page lacks %s:\n%.300s", wantHTML, s.page)
	}
	if !strings.Contains(s.page, wantMeta) {
		return fmt.Errorf("the page lacks %s:\n%.400s", wantMeta, s.page)
	}
	if got := theme.Appearance(appearance).ColorScheme(); got != scheme {
		return fmt.Errorf("Appearance(%q).ColorScheme() = %q, want %q", appearance, got, scheme)
	}
	if !strings.Contains(s.page, `<link rel="stylesheet" href="`+assets.URL(assets.Style)+`">`) {
		return fmt.Errorf("the page does not link the stylesheet %s", assets.URL(assets.Style))
	}
	return nil
}

func (s *staState) theAppearanceMenuShowsChecked(appearance string) error {
	for _, a := range theme.Appearances {
		radio := `id="theme-appearance-` + string(a) + `" name="appearance" value="` + string(a) + `"`
		checked := strings.Contains(s.page, radio+" checked")
		if !strings.Contains(s.page, radio) {
			return fmt.Errorf("the menu has no %s radio", a)
		}
		if checked != (string(a) == appearance) {
			return fmt.Errorf("the menu's %s radio checked=%v, want only %s checked", a, checked, appearance)
		}
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_stylesheet_tokens_and_appearance(ctx *godog.ScenarioContext) {
	s := &staState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^the embedded stylesheet$`, s.theEmbeddedStylesheet)
	ctx.Step(`^the layer test parses it$`, s.theLayerTestParsesIt)
	ctx.Step(`^it declares exactly the layers "([^"]*)" in order$`, s.itDeclaresExactlyTheLayersInOrder)
	ctx.Step(`^only the tokens layer writes a colour literal$`, s.onlyTheTokensLayerWritesAColourLiteral)
	ctx.Step(`^every colour in "([^"]*)" comes from a token$`, s.everyColourInComesFromAToken)
	ctx.Step(`^every token the stylesheet reads is defined$`, s.everyTokenTheStylesheetReadsIsDefined)
	ctx.Step(`^a kit rule painting a literal colour is caught by the same check$`, s.aKitRulePaintingALiteralColourIsCaught)
	ctx.Step(`^the file equals "([^"]*)" and its manifest row$`, s.theFileEqualsAndItsManifestRow)

	ctx.Step(`^ui\.theme is loaded with the shell on an in-memory preference store$`, s.uiThemeIsLoadedWithTheShell)
	ctx.Step(`^a principal with appearance=(\w+)$`, s.aPrincipalWithAppearance)
	ctx.Step(`^the shell renders$`, s.theShellRenders)
	ctx.Step(`^<html> carries data-appearance="([^"]*)" and color-scheme "([^"]*)"$`, s.htmlCarriesAppearanceAndColorScheme)
	ctx.Step(`^the appearance menu shows "([^"]*)" checked$`, s.theAppearanceMenuShowsChecked)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_stylesheet_tokens_and_appearance(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_stylesheet_tokens_and_appearance,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_stylesheet_tokens_and_appearance.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
