// Package dock is the region layout of the page frame (C72, DH-D-UIKIT-5;
// docs/harness/areas/ui-kit.md §6.1 "Frame"): how wide #nav, #main and #aside
// are at a frame width, and how an intent (open, close, collapse, expand,
// resize, swap) changes the stored state. It is pure: Arrange and Intent.Apply
// compute, and the stylesheet and kit/dock.js draw what they return from the
// <body> attributes Attrs writes.
//
// The layout rule: the navigation is 264 to 420 px wide (default 280), or a
// 56 px rail when collapsed, and from 768 to 1,023 px always the rail; the side
// panel opens at 45% of the frame, at least 300 px and at most 70%, and stays
// closed whenever #main would fall under 400 px beside it. Below 768 px the
// navigation is a modal drawer over the page, and an open side panel replaces
// #main at the full frame width instead of squeezing it. Phones are best
// effort and untested (U-K2-10, confirmed by m3-unconfirmed-defaults).
package dock

import (
	"errors"
	"fmt"
	"math"
	"strconv"
)

// The layout rule's limits, in CSS pixels.
const (
	NavMin     = 264
	NavMax     = 420
	NavDefault = 280
	NavRail    = 56
	AsideMin   = 300
	CentreMin  = 400
	// Narrow is the first frame width with columns; below it the navigation
	// is a drawer and the side panel swaps with #main.
	Narrow = 768
	// Wide is the first frame width at which the navigation may be a column
	// and a stored width applies; from Narrow to Wide-1 it is the rail.
	Wide = 1024
)

// AsideShare and AsideMaxShare are the side panel's opening and largest share
// of the frame.
const (
	AsideShare    = 0.45
	AsideMaxShare = 0.70
)

// Prefs is the stored "frame" preference of a principal (ui-kit.md §6.2): the
// widths a person set, 0 for the defaults, and whether the navigation is
// collapsed to its rail. A stored width is applied only from Wide upward.
type Prefs struct {
	NavWidth     int  `json:"navWidth,omitempty"`
	AsideWidth   int  `json:"asideWidth,omitempty"`
	NavCollapsed bool `json:"navCollapsed,omitempty"`
}

// State is what the page asks for: the preference, and the regions requested
// open. NavOpen is the drawer below Narrow and means nothing above it.
// MainFront brings #main back in front of an open side panel below Narrow.
type State struct {
	Prefs
	NavOpen   bool
	AsideOpen bool
	MainFront bool
}

// NavForm is how the navigation is drawn.
type NavForm string

// The navigation forms.
const (
	Column NavForm = "column"
	Rail   NavForm = "rail"
	Drawer NavForm = "drawer"
)

// Layout is the frame drawn at one width. Widths are the columns' widths; a
// region that is not drawn as a column has width 0.
type Layout struct {
	Frame int
	Nav   NavForm
	// NavWidth is the navigation column's width; 0 for the drawer.
	NavWidth int
	// DrawerOpen is the drawer shown as a modal over the page.
	DrawerOpen bool
	// Aside is the side panel drawn; AsideWidth its width.
	Aside      bool
	AsideWidth int
	// AsideFolded is the side panel requested open but kept closed so #main
	// keeps CentreMin.
	AsideFolded bool
	// Main is #main's width; MainHidden is #main behind a side panel that
	// replaced it below Narrow.
	Main       int
	MainHidden bool
}

// Arrange is the layout of s at frame width frame (negative is 0).
func Arrange(s State, frame int) Layout {
	frame = max(frame, 0)
	l := Layout{Frame: frame}
	if frame < Narrow {
		l.Nav, l.DrawerOpen = Drawer, s.NavOpen
		if s.AsideOpen && !s.MainFront {
			l.Aside, l.AsideWidth, l.MainHidden = true, frame, true
		} else {
			l.Main = frame
		}
		return l
	}
	switch {
	case frame < Wide || s.NavCollapsed:
		l.Nav, l.NavWidth = Rail, NavRail
	default:
		l.Nav, l.NavWidth = Column, navWidth(s.NavWidth)
	}
	l.Main = frame - l.NavWidth
	if s.AsideOpen {
		w := asideWidth(s.AsideWidth, frame)
		if l.Main-w < CentreMin {
			l.AsideFolded = true
		} else {
			l.Aside, l.AsideWidth, l.Main = true, w, l.Main-w
		}
	}
	return l
}

func navWidth(stored int) int {
	if stored == 0 {
		return NavDefault
	}
	return min(max(stored, NavMin), NavMax)
}

// The <body> attributes of a Body: the drawing contract between dock, the
// stylesheet and kit/dock.js (k-dock).
const (
	// AttrNav is "rail" when the navigation is collapsed; the stylesheet draws
	// the rail from Wide upward without script.
	AttrNav = "data-nav"
	// AttrNavWidth and AttrAsideWidth are the stored widths; k-dock applies
	// them from Wide upward and keeps the side panel closed where #main would
	// fall under CentreMin. Without script the default widths are drawn.
	AttrNavWidth   = "data-nav-width"
	AttrAsideWidth = "data-aside-width"
	// AttrMainFront brings #main in front of an open side panel below Narrow.
	AttrMainFront = "data-main-front"
)

// Body is what of a State the page's <body> carries: the rail, the stored widths
// clamped to the rule (0 for the defaults), and #main in front. NavOpen and
// AsideOpen are not on it: the drawer is #nav as the URL's fragment, and the
// side panel is open when #aside has content. A template writes it with the
// fixed names of Attrs.
type Body struct {
	Rail                 bool
	NavWidth, AsideWidth int
	MainFront            bool
}

// BodyOf is s's Body.
func BodyOf(s State) Body {
	b := Body{Rail: s.NavCollapsed, MainFront: s.MainFront}
	if s.NavWidth > 0 {
		b.NavWidth = navWidth(s.NavWidth)
	}
	if s.AsideWidth > 0 {
		b.AsideWidth = max(s.AsideWidth, AsideMin)
	}
	return b
}

// Attr is one <body> attribute; a valueless attribute has Value "".
type Attr struct{ Name, Value string }

// Attrs is s's Body as attributes; the zero state has none.
func Attrs(s State) []Attr {
	b, out := BodyOf(s), []Attr(nil)
	if b.Rail {
		out = append(out, Attr{AttrNav, "rail"})
	}
	if b.NavWidth > 0 {
		out = append(out, Attr{AttrNavWidth, strconv.Itoa(b.NavWidth)})
	}
	if b.AsideWidth > 0 {
		out = append(out, Attr{AttrAsideWidth, strconv.Itoa(b.AsideWidth)})
	}
	if b.MainFront {
		out = append(out, Attr{AttrMainFront, ""})
	}
	return out
}

// asideWidth is the side panel's width at frame: the stored width from Wide
// upward, else AsideShare of the frame, kept within AsideMin and AsideMaxShare.
func asideWidth(stored, frame int) int {
	w := int(math.Round(AsideShare * float64(frame)))
	if stored != 0 && frame >= Wide {
		w = stored
	}
	return min(max(w, AsideMin), int(AsideMaxShare*float64(frame)))
}

// AsideFrom is the narrowest frame width at which a side panel at its default
// width opens beside a navigation column nav px wide; the stylesheet keeps the
// panel closed below it (TestStylesheetFollowsDock).
func AsideFrom(nav int) int {
	f := nav + CentreMin + AsideMin
	for f-nav-asideWidth(0, f) < CentreMin {
		f++
	}
	return f
}

// Op is what an intent does.
type Op string

// The intents.
const (
	// Open opens the side panel, or the navigation drawer below Narrow.
	Open Op = "open"
	// Close closes the side panel or the navigation drawer.
	Close Op = "close"
	// Collapse folds the navigation to its rail and closes the drawer.
	Collapse Op = "collapse"
	// Expand unfolds the navigation from its rail.
	Expand Op = "expand"
	// Resize stores a region's width.
	Resize Op = "resize"
	// Swap exchanges #main and the open side panel below Narrow.
	Swap Op = "swap"
)

// Region is a region an intent names.
type Region string

// The regions an intent may name.
const (
	Nav   Region = "nav"
	Aside Region = "aside"
)

// ErrIntent wraps every refused intent.
var ErrIntent = errors.New("dock: intent refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrIntent, fmt.Sprintf(format, args...))
}

// Intent is one change a person asks for: Op on Region, Width for Resize.
type Intent struct {
	Op     Op     `json:"op"`
	Region Region `json:"region"`
	Width  int    `json:"width,omitempty"`
}

// Apply is s after in at frame width frame, and its layout. A refused intent
// returns an error wrapping ErrIntent, s unchanged and s's layout.
func (in Intent) Apply(s State, frame int) (State, Layout, error) {
	next, err := in.apply(s, frame)
	if err != nil {
		return s, Arrange(s, frame), err
	}
	return next, Arrange(next, frame), nil
}

func (in Intent) apply(s State, frame int) (State, error) {
	if frame < 0 {
		return s, refuse("frame width %d is negative", frame)
	}
	if in.Region != Nav && in.Region != Aside {
		return s, refuse("%s names region %q; want %q or %q", in.Op, in.Region, Nav, Aside)
	}
	switch in.Op {
	case Open, Close:
		open := in.Op == Open
		if in.Region == Nav {
			s.NavOpen = open
		} else {
			s.AsideOpen, s.MainFront = open, false
		}
	case Collapse, Expand:
		if in.Region != Nav {
			return s, refuse("%s applies to %q only", in.Op, Nav)
		}
		s.NavCollapsed, s.NavOpen = in.Op == Collapse, false
	case Resize:
		if in.Width <= 0 {
			return s, refuse("resize to %d px", in.Width)
		}
		if in.Region == Nav {
			s.NavWidth = min(max(in.Width, NavMin), NavMax)
			break
		}
		// The side panel concedes before the centre: a drag stops where #main
		// would fall under CentreMin, not past it.
		w := max(in.Width, AsideMin)
		if frame >= Wide {
			nav := Arrange(State{Prefs: s.Prefs}, frame).NavWidth
			w = min(w, int(AsideMaxShare*float64(frame)), max(frame-nav-CentreMin, AsideMin))
		}
		s.AsideWidth = w
	case Swap:
		if in.Region != Aside || frame >= Narrow || !s.AsideOpen {
			return s, refuse("swap needs an open side panel below %d px", Narrow)
		}
		s.MainFront = !s.MainFront
	default:
		return s, refuse("unknown op %q", in.Op)
	}
	return s, nil
}
