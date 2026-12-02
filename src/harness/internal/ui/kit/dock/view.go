package dock

import (
	"embed"
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The fields of an intent form; the embedder's route decodes them into an
// Intent.
const (
	FieldOp    = "op"
	FieldTab   = "tab"
	FieldPane  = "pane"
	FieldIndex = "index"
	FieldRev   = "rev"
)

// ReadIntent is the intent a Panes form posted: its op, tab, revision and,
// for a move, the pane and index. It refuses an op no form posts and a field
// that is not a number.
func ReadIntent(f url.Values) (Intent, error) {
	in := Intent{Op: f.Get(FieldOp), Tab: Tab{ID: f.Get(FieldTab)}, Index: -1}
	switch in.Op {
	case Focus, Close, Move, SplitOp, Merge:
	default:
		return in, invalid("op %q", in.Op)
	}
	rev, err := strconv.ParseUint(f.Get(FieldRev), 10, 64)
	if err != nil {
		return in, invalid("rev %q", f.Get(FieldRev))
	}
	in.Rev = rev
	for _, n := range []struct {
		name string
		to   *int
	}{{FieldPane, &in.Pane}, {FieldIndex, &in.Index}} {
		if v := f.Get(n.name); v != "" {
			if *n.to, err = strconv.Atoi(v); err != nil {
				return in, invalid("%s %q", n.name, v)
			}
		}
	}
	return in, nil
}

// Panes is the dock's markup (DH-D-UIKIT-6): per pane a dockstrip (a tab list,
// a close button per tab and the pane's actions) and, after the strips, one
// dockcell per tab, each naming its pane and hidden unless shown. Every intent
// is a POST form to Intent, so the dock works without script.
type Panes struct {
	ID     string
	Label  kit.Text
	Layout Layout
	// Intent is the route the forms post to, with its form token.
	Intent kit.Request
	// Cells are the bodies, by tab id.
	Cells map[string]ui.SafeHTML
	// NoSplit, when set, is why the split control is blocked.
	NoSplit kit.Text
}

// PaneView is one used pane as the template draws it.
type PaneView struct {
	Index int
	Pane
}

// Used are the panes in use.
func (p Panes) Used() []PaneView {
	out := []PaneView{{0, p.Layout.Panes[0]}}
	if p.Layout.Arrangement == Split {
		out = append(out, PaneView{1, p.Layout.Panes[1]})
	}
	return out
}

// Cells in pane order, each with its pane and whether it is shown.
type CellView struct {
	Tab
	Pane  int
	Shown bool
}

// AllCells are every tab's cell.
func (p Panes) AllCells() []CellView {
	var out []CellView
	for _, pv := range p.Used() {
		for _, t := range pv.Tabs {
			out = append(out, CellView{t, pv.Index, t.ID == pv.Active})
		}
	}
	return out
}

// Body is the cell of tab id.
func (p Panes) Body(id string) template.HTML { return p.Cells[id].HTML() }

// TabID, CellID and FormID are the ids the dock writes.
func (p Panes) TabID(tab string) string  { return p.ID + "-tab-" + tab }
func (p Panes) CellID(tab string) string { return p.ID + "-cell-" + tab }
func (p Panes) FormID(op string, pane int) string {
	return fmt.Sprintf("%s-%s-%d", p.ID, op, pane)
}
func (p Panes) WhyID() string { return p.ID + "-nosplit" }

// Ops are the intents each pane has a form for.
func (p Panes) Ops() []string { return []string{Focus, Close, Move, SplitOp, Merge} }

// Other is the pane a move from pane i goes to.
func (Panes) Other(i int) int { return 1 - i }

// Split reports whether the layout has two panes.
func (p Panes) Split() bool { return p.Layout.Arrangement == Split }

// CanSplit reports whether the split control is live.
func (p Panes) CanSplit() bool {
	return !p.Split() && p.NoSplit.IsZero() && len(p.Layout.Panes[0].Tabs) > 1
}

// SplitReason is why the split control is blocked.
func (p Panes) SplitReason() kit.Text {
	if !p.NoSplit.IsZero() {
		return p.NoSplit
	}
	return kit.Msg(msg.KitDockOneTab)
}

// Texts of the controls.
func (Panes) CloseText() kit.Text { return kit.Msg(msg.KitDockClose) }
func (Panes) SplitText() kit.Text { return kit.Msg(msg.KitDockSplit) }
func (Panes) MergeText() kit.Text { return kit.Msg(msg.KitDockMerge) }
func (Panes) MoveText() kit.Text  { return kit.Msg(msg.KitDockMove) }

// Validate refuses a dock without an id or a label, an invalid layout, a tab
// id that is not an id, a tab without a title or a cell, and an intent request
// that is not a POST with its token.
func (p Panes) Validate() error {
	if p.ID == "" || (kit.Action{Opens: p.ID}).Validate() != nil || p.Label.IsZero() {
		return fmt.Errorf("%w: dock: %q needs an id and a label", kit.ErrInvalid, p.ID)
	}
	if err := p.Layout.Validate(Limits{}); err != nil {
		return fmt.Errorf("%w: dock: %v", kit.ErrInvalid, err)
	}
	if err := p.Intent.Validate(); err != nil || !p.Intent.IsPost() {
		return fmt.Errorf("%w: dock: the intent request is not a POST with its token: %v", kit.ErrInvalid, err)
	}
	for _, c := range p.AllCells() {
		if (kit.Action{Opens: p.CellID(c.ID)}).Validate() != nil || strings.ContainsAny(c.ID, " \"'<>&") {
			return fmt.Errorf("%w: dock: tab id %q is not an id", kit.ErrInvalid, c.ID)
		}
		if c.Title.IsZero() {
			return fmt.Errorf("%w: dock: tab %s has no title", kit.ErrInvalid, c.ID)
		}
		if _, ok := p.Cells[c.ID]; !ok {
			return fmt.Errorf("%w: dock: tab %s has no cell", kit.ErrInvalid, c.ID)
		}
	}
	return nil
}

//go:embed templates/*.tmpl
var files embed.FS

var set = template.Must(kit.Template("dock").ParseFS(files, "templates/*.tmpl"))

// View is the dock's registered view.
var View = ui.Register[Panes]("kit/panes", set)
