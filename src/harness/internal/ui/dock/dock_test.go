package dock_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dock"
)

var openAside = dock.Intent{Op: dock.Open, Region: dock.Aside}

// TC-09a: with the navigation at its 280 px default, an aside asked open
// opens at 45% of the frame only where #main keeps 400 px.
//
//dsh:test DH-T-UIKIT-12
func TestDockKeepsReadableCentre(t *testing.T) {
	for _, c := range []struct {
		frame, aside, main int
		open               bool
	}{
		{1024, 0, 744, false}, // 45% is 461 px and would leave #main 283 px
		{1280, 576, 424, true},
		{1920, 864, 776, true},
	} {
		s, l, err := openAside.Apply(dock.State{}, c.frame)
		if err != nil {
			t.Fatalf("%d: %v", c.frame, err)
		}
		if !s.AsideOpen {
			t.Errorf("%d: the request to open the aside was not kept", c.frame)
		}
		if l.Nav != dock.Column || l.NavWidth != dock.NavDefault {
			t.Errorf("%d: nav %s %d px, want a %d px column", c.frame, l.Nav, l.NavWidth, dock.NavDefault)
		}
		if l.Aside != c.open || l.AsideWidth != c.aside || l.Main != c.main || l.AsideFolded == c.open {
			t.Errorf("%d: aside %v %d px (folded %v), #main %d px; want aside %v %d px, #main %d px",
				c.frame, l.Aside, l.AsideWidth, l.AsideFolded, l.Main, c.open, c.aside, c.main)
		}
		if l.Main < dock.CentreMin || l.NavWidth+l.AsideWidth+l.Main != c.frame {
			t.Errorf("%d: %+v does not keep a %d px centre across the frame", c.frame, l, dock.CentreMin)
		}
	}
}

// TC-09a: below 768 px the navigation is a modal drawer and an open aside
// replaces #main at the full frame width; closing it gives #main back.
//
//dsh:test DH-T-UIKIT-12
func TestNarrowViewportSwaps(t *testing.T) {
	for _, frame := range []int{360, 767} {
		s, _, err := dock.Intent{Op: dock.Open, Region: dock.Nav}.Apply(dock.State{}, frame)
		if err != nil {
			t.Fatal(err)
		}
		s, l, err := openAside.Apply(s, frame)
		if err != nil {
			t.Fatal(err)
		}
		if l.Nav != dock.Drawer || l.NavWidth != 0 || !l.DrawerOpen {
			t.Errorf("%d: nav %s %d px (open %v), want an open drawer and no column", frame, l.Nav, l.NavWidth, l.DrawerOpen)
		}
		if !l.Aside || l.AsideWidth != frame || !l.MainHidden || l.Main != 0 {
			t.Errorf("%d: %+v, want the aside over the whole frame and #main hidden", frame, l)
		}
		s, l, err = dock.Intent{Op: dock.Swap, Region: dock.Aside}.Apply(s, frame)
		if err != nil || l.Aside || l.Main != frame || !s.AsideOpen {
			t.Errorf("%d: swap = %+v, %v; want #main in front and the aside still requested", frame, l, err)
		}
		_, l, err = dock.Intent{Op: dock.Close, Region: dock.Aside}.Apply(s, frame)
		if err != nil || l.Aside || l.MainHidden || l.Main != frame {
			t.Errorf("%d: after close %+v, %v; want #main at %d px", frame, l, err, frame)
		}
	}
}

// Collapse folds the navigation to its rail, which it always is from 768 to
// 1,023 px; resizing clamps to the rule, and the aside concedes before #main.
//
//dsh:test DH-T-UIKIT-12
func TestCollapseAndResize(t *testing.T) {
	s, l, err := dock.Intent{Op: dock.Collapse, Region: dock.Nav}.Apply(dock.State{NavOpen: true}, 1280)
	if err != nil || l.Nav != dock.Rail || l.NavWidth != dock.NavRail || !s.NavCollapsed || s.NavOpen {
		t.Errorf("collapse = %+v %+v, %v", s, l, err)
	}
	if _, l, _ = (dock.Intent{Op: dock.Expand, Region: dock.Nav}).Apply(s, 1280); l.Nav != dock.Column {
		t.Errorf("expand = %+v", l)
	}
	if l := dock.Arrange(dock.State{}, 900); l.Nav != dock.Rail || l.Main != 900-dock.NavRail {
		t.Errorf("900 px = %+v, want the rail", l)
	}
	for in, want := range map[int]int{100: dock.NavMin, 300: 300, 999: dock.NavMax} {
		s, _, err := dock.Intent{Op: dock.Resize, Region: dock.Nav, Width: in}.Apply(dock.State{}, 1280)
		if err != nil || s.NavWidth != want {
			t.Errorf("nav resize %d = %d, %v; want %d", in, s.NavWidth, err, want)
		}
	}
	// 1280 - 280 - 400 leaves the aside 600 px at most.
	s, l, err = dock.Intent{Op: dock.Resize, Region: dock.Aside, Width: 900}.Apply(dock.State{AsideOpen: true}, 1280)
	if err != nil || s.AsideWidth != 600 || l.AsideWidth != 600 || l.Main != dock.CentreMin {
		t.Errorf("aside resize = %+v %+v, %v; want 600 px and #main 400 px", s, l, err)
	}
	if s, _, _ := (dock.Intent{Op: dock.Resize, Region: dock.Aside, Width: 10}).Apply(dock.State{}, 1280); s.AsideWidth != dock.AsideMin {
		t.Errorf("aside resize 10 = %d, want %d", s.AsideWidth, dock.AsideMin)
	}
	// A stored width is ignored below Wide and clamped to 70% above it.
	if l := dock.Arrange(dock.State{Prefs: dock.Prefs{AsideWidth: 2000}, AsideOpen: true}, 2400); l.AsideWidth != 1680 {
		t.Errorf("stored 2000 px at 2400 = %d, want 1680", l.AsideWidth)
	}
}

// A refused intent changes nothing.
//
//dsh:test DH-T-UIKIT-12
func TestRefusedIntents(t *testing.T) {
	start := dock.State{AsideOpen: true, Prefs: dock.Prefs{NavWidth: 300}}
	for _, c := range []struct {
		in    dock.Intent
		frame int
	}{
		{dock.Intent{Op: "fold", Region: dock.Nav}, 1280},
		{dock.Intent{Op: dock.Open, Region: "main"}, 1280},
		{dock.Intent{Op: dock.Collapse, Region: dock.Aside}, 1280},
		{dock.Intent{Op: dock.Resize, Region: dock.Nav}, 1280},
		{dock.Intent{Op: dock.Swap, Region: dock.Aside}, 1280},
		{dock.Intent{Op: dock.Swap, Region: dock.Aside}, -1},
	} {
		s, l, err := c.in.Apply(start, c.frame)
		if !errors.Is(err, dock.ErrIntent) || s != start || l != dock.Arrange(start, c.frame) {
			t.Errorf("%+v at %d = %+v, %v; want refused and unchanged", c.in, c.frame, s, err)
		}
	}
	if _, _, err := (dock.Intent{Op: dock.Swap, Region: dock.Aside}).Apply(dock.State{}, 360); !errors.Is(err, dock.ErrIntent) {
		t.Errorf("swap with no aside open = %v", err)
	}
}

// Attrs writes what the stylesheet and k-dock draw: the rail, the stored widths
// clamped to the rule, and #main in front; the zero state writes nothing.
//
//dsh:test DH-T-UIKIT-12
func TestAttrsCarryTheState(t *testing.T) {
	if got := dock.Attrs(dock.State{AsideOpen: true, NavOpen: true}); len(got) != 0 {
		t.Errorf("open regions alone wrote %v", got)
	}
	s := dock.State{Prefs: dock.Prefs{NavWidth: 900, AsideWidth: 120, NavCollapsed: true}, MainFront: true}
	want := []dock.Attr{{dock.AttrNav, "rail"}, {dock.AttrNavWidth, "420"}, {dock.AttrAsideWidth, "300"}, {dock.AttrMainFront, ""}}
	if got := dock.Attrs(s); !slices.Equal(got, want) {
		t.Errorf("Attrs = %v, want %v", got, want)
	}
}
