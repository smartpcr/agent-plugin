package dock

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

func tab(n int) Tab {
	return Tab{ID: fmt.Sprintf("t%d", n), Kind: "file", Address: fmt.Sprintf("/f/%d", n), Title: kit.Verbatim(fmt.Sprintf("f%d", n))}
}

// DH-T-UIKIT-13: whatever intents arrive, a layout keeps its rules; a refused
// intent leaves the layout as it was, and a taken one moves its revision on.
func TestApplyKeepsTheRules(t *testing.T) {
	lim := Limits{MaxTabs: 6}
	ops := []string{Open, Open, Open, Close, Focus, Move, SplitOp, Merge, Resize, "swap"}
	for seed := range uint64(200) {
		r := rand.New(rand.NewPCG(seed, 13))
		l := New()
		for step := range 60 {
			in := Intent{Op: ops[r.IntN(len(ops))], Tab: tab(r.IntN(9)), Pane: r.IntN(3) - 1,
				Index: r.IntN(5) - 1, Ratio: r.Float64(), Rev: l.Rev}
			if r.IntN(10) == 0 {
				in.Rev = l.Rev + 1
				if r.IntN(2) == 0 {
					in.Rev = l.Rev - 1
				}
			}
			if in.Op != Open && r.IntN(2) == 0 {
				in.Tab = Tab{ID: in.Tab.ID}
			}
			before, _ := json.Marshal(l)
			next, err := Apply(l, in, lim)
			after, _ := json.Marshal(l)
			if string(before) != string(after) {
				t.Fatalf("seed %d step %d: Apply changed its argument", seed, step)
			}
			if err != nil {
				if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrStale) {
					t.Fatalf("seed %d step %d: %v is neither stale nor invalid", seed, step, err)
				}
				if !reflect.DeepEqual(next, l) {
					t.Fatalf("seed %d step %d: refused %+v but the layout changed", seed, step, in)
				}
				continue
			}
			if in.Rev != l.Rev {
				t.Fatalf("seed %d step %d: took %+v rendered at %d, layout at %d", seed, step, in, in.Rev, l.Rev)
			}
			if next.Rev != l.Rev+1 {
				t.Fatalf("seed %d step %d: revision %d after %d", seed, step, next.Rev, l.Rev)
			}
			if err := next.Validate(lim); err != nil {
				t.Fatalf("seed %d step %d: after %+v: %v\n%+v", seed, step, in, err, next)
			}
			if n := next.count(); n > lim.MaxTabs {
				t.Fatalf("seed %d step %d: %d tabs", seed, step, n)
			}
			roundTrip(t, next)
			l = next
		}
	}
}

func roundTrip(t *testing.T, l Layout) {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var back Layout
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	norm := func(l Layout) Layout {
		for p := range l.Panes {
			if len(l.Panes[p].Tabs) == 0 {
				l.Panes[p].Tabs = nil
			}
		}
		return l
	}
	if !reflect.DeepEqual(norm(back), norm(l)) {
		t.Fatalf("JSON round trip:\n got %+v\nwant %+v", back, l)
	}
}

func apply(t *testing.T, l Layout, in Intent) Layout {
	t.Helper()
	in.Rev = l.Rev
	n, err := Apply(l, in, Limits{})
	if err != nil {
		t.Fatalf("%+v: %v", in, err)
	}
	return n
}

func TestOpeningAnOpenAddressFocusesIt(t *testing.T) {
	l := New()
	for n := range 3 {
		l = apply(t, l, Intent{Op: Open, Tab: tab(n), Index: -1})
	}
	again := tab(0)
	again.ID = "other"
	l = apply(t, l, Intent{Op: Open, Tab: again, Index: -1})
	if got := len(l.Panes[0].Tabs); got != 3 {
		t.Fatalf("%d tabs after reopening /f/0, want 3", got)
	}
	if l.Panes[0].Active != "t0" {
		t.Fatalf("active %q after reopening /f/0, want t0", l.Panes[0].Active)
	}
}

func TestStaleAndInvalidIntentsAreRefused(t *testing.T) {
	l := apply(t, New(), Intent{Op: Open, Tab: tab(0), Index: -1})
	l = apply(t, l, Intent{Op: Open, Tab: tab(1), Index: -1})
	for name, in := range map[string]Intent{
		"stale":          {Op: Focus, Tab: tab(0), Rev: l.Rev - 1},
		"unknown op":     {Op: "explode", Rev: l.Rev},
		"ratio too high": {Op: SplitOp, Tab: tab(1), Ratio: 0.9, Rev: l.Rev},
		"last tab split": {Op: SplitOp, Tab: tab(5), Rev: l.Rev},
		"merge single":   {Op: Merge, Rev: l.Rev},
		"third pane":     {Op: Move, Tab: tab(0), Pane: 1, Rev: l.Rev},
	} {
		got, err := Apply(l, in, Limits{})
		if err == nil || !reflect.DeepEqual(got, l) {
			t.Errorf("%s: %v, layout %+v", name, err, got)
		}
	}
	if _, err := Apply(l, Intent{Op: Focus, Tab: tab(0), Rev: l.Rev - 1}, Limits{}); !errors.Is(err, ErrStale) {
		t.Errorf("a stale intent: %v, want ErrStale", err)
	}
}

func TestAPaneLeftEmptyMergesAway(t *testing.T) {
	l := New()
	for n := range 3 {
		l = apply(t, l, Intent{Op: Open, Tab: tab(n), Index: -1})
	}
	l = apply(t, l, Intent{Op: SplitOp, Tab: tab(2), Ratio: 0.3})
	if l.Arrangement != Split || l.Ratio != 0.3 || l.Panes[1].Active != "t2" {
		t.Fatalf("after split: %+v", l)
	}
	l = apply(t, l, Intent{Op: Move, Tab: tab(2), Pane: 0, Index: 0})
	if l.Arrangement != Single || l.Ratio != 0 || len(l.Panes[0].Tabs) != 3 || l.Panes[0].Tabs[0].ID != "t2" {
		t.Fatalf("moving the second pane's last tab out: %+v", l)
	}
}

func TestACatalogueTitleSurvivesJSON(t *testing.T) {
	l := apply(t, New(), Intent{Op: Open, Index: -1,
		Tab: Tab{ID: "k", Kind: "keys", Address: "/ui/keymap", Title: kit.Msg(msg.KeyhelpTitle)}})
	roundTrip(t, l)
}

// A title's message arguments keep their kind through JSON, so a numbered
// title still reads "Item 1" after the layout is stored and read back.
func TestATitleWithArgumentsSurvivesJSON(t *testing.T) {
	l := apply(t, New(), Intent{Op: Open, Index: -1,
		Tab: Tab{ID: "n", Kind: "file", Address: "/f/n", Title: kit.Msg(msg.GallerySampleItem, 1)}})
	roundTrip(t, l)
	b, _ := json.Marshal(l)
	var back Layout
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	want, _ := kit.Views.Text.HTML(ui.Req{Lang: "en"}, kit.Msg(msg.GallerySampleItem, 1))
	got, err := kit.Views.Text.HTML(ui.Req{Lang: "en"}, back.Panes[0].Tabs[0].Title)
	if err != nil || got.String() != want.String() || strings.Contains(got.String(), "%!") {
		t.Fatalf("title after JSON: %q (%v), want %q", got.String(), err, want.String())
	}
	var bad Layout
	if err := json.Unmarshal([]byte(`{"panes":[{"tabs":[{"id":"x","titleKey":"gallery.sample.item","titleArgs":[{"a":1}]}]}]}`), &bad); err == nil {
		t.Fatal("an object title argument was read")
	}
}

// A reorder inside the second pane of a split keeps the split, even when the
// tab is the pane's only one.
func TestReorderingASolePaneTabKeepsTheSplit(t *testing.T) {
	l := New()
	for n := range 3 {
		l = apply(t, l, Intent{Op: Open, Tab: tab(n), Index: -1})
	}
	l = apply(t, l, Intent{Op: SplitOp, Tab: tab(2)})
	for _, at := range []int{0, -1} {
		l = apply(t, l, Intent{Op: Move, Tab: tab(2), Pane: 1, Index: at})
		if l.Arrangement != Split || len(l.Panes[1].Tabs) != 1 || l.Panes[1].Active != "t2" {
			t.Fatalf("Move(t2, pane 1, %d) of the pane's only tab: %+v", at, l)
		}
	}
	l = apply(t, l, Intent{Op: Move, Tab: tab(0), Pane: 0, Index: 1})
	if l.Arrangement != Split || l.Panes[0].Tabs[1].ID != "t0" {
		t.Fatalf("reordering pane 0: %+v", l)
	}
}

// -1 is the only index meaning "the end"; any other negative index is refused
// and the layout stays as it was.
func TestANegativeIndexOtherThanTheEndIsRefused(t *testing.T) {
	l := apply(t, New(), Intent{Op: Open, Tab: tab(0), Index: -1})
	l = apply(t, l, Intent{Op: Open, Tab: tab(1), Index: -1})
	for _, in := range []Intent{
		{Op: Open, Tab: tab(2), Index: -2, Rev: l.Rev},
		{Op: Move, Tab: tab(0), Index: -2, Rev: l.Rev},
	} {
		got, err := Apply(l, in, Limits{})
		if !errors.Is(err, ErrInvalid) || !reflect.DeepEqual(got, l) {
			t.Errorf("%s at index -2: %v, layout %+v", in.Op, err, got)
		}
	}
}
