package dock_test

import (
	"bytes"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit/dock"
)

func cell(t *testing.T, s string) ui.SafeHTML {
	t.Helper()
	h, err := kit.Views.Data.HTML(ui.Req{}, kit.Data{Value: s})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func panes(t *testing.T, l dock.Layout, noSplit kit.Text) dock.Panes {
	cells := map[string]ui.SafeHTML{}
	for _, p := range l.Panes {
		for _, tb := range p.Tabs {
			cells[tb.ID] = cell(t, "body of "+tb.ID)
		}
	}
	return dock.Panes{ID: "dk", Label: kit.Verbatim("Editor"), Layout: l, Cells: cells, NoSplit: noSplit,
		Intent: kit.Request{Route: "session.dock", Path: "/sessions/s1/dock", Token: "tok", Target: "#main"}}
}

func tab(id string) dock.Tab {
	return dock.Tab{ID: id, Kind: "file", Address: id, Title: kit.Verbatim(id + ".go")}
}

// The dock draws a strip per used pane (a tablist whose selected tab is its
// pane's active one), one cell per tab naming its pane and hidden unless
// shown, a split control blocked with its reason when it cannot split, and
// every intent as a plain POST form with its token; pinned in panes.golden.
//
//dsh:test DH-T-UIKIT-14
func TestPanesDrawStripsCellsAndPlainForms(t *testing.T) {
	two := dock.Layout{Arrangement: dock.Split, Ratio: 0.4, Rev: 7, Panes: [2]dock.Pane{
		{Tabs: []dock.Tab{tab("a"), tab("b")}, Active: "b"}, {Tabs: []dock.Tab{tab("c")}, Active: "c"}}}
	one := dock.Layout{Arrangement: dock.Single, Rev: 2, Panes: [2]dock.Pane{{Tabs: []dock.Tab{tab("a")}, Active: "a"}}}
	pair := dock.Layout{Arrangement: dock.Single, Rev: 2, Panes: [2]dock.Pane{{Tabs: []dock.Tab{tab("a"), tab("b")}, Active: "a"}}}
	cases := []struct {
		name      string
		p         dock.Panes
		want, not []string
	}{
		{"split", panes(t, two, kit.Text{}), []string{
			`<div class="dockstrip" data-pane="0">`, `<div class="dockstrip" data-pane="1">`,
			`<k-panes class="k-panes" data-island id="dk"`, `role="tablist"`, `id="dk-tab-b" form="dk-focus-0" name="tab" value="b" aria-controls="dk-cell-b" aria-selected="true"`,
			`id="dk-tab-a" form="dk-focus-0" name="tab" value="a" aria-controls="dk-cell-a" aria-selected="false"`,
			`id="dk-cell-a" role="tabpanel" aria-labelledby="dk-tab-a" data-pane="0" hidden`,
			`id="dk-cell-b" role="tabpanel" aria-labelledby="dk-tab-b" data-pane="0">`,
			`id="dk-cell-c" role="tabpanel" aria-labelledby="dk-tab-c" data-pane="1">`,
			`<form id="dk-move-0" data-intent="move" method="post" action="/sessions/s1/dock" data-route="session.dock" hidden><input type="hidden" name="_token" value="tok"><input type="hidden" name="op" value="move"><input type="hidden" name="rev" value="7"><input type="hidden" name="pane" value="1">`,
			`form="dk-merge-1"`, `form="dk-close-1" name="tab" value="c"`, `data-ratio="0.4"`,
		}, []string{`aria-disabled`}},
		{"one tab", panes(t, one, kit.Text{}), []string{
			`aria-disabled="true" aria-describedby="dk-nosplit"`, `id="dk-nosplit">A split needs two tabs</span>`,
		}, []string{`data-pane="1"`, `form="dk-split-0"`}},
		{"refused", panes(t, pair, kit.Verbatim("Too narrow")), []string{`id="dk-nosplit">Too narrow</span>`}, []string{`form="dk-split-0"`}},
		{"can split", panes(t, pair, kit.Text{}), []string{`form="dk-split-0" name="tab" value="a"`}, []string{`aria-disabled`}},
	}
	var all strings.Builder
	for _, c := range cases {
		var w bytes.Buffer
		if err := dock.View.Render(&w, ui.Req{Lang: "en"}, c.p); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := w.String()
		if err := kit.Lint(`<main id="main">` + got + `</main>`); err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, got)
		}
		for _, s := range c.want {
			if !strings.Contains(got, s) {
				t.Errorf("%s lacks %s:\n%s", c.name, s, got)
			}
		}
		for _, s := range c.not {
			if strings.Contains(got, s) {
				t.Errorf("%s has %s:\n%s", c.name, s, got)
			}
		}
		if n := strings.Count(got, `role="tabpanel"`); n != strings.Count(got, `role="tab"`) {
			t.Errorf("%s: %d cells for %d tabs", c.name, n, strings.Count(got, `role="tab"`))
		}
		all.WriteString("== " + c.name + " ==\n" + got + "\n")
	}
	golden.Assert(t, "panes", all.String())
}

// A dock with a cell missing, an invalid layout or an intent without its token
// is refused and writes nothing.
func TestPanesRefuseWhatTheyCannotDraw(t *testing.T) {
	one := dock.Layout{Arrangement: dock.Single, Panes: [2]dock.Pane{{Tabs: []dock.Tab{tab("a")}, Active: "a"}}}
	nocell := panes(t, one, kit.Text{})
	nocell.Cells = nil
	notoken := panes(t, one, kit.Text{})
	notoken.Intent.Token = ""
	bad := panes(t, one, kit.Text{})
	bad.Layout.Panes[0].Active = "zz"
	for name, p := range map[string]dock.Panes{"no cell": nocell, "no token": notoken, "bad layout": bad} {
		var w bytes.Buffer
		if err := dock.View.Render(&w, ui.Req{Lang: "en"}, p); !errors.Is(err, kit.ErrInvalid) || w.Len() != 0 {
			t.Errorf("%s: err %v, wrote %q", name, err, w.String())
		}
	}
}

// A posted form reads back as the intent its control asked for; an unknown op
// or a field that is not a number is refused.
func TestReadIntentReadsWhatTheFormsPost(t *testing.T) {
	in, err := dock.ReadIntent(url.Values{"op": {"move"}, "tab": {"a"}, "rev": {"7"}, "pane": {"1"}, "index": {"-1"}, "_token": {"tok"}})
	if err != nil || !reflect.DeepEqual(in, dock.Intent{Op: dock.Move, Tab: dock.Tab{ID: "a"}, Pane: 1, Index: -1, Rev: 7}) {
		t.Fatalf("move: %+v %v", in, err)
	}
	if in, err := dock.ReadIntent(url.Values{"op": {"merge"}, "rev": {"3"}}); err != nil || in.Op != dock.Merge || in.Rev != 3 {
		t.Fatalf("merge: %+v %v", in, err)
	}
	for _, f := range []url.Values{
		{"op": {"open"}, "rev": {"1"}}, {"op": {"focus"}}, {"op": {"focus"}, "rev": {"-1"}},
		{"op": {"move"}, "rev": {"1"}, "pane": {"x"}},
	} {
		if _, err := dock.ReadIntent(f); !errors.Is(err, dock.ErrInvalid) {
			t.Errorf("%v: %v", f, err)
		}
	}
}
