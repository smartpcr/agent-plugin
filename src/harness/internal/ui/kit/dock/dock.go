// Package dock is the side panel's tab arrangement (DH-D-UIKIT-6): one pane of
// tabs, or two side by side. Apply is the only code that computes a layout; the
// embedder stores a Layout per session, renders it, and sends every Intent with
// the revision it was rendered at.
package dock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Arrangements.
const (
	Single = "single"
	Split  = "split"
)

// Ops of an Intent.
const (
	Open    = "open"
	Close   = "close"
	Focus   = "focus"
	Move    = "move"
	SplitOp = "split"
	Merge   = "merge"
	Resize  = "resize"
)

// Ratio bounds of a split; DefaultRatio is a split's ratio when the intent
// names none.
const (
	MinRatio     = 0.2
	MaxRatio     = 0.8
	DefaultRatio = 0.5
)

// DefaultMaxTabs bounds the tabs of a layout when Limits names no bound.
const DefaultMaxTabs = 24

var (
	// ErrStale is an intent rendered at another revision than the layout's.
	ErrStale = errors.New("dock: stale intent")
	// ErrInvalid is an intent the layout cannot take, or a layout that breaks
	// its own rules.
	ErrInvalid = errors.New("dock: invalid")
)

// Layout is the arrangement. Panes[1] is used only when Arrangement is Split.
type Layout struct {
	Arrangement string  `json:"arrangement"`
	Ratio       float64 `json:"ratio,omitempty"`
	Panes       [2]Pane `json:"panes"`
	Rev         uint64  `json:"rev"`
}

// Pane is a list of tabs and the one shown.
type Pane struct {
	Tabs   []Tab  `json:"tabs"`
	Active string `json:"active,omitempty"`
}

// Tab is one thing open in the dock. ID names it in intents; Kind and Address
// say what it shows, so opening the same thing twice focuses the first.
type Tab struct {
	ID, Kind, Address string
	Title             kit.Text
}

// Intent is one change asked of a layout. Tab names the tab (by ID; for Open,
// the whole tab), Pane and Index where it goes (Index -1 is the end), Ratio a
// split's ratio, and Rev the revision the asker saw.
type Intent struct {
	Op    string  `json:"op"`
	Tab   Tab     `json:"tab"`
	Pane  int     `json:"pane"`
	Index int     `json:"index"`
	Ratio float64 `json:"ratio,omitempty"`
	Rev   uint64  `json:"rev"`
}

// Limits bound a layout.
type Limits struct {
	MaxTabs int // 0: DefaultMaxTabs
}

// New is the empty dock: one pane and no tabs.
func New() Layout { return Layout{Arrangement: Single} }

// Apply is l after in. A stale or invalid intent, or an invalid l, is an error
// and l itself; l is never changed in place.
func Apply(l Layout, in Intent, lim Limits) (Layout, error) {
	if err := l.Validate(lim); err != nil {
		return l, err
	}
	if in.Rev != l.Rev {
		return l, fmt.Errorf("%w: rendered at %d, layout at %d", ErrStale, in.Rev, l.Rev)
	}
	n := l.clone()
	if err := n.apply(in, lim); err != nil {
		return l, err
	}
	n.Rev = l.Rev + 1
	return n, nil
}

// Validate reports whether l keeps the rules: a known arrangement, at most the
// tab bound, unique ids and things (kind and address), an active tab in each
// used pane, no empty pane in a split and a split's ratio inside its bounds.
func (l Layout) Validate(lim Limits) error {
	switch l.Arrangement {
	case Single:
		if len(l.Panes[1].Tabs) != 0 || l.Panes[1].Active != "" || l.Ratio != 0 {
			return invalid("a single pane has a second pane or a ratio")
		}
	case Split:
		if l.Ratio < MinRatio || l.Ratio > MaxRatio {
			return invalid("ratio %v outside [%v, %v]", l.Ratio, MinRatio, MaxRatio)
		}
		if len(l.Panes[0].Tabs) == 0 || len(l.Panes[1].Tabs) == 0 {
			return invalid("a split has an empty pane")
		}
	default:
		return invalid("arrangement %q", l.Arrangement)
	}
	ids, things, total := map[string]bool{}, map[string]bool{}, 0
	for i := range l.used() {
		p := l.Panes[i]
		total += len(p.Tabs)
		active := p.Active == "" && len(p.Tabs) == 0
		for _, t := range p.Tabs {
			if t.ID == "" || t.Kind == "" || t.Address == "" {
				return invalid("tab %q lacks an id, a kind or an address", t.ID)
			}
			if ids[t.ID] || things[t.thing()] {
				return invalid("tab %q is open twice", t.ID)
			}
			ids[t.ID], things[t.thing()] = true, true
			active = active || p.Active == t.ID
		}
		if !active {
			return invalid("pane %d shows %q, which it does not hold", i, p.Active)
		}
	}
	if total > lim.max() {
		return invalid("%d tabs, at most %d", total, lim.max())
	}
	return nil
}

func (l *Layout) apply(in Intent, lim Limits) error {
	switch in.Op {
	case Open:
		return l.open(in, lim)
	case Close:
		p, i, ok := l.byID(in.Tab.ID)
		if !ok {
			return invalid("no tab %q", in.Tab.ID)
		}
		l.remove(p, i)
		return nil
	case Focus:
		p, _, ok := l.byID(in.Tab.ID)
		if !ok {
			return invalid("no tab %q", in.Tab.ID)
		}
		l.Panes[p].Active = in.Tab.ID
		return nil
	case Move:
		return l.move(in)
	case SplitOp:
		return l.split(in)
	case Merge:
		if l.Arrangement != Split {
			return invalid("nothing to merge")
		}
		l.merge()
		return nil
	case Resize:
		if l.Arrangement != Split {
			return invalid("a single pane has no ratio")
		}
		if !inRatio(in.Ratio) {
			return invalid("ratio %v outside [%v, %v]", in.Ratio, MinRatio, MaxRatio)
		}
		l.Ratio = in.Ratio
		return nil
	}
	return invalid("op %q", in.Op)
}

// open shows in.Tab: the tab already open on the same thing if there is one,
// else a new tab in in.Pane at in.Index.
func (l *Layout) open(in Intent, lim Limits) error {
	t := in.Tab
	if t.Kind == "" || t.Address == "" {
		return invalid("open without a kind and an address")
	}
	if p, i, ok := l.find(func(o Tab) bool { return o.thing() == t.thing() }); ok {
		l.Panes[p].Active = l.Panes[p].Tabs[i].ID
		return nil
	}
	if t.ID == "" {
		return invalid("open without an id")
	}
	if _, _, ok := l.byID(t.ID); ok {
		return invalid("tab %q is already open", t.ID)
	}
	if l.count() >= lim.max() {
		return invalid("at most %d tabs", lim.max())
	}
	return l.insert(in.Pane, in.Index, t)
}

// move puts tab in.Tab.ID at in.Index of in.Pane (-1: the end) and shows it. A
// pane it leaves empty merges away, taking the move with it.
func (l *Layout) move(in Intent) error {
	p, i, ok := l.byID(in.Tab.ID)
	if !ok {
		return invalid("no tab %q", in.Tab.ID)
	}
	to := in.Pane
	if to < 0 || to >= l.used() {
		return invalid("no pane %d", to)
	}
	room := len(l.Panes[to].Tabs)
	if p == to {
		room--
	}
	if in.Index < -1 || in.Index > room {
		return invalid("index %d in pane %d", in.Index, to)
	}
	t := l.Panes[p].Tabs[i]
	if p == to {
		// A reorder never leaves the pane empty, so it never merges.
		tabs := l.Panes[p].Tabs
		rest := append(tabs[:i:i], tabs[i+1:]...)
		at := in.Index
		if at < 0 {
			at = len(rest)
		}
		l.Panes[p].Tabs = append(rest[:at:at], append([]Tab{t}, rest[at:]...)...)
		l.Panes[p].Active = t.ID
		return nil
	}
	if l.remove(p, i) {
		to = 0
	}
	return l.insert(to, in.Index, t)
}

// split moves tab in.Tab.ID into a second pane.
func (l *Layout) split(in Intent) error {
	if l.Arrangement == Split {
		return invalid("already split")
	}
	_, i, ok := l.byID(in.Tab.ID)
	if !ok {
		return invalid("no tab %q", in.Tab.ID)
	}
	if len(l.Panes[0].Tabs) < 2 {
		return invalid("a split needs a second tab to leave behind")
	}
	r := in.Ratio
	if r == 0 {
		r = DefaultRatio
	}
	if !inRatio(r) {
		return invalid("ratio %v outside [%v, %v]", r, MinRatio, MaxRatio)
	}
	t := l.Panes[0].Tabs[i]
	l.remove(0, i)
	l.Arrangement, l.Ratio = Split, r
	return l.insert(1, -1, t)
}

// insert puts t into pane p at index at (-1: the end) and shows it.
func (l *Layout) insert(p, at int, t Tab) error {
	if p < 0 || p >= l.used() {
		return invalid("no pane %d", p)
	}
	tabs := l.Panes[p].Tabs
	if at < -1 || at > len(tabs) {
		return invalid("index %d in pane %d", at, p)
	}
	if at == -1 {
		at = len(tabs)
	}
	l.Panes[p].Tabs = append(tabs[:at:at], append([]Tab{t}, tabs[at:]...)...)
	l.Panes[p].Active = t.ID
	return nil
}

// remove takes tab i out of pane p, showing its neighbour if it was shown; a
// pane of a split left empty merges away, which remove reports.
func (l *Layout) remove(p, i int) (merged bool) {
	pane := &l.Panes[p]
	id := pane.Tabs[i].ID
	pane.Tabs = append(pane.Tabs[:i:i], pane.Tabs[i+1:]...)
	if pane.Active == id {
		pane.Active = ""
		if len(pane.Tabs) > 0 {
			pane.Active = pane.Tabs[min(i, len(pane.Tabs)-1)].ID
		}
	}
	if len(pane.Tabs) == 0 && l.Arrangement == Split {
		l.merge()
		return true
	}
	return false
}

func (l *Layout) merge() {
	a, b := l.Panes[0], l.Panes[1]
	if len(a.Tabs) == 0 {
		a.Active = b.Active
	}
	a.Tabs = append(a.Tabs[:len(a.Tabs):len(a.Tabs)], b.Tabs...)
	l.Panes = [2]Pane{a, {}}
	l.Arrangement, l.Ratio = Single, 0
}

func (l Layout) used() int {
	if l.Arrangement == Split {
		return 2
	}
	return 1
}

func (l Layout) count() int { return len(l.Panes[0].Tabs) + len(l.Panes[1].Tabs) }

func (l Layout) find(match func(Tab) bool) (pane, index int, ok bool) {
	for p := range l.used() {
		for i, t := range l.Panes[p].Tabs {
			if match(t) {
				return p, i, true
			}
		}
	}
	return 0, 0, false
}

func (l Layout) byID(id string) (int, int, bool) {
	return l.find(func(t Tab) bool { return t.ID == id })
}

func (l Layout) clone() Layout {
	for p := range l.Panes {
		l.Panes[p].Tabs = append([]Tab(nil), l.Panes[p].Tabs...)
	}
	return l
}

func (t Tab) thing() string { return t.Kind + "\x00" + t.Address }

func inRatio(r float64) bool { return r >= MinRatio && r <= MaxRatio }

func (lim Limits) max() int {
	if lim.MaxTabs > 0 {
		return lim.MaxTabs
	}
	return DefaultMaxTabs
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// tabJSON is a Tab on the wire: the title is a catalogue key with its
// arguments, or data.
type tabJSON struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"`
	Address   string  `json:"address"`
	TitleKey  msg.Key `json:"titleKey,omitempty"`
	TitleArgs []any   `json:"titleArgs,omitempty"`
	Title     string  `json:"title,omitempty"`
}

// MarshalJSON keeps the title, which kit.Text does not expose to encoding/json.
func (t Tab) MarshalJSON() ([]byte, error) {
	return json.Marshal(tabJSON{ID: t.ID, Kind: t.Kind, Address: t.Address,
		TitleKey: t.Title.Key(), TitleArgs: t.Title.Args(), Title: t.Title.Value()})
}

// UnmarshalJSON reads what MarshalJSON wrote.
func (t *Tab) UnmarshalJSON(b []byte) error {
	var w tabJSON
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&w); err != nil {
		return err
	}
	for i, a := range w.TitleArgs {
		arg, err := titleArg(a)
		if err != nil {
			return fmt.Errorf("dock: tab %s: title argument %d: %w", w.ID, i, err)
		}
		w.TitleArgs[i] = arg
	}
	*t = Tab{ID: w.ID, Kind: w.Kind, Address: w.Address, Title: kit.Verbatim(w.Title)}
	if w.TitleKey != "" {
		t.Title = kit.Msg(w.TitleKey, w.TitleArgs...)
	}
	return nil
}

// titleArg gives back a title argument as the message formats it: a whole
// number as an int (so %d still formats it), any other number as a float64,
// and a string or bool as itself. Anything else is no message argument.
func titleArg(a any) (any, error) {
	switch v := a.(type) {
	case json.Number:
		if n, err := strconv.ParseInt(string(v), 10, 0); err == nil {
			return int(n), nil
		}
		return v.Float64()
	case string, bool:
		return v, nil
	}
	return nil, invalid("%T is not a message argument", a)
}
