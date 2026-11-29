//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_icons_and_product_mark.feature:
// Stage 3.12, the glyph and artwork sprites (ui.assets) and the product mark
// (ui.brand; C74, DH-D-UIKIT-9). Every proof is in-process: the sprites are
// parsed from the embedded tree and checked against the committed files and the
// manifest, and the header is rendered alone and inside a real shell page with
// ui.brand loaded on a cordis tree, then compared with the committed
// internal/ui/brand/testdata/header.golden. Nothing skips.

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/brand"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// ipmUI is internal/ui, from this package's directory.
var ipmUI = filepath.Join("..", "..", "..", "internal", "ui")

// ipmIconRef is a literal glyph-sprite id in a ui source file.
var ipmIconRef = regexp.MustCompile(`dsh-icon-[a-z0-9-]+`)

type ipmState struct {
	cleanups []func()

	// Every icon used is in the sprite
	kitIcons []string            // kit.Icons(), sorted
	literals map[string][]string // literal glyph id -> ui source files naming it
	marks    []string            // artwork symbols the product references
	glyphs   []string
	artwork  []string
	checkErr error

	// Header shows the product name
	langs   []string
	headers map[string]string
	pages   map[string]string
}

func (s *ipmState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// ---- Every icon used is in the sprite (TC-14a) ----

func (s *ipmState) theKitsIconReferences() error {
	for _, i := range kit.Icons() {
		if err := i.Validate(); err != nil {
			return fmt.Errorf("kit icon %q: %w", i, err)
		}
		if want := assets.Symbol(assets.Glyphs, string(i)); i.Href() != want {
			return fmt.Errorf("kit icon %q draws from %q, want %q", i, i.Href(), want)
		}
		s.kitIcons = append(s.kitIcons, string(i))
	}
	slices.Sort(s.kitIcons)
	if len(s.kitIcons) == 0 {
		return fmt.Errorf("the kit references no icon")
	}

	// A literal id in a template or script outside kit.Icons is a reference too.
	s.literals = map[string][]string{}
	err := filepath.WalkDir(ipmUI, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".svg") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, id := range ipmIconRef.FindAllString(string(b), -1) {
			s.literals[id] = append(s.literals[id], filepath.ToSlash(p))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk %s: %w", ipmUI, err)
	}
	if len(s.literals) == 0 {
		return fmt.Errorf("no literal glyph id found under %s: the walk read the wrong tree", ipmUI)
	}

	s.marks = []string{brand.Default().Mark}
	return nil
}

func (s *ipmState) theSpriteTestRuns() error {
	var err error
	if s.glyphs, err = assets.Symbols(assets.Glyphs); err != nil {
		return err
	}
	if s.artwork, err = assets.Symbols(assets.Artwork); err != nil {
		return err
	}
	s.checkErr = assets.Check()
	return nil
}

func (s *ipmState) everyReferencedIDExists() error {
	if s.checkErr != nil {
		return fmt.Errorf("assets.Check: %w", s.checkErr)
	}
	var errs []string
	for _, id := range s.kitIcons {
		if !slices.Contains(s.glyphs, id) {
			errs = append(errs, fmt.Sprintf("kit icon %q is not in %s %v", id, assets.Glyphs, s.glyphs))
		}
	}
	for id, files := range s.literals {
		if !slices.Contains(s.glyphs, id) {
			errs = append(errs, fmt.Sprintf("%v reference %q, which %s lacks", files, id, assets.Glyphs))
		}
	}
	for _, m := range s.marks {
		if !slices.Contains(s.artwork, m) {
			errs = append(errs, fmt.Sprintf("brand mark %q is not in %s %v", m, assets.Artwork, s.artwork))
		}
		if err := brand.Default().Validate(); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

func (s *ipmState) everySpriteIDIsReferenced() error {
	if got := slices.Sorted(slices.Values(s.glyphs)); !slices.Equal(got, s.kitIcons) {
		return fmt.Errorf("glyph sprite %v, kit icons %v: want the same set", got, s.kitIcons)
	}
	if got := slices.Sorted(slices.Values(s.artwork)); !slices.Equal(got, s.marks) {
		return fmt.Errorf("artwork sprite %v, want exactly the referenced marks %v", got, s.marks)
	}
	for _, id := range s.artwork {
		if slices.Contains(s.glyphs, id) {
			return fmt.Errorf("id %q is in both sprites", id)
		}
	}
	return nil
}

func (s *ipmState) theRecordedSpritesMatch() error {
	rows := assets.Manifest()
	for _, p := range append(slices.Clone(assets.Sprites), assets.Favicon, assets.FaviconDark) {
		embedded, err := fs.ReadFile(assets.Files(), p)
		if err != nil {
			return fmt.Errorf("embedded %s: %w", p, err)
		}
		committed, err := os.ReadFile(filepath.Join(ipmUI, "assets", "files", filepath.FromSlash(p)))
		if err != nil {
			return fmt.Errorf("committed %s: %w", p, err)
		}
		if !bytes.Equal(embedded, committed) {
			return fmt.Errorf("%s: the embedded bytes differ from the committed file", p)
		}
		i := slices.IndexFunc(rows, func(r assets.Row) bool { return r.Path == p })
		if i < 0 {
			return fmt.Errorf("%s has no manifest row", p)
		}
		r := rows[i]
		if r.Hash != assets.Sum(embedded) || r.Bytes != int64(len(embedded)) {
			return fmt.Errorf("%s: manifest row %+v, file hash %s size %d", p, r, assets.Sum(embedded), len(embedded))
		}
		if r.Source == "" || r.Licence == "" {
			return fmt.Errorf("%s: manifest row %+v lacks its source or licence", p, r)
		}
	}
	return nil
}

// ---- Header shows the product name (TC-08g) ----

func (s *ipmState) theShellHeaderIn(a, b string) error {
	s.langs = []string{a, b}
	return nil
}

func (s *ipmState) itIsRendered() error {
	s.headers, s.pages = map[string]string{}, map[string]string{}
	for _, lang := range s.langs {
		h, err := brand.Header(ui.Req{Lang: lang}, brand.Default())
		if err != nil {
			return fmt.Errorf("%s header: %w", lang, err)
		}
		s.headers[lang] = h.String()
	}

	// The same header through the real shell, with ui.brand loaded at its zero config.
	root := cordis.New(cordis.WithExporters())
	s.cleanups = append(s.cleanups, root.Dispose)
	sh := shell.New(shell.WithTabIDs(func() string { return "t" }))
	f, err := root.Apply("shell", func(c *cordis.Context) error {
		for _, r := range []shell.Region{{Name: shell.RegionHead, Kind: shell.List}, {Name: shell.RegionHeader, Kind: shell.List}} {
			if err := sh.Declare(c, r); err != nil {
				return err
			}
		}
		_, err := shell.Key.Provide(c, sh)
		return err
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		return fmt.Errorf("load the shell: %w", err)
	}
	b, err := root.Apply("brand", func(c *cordis.Context) error {
		u, err := c.Use(brand.Component, brand.Config{})
		if err != nil {
			return err
		}
		return u.Wait()
	})
	if err == nil {
		err = b.Wait()
	}
	if err != nil {
		return fmt.Errorf("load %s: %w", brand.Name, err)
	}
	for _, lang := range s.langs {
		var w strings.Builder
		if err := sh.Render(context.Background(), &w, ui.Req{Lang: lang, Tab: "t"}, shell.Page{Title: "T"}); err != nil {
			return fmt.Errorf("%s page: %w", lang, err)
		}
		s.pages[lang] = w.String()
	}
	return nil
}

func (s *ipmState) itEqualsGolden(name, product string) error {
	want, err := os.ReadFile(filepath.Join(ipmUI, "brand", "testdata", name))
	if err != nil {
		return fmt.Errorf("read the committed golden: %w", err)
	}
	var got strings.Builder
	for _, lang := range s.langs {
		h := s.headers[lang]
		if !strings.Contains(h, `<span class="brand-name">`+product+`</span>`) {
			return fmt.Errorf("%s header %q lacks the name %s", lang, h, product)
		}
		if !strings.Contains(h, `<use href="`+brand.Default().MarkHref()+`">`) || !strings.HasSuffix(brand.Default().MarkHref(), "#"+brand.DefaultMark) {
			return fmt.Errorf("%s header %q lacks the neutral mark %s", lang, h, brand.DefaultMark)
		}
		got.WriteString("== " + lang + " ==\n" + h + "\n")
	}
	if got.String() != string(want) {
		return fmt.Errorf("header differs from %s:\n%s", name, golden.Diff(string(want), got.String()))
	}
	return nil
}

func (s *ipmState) theShellPageCarriesTheHeader() error {
	for _, lang := range s.langs {
		page, h := s.pages[lang], s.headers[lang]
		if !strings.Contains(page, h) {
			return fmt.Errorf("%s page lacks the header %q:\n%s", lang, h, page)
		}
		if !strings.Contains(page, "<title>T · "+brand.DefaultName+"</title>") {
			return fmt.Errorf("%s page does not title %s:\n%s", lang, brand.DefaultName, page)
		}
		for _, p := range []string{assets.Favicon, assets.FaviconDark} {
			if !strings.Contains(page, `href="`+assets.URL(p)+`"`) {
				return fmt.Errorf("%s page lacks the favicon link %s", lang, assets.URL(p))
			}
		}
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_icons_and_product_mark(ctx *godog.ScenarioContext) {
	s := &ipmState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^the kit's icon references$`, s.theKitsIconReferences)
	ctx.Step(`^the sprite test runs$`, s.theSpriteTestRuns)
	ctx.Step(`^every referenced id exists in the recorded sprite$`, s.everyReferencedIDExists)
	ctx.Step(`^every sprite id is referenced$`, s.everySpriteIDIsReferenced)
	ctx.Step(`^the recorded sprites match their committed files and manifest rows$`, s.theRecordedSpritesMatch)

	ctx.Step(`^the shell header in "([^"]+)" and "([^"]+)"$`, s.theShellHeaderIn)
	ctx.Step(`^it is rendered$`, s.itIsRendered)
	ctx.Step(`^it equals "([^"]+)" with name "([^"]+)" and the neutral mark$`, s.itEqualsGolden)
	ctx.Step(`^the shell page's header carries the same mark and name in each language$`, s.theShellPageCarriesTheHeader)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_icons_and_product_mark(t *testing.T) {
	suite := godog.TestSuite{
		Name:                "dh_s_20_ui_shell_and_design_system_icons_and_product_mark",
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_icons_and_product_mark,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_icons_and_product_mark.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
