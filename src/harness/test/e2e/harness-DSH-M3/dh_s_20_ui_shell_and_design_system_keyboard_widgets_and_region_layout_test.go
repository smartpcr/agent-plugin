//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_keyboard_widgets_and_region_layout.feature:
// Stage 3.11, ui.dock and ui.frame (C72). The region layout is proven on the
// real pure model: dock.Intent.Apply from a zero (default) frame state at each
// frame width, reading the returned dock.Layout (TC-09a). The confirm dialog is
// rendered in-process through frame.Views.Confirm in English and Chinese and
// compared byte for byte with the committed
// internal/ui/frame/testdata/dialog.golden (TC-08g). Nothing skips.

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/frame"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
)

// kwrFrameTestdata is internal/ui/frame/testdata, from this package's directory.
var kwrFrameTestdata = filepath.Join("..", "..", "..", "internal", "ui", "frame", "testdata")

type kwrResult struct {
	frame  int
	state  dock.State
	layout dock.Layout
}

type kwrState struct {
	start   dock.State
	results []kwrResult
	dialog  frame.Confirm
	render  string
	byLang  map[string]string
}

func kwrFrames(table *godog.Table) ([]int, error) {
	if table == nil || len(table.Rows) < 2 || table.Rows[0].Cells[0].Value != "frame" {
		return nil, fmt.Errorf("want a table with a \"frame\" header and at least one row")
	}
	var out []int
	for _, r := range table.Rows[1:] {
		n, err := strconv.Atoi(strings.TrimSpace(r.Cells[0].Value))
		if err != nil {
			return nil, fmt.Errorf("frame %q: %w", r.Cells[0].Value, err)
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *kwrState) navDefault() error {
	s.start = dock.State{}
	l := dock.Arrange(s.start, dock.Wide)
	if l.Nav != dock.Column || l.NavWidth != 280 || dock.NavDefault != 280 {
		return fmt.Errorf("the default navigation at %d px is %s %d px; want column 280 px", dock.Wide, l.Nav, l.NavWidth)
	}
	return nil
}

func (s *kwrState) apply(st dock.State, f int, in dock.Intent) (dock.State, dock.Layout, error) {
	next, l, err := in.Apply(st, f)
	if err != nil {
		return st, l, fmt.Errorf("%s %s at %d px refused: %w", in.Op, in.Region, f, err)
	}
	if want := dock.Arrange(next, f); want != l {
		return st, l, fmt.Errorf("%s %s at %d px returned %+v, but Arrange of its state is %+v", in.Op, in.Region, f, l, want)
	}
	return next, l, nil
}

func (s *kwrState) openAside(table *godog.Table) error {
	frames, err := kwrFrames(table)
	if err != nil {
		return err
	}
	s.results = nil
	for _, f := range frames {
		st, l, err := s.apply(s.start, f, dock.Intent{Op: dock.Open, Region: dock.Aside})
		if err != nil {
			return err
		}
		if !st.AsideOpen {
			return fmt.Errorf("at %d px the stored state does not ask for the aside", f)
		}
		s.results = append(s.results, kwrResult{f, st, l})
	}
	return nil
}

func (s *kwrState) result(f int) (kwrResult, error) {
	for _, r := range s.results {
		if r.frame == f {
			return r, nil
		}
	}
	return kwrResult{}, fmt.Errorf("no layout was evaluated at %d px", f)
}

func (s *kwrState) layoutsAre(table *godog.Table) error {
	if len(table.Rows) < 2 {
		return fmt.Errorf("an empty expectation table")
	}
	head := map[string]int{}
	for i, c := range table.Rows[0].Cells {
		head[c.Value] = i
	}
	for _, k := range []string{"frame", "nav", "navWidth", "aside", "asideWidth", "main"} {
		if _, ok := head[k]; !ok {
			return fmt.Errorf("the table has no %q column", k)
		}
	}
	if len(table.Rows)-1 != len(s.results) {
		return fmt.Errorf("%d expected rows for %d evaluated widths", len(table.Rows)-1, len(s.results))
	}
	for _, row := range table.Rows[1:] {
		cell := func(k string) string { return row.Cells[head[k]].Value }
		num := func(k string) (int, error) {
			n, err := strconv.Atoi(cell(k))
			if err != nil {
				return 0, fmt.Errorf("the %q cell %q is not an integer: %w", k, cell(k), err)
			}
			return n, nil
		}
		f, err := num("frame")
		if err != nil {
			return err
		}
		r, err := s.result(f)
		if err != nil {
			return err
		}
		l := r.layout
		navW, err := num("navWidth")
		if err != nil {
			return err
		}
		asideW, err := num("asideWidth")
		if err != nil {
			return err
		}
		main, err := num("main")
		if err != nil {
			return err
		}
		var open bool
		switch cell("aside") {
		case "open":
			open = true
		case "closed":
			open = false
		default:
			return fmt.Errorf("at %d px the aside cell is %q; want open or closed", f, cell("aside"))
		}
		if string(l.Nav) != cell("nav") || l.NavWidth != navW {
			return fmt.Errorf("at %d px nav is %s %d px; want %s %d px", f, l.Nav, l.NavWidth, cell("nav"), navW)
		}
		if l.Aside != open || l.AsideWidth != asideW {
			return fmt.Errorf("at %d px aside drawn=%v %d px; want %s %d px (%+v)", f, l.Aside, l.AsideWidth, cell("aside"), asideW, l)
		}
		if l.AsideFolded != !open {
			return fmt.Errorf("at %d px AsideFolded=%v; a requested aside that is %s must fold=%v", f, l.AsideFolded, cell("aside"), !open)
		}
		if l.Main != main || l.MainHidden {
			return fmt.Errorf("at %d px #main is %d px (hidden %v); want %d px shown", f, l.Main, l.MainHidden, main)
		}
		if sum := l.NavWidth + l.AsideWidth + l.Main; sum != f {
			return fmt.Errorf("at %d px the columns add up to %d px", f, sum)
		}
	}
	return nil
}

func (s *kwrState) wouldHaveLeft(f int, region string, px int) error {
	if region != "#main" {
		return fmt.Errorf("unknown region %q", region)
	}
	r, err := s.result(f)
	if err != nil {
		return err
	}
	aside := int(math.Round(dock.AsideShare * float64(f)))
	if left := f - r.layout.NavWidth - aside; left != px {
		return fmt.Errorf("at %d px a %d px aside beside a %d px nav leaves #main %d px; want %d", f, aside, r.layout.NavWidth, left, px)
	}
	if px >= dock.CentreMin {
		return fmt.Errorf("%d px is not below the %d px centre minimum", px, dock.CentreMin)
	}
	if r.layout.Aside || !r.layout.AsideFolded {
		return fmt.Errorf("at %d px the aside was drawn anyway: %+v", f, r.layout)
	}
	return nil
}

func (s *kwrState) mainAtLeast(region string, px int) error {
	if region != "#main" {
		return fmt.Errorf("unknown region %q", region)
	}
	if len(s.results) == 0 {
		return fmt.Errorf("no layout was evaluated")
	}
	for _, r := range s.results {
		if r.layout.MainHidden || r.layout.Main < px {
			return fmt.Errorf("at %d px #main is %d px (hidden %v); want at least %d", r.frame, r.layout.Main, r.layout.MainHidden, px)
		}
	}
	return nil
}

func (s *kwrState) openNavAndAside(table *godog.Table) error {
	frames, err := kwrFrames(table)
	if err != nil {
		return err
	}
	s.results = nil
	for _, f := range frames {
		if f >= dock.Narrow {
			return fmt.Errorf("%d px is not a narrow viewport (below %d px)", f, dock.Narrow)
		}
		st, _, err := s.apply(s.start, f, dock.Intent{Op: dock.Open, Region: dock.Nav})
		if err != nil {
			return err
		}
		st, l, err := s.apply(st, f, dock.Intent{Op: dock.Open, Region: dock.Aside})
		if err != nil {
			return err
		}
		s.results = append(s.results, kwrResult{f, st, l})
	}
	return nil
}

func (s *kwrState) navIsDrawer() error {
	for _, r := range s.results {
		l := r.layout
		if l.Nav != dock.Drawer || !l.DrawerOpen || l.NavWidth != 0 {
			return fmt.Errorf("at %d px nav is %s (open %v, %d px wide); want an open modal drawer, not a column", r.frame, l.Nav, l.DrawerOpen, l.NavWidth)
		}
	}
	return nil
}

func (s *kwrState) asideFull(region string) error {
	if region != "#main" {
		return fmt.Errorf("unknown region %q", region)
	}
	for _, r := range s.results {
		l := r.layout
		if !l.Aside || l.AsideWidth != r.frame || l.AsideFolded {
			return fmt.Errorf("at %d px aside drawn=%v %d px (folded %v); want the full frame", r.frame, l.Aside, l.AsideWidth, l.AsideFolded)
		}
		if !l.MainHidden || l.Main != 0 {
			return fmt.Errorf("at %d px #main is %d px (hidden %v); want hidden behind the aside", r.frame, l.Main, l.MainHidden)
		}
	}
	return nil
}

func (s *kwrState) closeAside() error {
	for i, r := range s.results {
		st, l, err := s.apply(r.state, r.frame, dock.Intent{Op: dock.Close, Region: dock.Aside})
		if err != nil {
			return err
		}
		s.results[i] = kwrResult{r.frame, st, l}
	}
	return nil
}

func (s *kwrState) mainFull(region string) error {
	if region != "#main" {
		return fmt.Errorf("unknown region %q", region)
	}
	for _, r := range s.results {
		l := r.layout
		if l.Main != r.frame || l.MainHidden || l.Aside || l.AsideWidth != 0 {
			return fmt.Errorf("at %d px after closing the aside: %+v; want #main at the full frame", r.frame, l)
		}
	}
	return nil
}

func (s *kwrState) givenConfirm() error {
	s.dialog = frame.Confirm{
		ID:     "confirm-delete",
		Title:  kit.Verbatim("Delete this session?"),
		Body:   kit.Verbatim("Its messages are removed from this host."),
		Label:  kit.Verbatim("Delete"),
		Danger: true,
		Do:     kit.Request{Route: "session.delete", Path: "/sessions/s1/delete", Token: "tok", Target: "#main"},
		Back:   "/sessions/s1",
	}
	return s.dialog.Validate()
}

func (s *kwrState) renderDialog() error {
	var all strings.Builder
	s.byLang = map[string]string{}
	for _, lang := range []string{"en", "zh"} {
		var w bytes.Buffer
		if err := frame.Views.Confirm.Render(&w, ui.Req{Lang: lang}, s.dialog); err != nil {
			return fmt.Errorf("render %s: %w", lang, err)
		}
		s.byLang[lang] = w.String()
		all.WriteString("== " + lang + " ==\n" + w.String() + "\n")
	}
	s.render = all.String()
	return nil
}

func (s *kwrState) isLabelledDialog(tag string) error {
	if tag != "<dialog>" {
		return fmt.Errorf("unknown element %q", tag)
	}
	for lang, got := range s.byLang {
		for _, want := range []string{
			`<dialog class="k-dialog" id="confirm-delete" data-modal open role="alertdialog" aria-labelledby="confirm-delete-title" aria-describedby="confirm-delete-desc">`,
			`<h2 class="k-dialog-title" id="confirm-delete-title">Delete this session?</h2>`,
			`<p class="k-dialog-body" id="confirm-delete-desc">`,
			`</dialog>`,
		} {
			if !strings.Contains(got, want) {
				return fmt.Errorf("%s confirm lacks %s:\n%s", lang, want, got)
			}
		}
		if err := kit.Lint(`<div id="dialogs">` + got + `</div><main id="main"></main>`); err != nil {
			return fmt.Errorf("%s confirm fails the kit lint: %w", lang, err)
		}
	}
	return nil
}

func (s *kwrState) plainForm() error {
	for lang, got := range s.byLang {
		for _, want := range []string{
			`<form class="k-dialog-actions" method="post" action="/sessions/s1/delete"`,
			`<input type="hidden" name="_token" value="tok">`,
			`id="confirm-delete-cancel" data-variant="outline" data-size="md" href="/sessions/s1" autofocus>`,
			`<button type="submit" id="confirm-delete-ok"`,
			`<form class="k-dialog-close" method="dialog">`,
		} {
			if !strings.Contains(got, want) {
				return fmt.Errorf("%s confirm lacks the no-script fallback %s:\n%s", lang, want, got)
			}
		}
	}
	return nil
}

func (s *kwrState) equalsGolden(name string) error {
	file := filepath.Join(kwrFrameTestdata, name)
	want, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read committed golden %s: %w", filepath.ToSlash(file), err)
	}
	if !bytes.Equal(want, []byte(s.render)) {
		return fmt.Errorf("the rendered confirm differs from %s:\n%s", filepath.ToSlash(file), golden.Diff(string(want), s.render))
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_keyboard_widgets_and_region_layout(ctx *godog.ScenarioContext) {
	s := &kwrState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = kwrState{}
		return c, nil
	})
	ctx.Step(`^the navigation at its 280 px default$`, s.navDefault)
	ctx.Step(`^the aside is requested open at each frame width with Intent\.Apply$`, s.openAside)
	ctx.Step(`^the resulting layouts are$`, s.layoutsAre)
	ctx.Step(`^at (\d+) px opening the aside at 45% would have left "([^"]+)" (\d+) px$`, s.wouldHaveLeft)
	ctx.Step(`^"([^"]+)" is at least (\d+) px wide in every resulting layout$`, s.mainAtLeast)
	ctx.Step(`^the nav and the aside are requested open at each frame width with Intent\.Apply$`, s.openNavAndAside)
	ctx.Step(`^the navigation is an open modal drawer and not a column at every width$`, s.navIsDrawer)
	ctx.Step(`^the aside occupies the full frame width with "([^"]+)" hidden behind it$`, s.asideFull)
	ctx.Step(`^the aside is closed with Intent\.Apply$`, s.closeAside)
	ctx.Step(`^"([^"]+)" is shown at the full frame width and no aside is drawn$`, s.mainFull)
	ctx.Step(`^the confirm dialog partial for deleting a session$`, s.givenConfirm)
	ctx.Step(`^it is rendered in English and Chinese$`, s.renderDialog)
	ctx.Step(`^it is a "([^"]+)" labelled by its heading and described by its body$`, s.isLabelledDialog)
	ctx.Step(`^its request is a plain POST form fallback with a Cancel link back$`, s.plainForm)
	ctx.Step(`^the rendering equals "([^"]+)"$`, s.equalsGolden)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_keyboard_widgets_and_region_layout(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_keyboard_widgets_and_region_layout,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_keyboard_widgets_and_region_layout.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the keyboard widgets and region layout scenarios failed")
	}
}
