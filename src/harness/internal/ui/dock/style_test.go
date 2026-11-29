package dock_test

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dock"
)

// The page stylesheet draws dock's rule: its frame properties are dock's
// limits, its breakpoints are Narrow and Wide, and the side panel stays closed
// exactly over the widths where Arrange folds it at the default widths.
//
//dsh:test DH-T-UIKIT-12
func TestStylesheetFollowsDock(t *testing.T) {
	b, err := fs.ReadFile(assets.Files(), assets.Style)
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	rail, column := dock.AsideFrom(dock.NavRail), dock.AsideFrom(dock.NavDefault)
	for _, want := range []string{
		fmt.Sprintf("--frame-nav-min: %dpx;", dock.NavMin),
		fmt.Sprintf("--frame-nav-max: %dpx;", dock.NavMax),
		fmt.Sprintf("--frame-nav: %dpx;", dock.NavDefault),
		fmt.Sprintf("--frame-rail: %dpx;", dock.NavRail),
		fmt.Sprintf("--frame-aside-min: %dpx;", dock.AsideMin),
		fmt.Sprintf("--frame-aside-share: %.0fvw;", 100*dock.AsideShare),
		fmt.Sprintf("--frame-aside-max: %.0fvw;", 100*dock.AsideMaxShare),
		fmt.Sprintf("--frame-centre-min: %dpx;", dock.CentreMin),
		fmt.Sprintf("@media (min-width: %dpx) and (max-width: %dpx) {", dock.Narrow, dock.Wide-1),
		fmt.Sprintf("@media (min-width: %dpx) and (max-width: %dpx) {\n    body:not([data-dock]) #aside { display: none; }", dock.Narrow, rail-1),
		fmt.Sprintf("@media (min-width: %dpx) and (max-width: %dpx) {\n    body:not([data-dock]):not([%s=\"rail\"]) #aside { display: none; }",
			dock.Wide, column-1, dock.AttrNav),
		fmt.Sprintf("@media (min-width: %dpx) {\n    body[%s=\"rail\"] { grid-template-columns: var(--frame-rail) ", dock.Wide, dock.AttrNav),
		"body[data-aside-fold] #aside { display: none; }",
		fmt.Sprintf("@media (max-width: %dpx) {", dock.Narrow-1),
		fmt.Sprintf("body:not([%s]):has(#aside:not(:empty)) #main { display: none; }", dock.AttrMainFront),
		fmt.Sprintf("body[%s] #aside { display: none; }", dock.AttrMainFront),
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css lacks %q", want)
		}
	}
	for _, f := range []int{dock.Narrow, rail - 1, rail, dock.Wide, column - 1, column, 1920} {
		l := dock.Arrange(dock.State{AsideOpen: true}, f)
		closed := (f < rail) || (f >= dock.Wide && f < column)
		if l.AsideFolded != closed || (!closed && l.Main < dock.CentreMin) {
			t.Errorf("at %d px: %+v, stylesheet keeps the panel closed: %v", f, l, closed)
		}
	}
}
