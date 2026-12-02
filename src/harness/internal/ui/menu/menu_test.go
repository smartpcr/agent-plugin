package menu_test

import (
	"bytes"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

func sessionMenu() menu.Menu {
	return menu.Menu{ID: "session-menu", Label: kit.Msg(msg.KitMoreActions), Items: []menu.Item{
		{ID: "rename", Label: kit.Verbatim("Rename"), Href: "/sessions/s1/rename"},
		{ID: "archive", Label: kit.Verbatim("Archive"), Do: &kit.Request{Route: "session.archive", Path: "/sessions/s1/archive", Token: "tok", Target: "#main"}},
		{Separator: true},
		{ID: "share", Label: kit.Verbatim("Share"), Reason: kit.Verbatim("Sharing is off on this host.")},
	}}
}

// fileMenu is the context menu a Registry resolved for a file, one
// contribution of which was left out.
func fileMenu() menu.Context {
	return menu.Context{ID: "file-menu", Label: kit.Verbatim("a.go"), Items: []menu.Item{
		{ID: "open", Label: kit.Verbatim("Open"), Href: "/w/files/a.go"},
		{Separator: true},
		{ID: "stage", Label: kit.Verbatim("Stage"), Do: &kit.Request{Route: "git.stage", Path: "/w/git/stage", Token: "tok"}},
	}, Omitted: []string{"lint"}}
}

func tabs() menu.Tabs {
	return menu.Tabs{ID: "views", Label: kit.Verbatim("Views"), Selected: 1, Tabs: []menu.Tab{
		{ID: "t-chat", Label: kit.Verbatim("Chat"), Href: "/s1?tab=chat", Panel: ui.SafeHTML{}},
		{ID: "t-files", Label: kit.Verbatim("Files"), Href: "/s1?tab=files"},
	}}
}

func pick() menu.PickList {
	return menu.PickList{ID: "model", Label: kit.Verbatim("Model"), Name: "model", Query: "ds",
		Options: []menu.Option{{Value: "deepseek-chat", Label: kit.Verbatim("DeepSeek Chat")}}, Results: 1,
		Filter: "/settings/model", Choose: kit.Request{Route: "settings.model", Path: "/settings/model", Token: "tok", Target: "#main"}}
}

func render(t *testing.T, lang string) string {
	t.Helper()
	var out strings.Builder
	rq := ui.Req{Lang: lang}
	for _, f := range []func(*bytes.Buffer) error{
		func(w *bytes.Buffer) error { return menu.Views.Menu.Render(w, rq, sessionMenu()) },
		func(w *bytes.Buffer) error { return menu.Views.Context.Render(w, rq, fileMenu()) },
		func(w *bytes.Buffer) error { return menu.Views.Tabs.Render(w, rq, tabs()) },
		func(w *bytes.Buffer) error { return menu.Views.PickList.Render(w, rq, pick()) },
	} {
		var w bytes.Buffer
		if err := f(&w); err != nil {
			t.Fatal(err)
		}
		got := w.String()
		if err := kit.Lint(`<main id="main">` + got + `</main>`); err != nil {
			t.Errorf("%s: %v\n%s", lang, err, got)
		}
		out.WriteString(got + "\n")
	}
	return out.String()
}

// The menu, the tab list and the pick list each draw their island around
// complete native markup: without script a menu is links and POST forms, a
// tab a link to the page with it selected, a pick list a GET filter form and a
// form of submit buttons; pinned in widgets.golden in English and Chinese.
//
//dsh:test DH-T-UIKIT-1, DH-T-UIKIT-4
func TestWidgetsDegradeWithoutScript(t *testing.T) {
	var all strings.Builder
	for _, lang := range []string{"en", "zh"} {
		got := render(t, lang)
		for _, want := range []string{
			`<k-menu class="k-menu" data-island>`,
			`popovertarget="session-menu"`, `aria-haspopup="menu"`, `aria-expanded="false"`,
			`role="menu" aria-labelledby="session-menu-open"`,
			`<a role="menuitem" class="k-menu-item" id="rename" href="/sessions/s1/rename">`,
			`method="post" action="/sessions/s1/archive"`, `name="_token" value="tok"`,
			`role="separator"`,
			`aria-disabled="true" aria-describedby="share-why"`,
			`<ul role="menu" class="k-menu-pop k-context" id="file-menu" aria-label="a.go">`,
			`method="post" action="/w/git/stage" data-route="git.stage"`,
			`id="file-menu-omitted" aria-disabled="true">`,
			`<k-tabs class="k-tabs" data-island>`, `role="tablist" class="k-tablist" id="views" aria-label="Views"`,
			`id="t-files" href="/s1?tab=files" aria-controls="t-files-panel" aria-selected="true"`,
			`aria-selected="false"`,
			`id="t-chat-panel" aria-labelledby="t-chat" hidden`, `id="t-files-panel" aria-labelledby="t-files"></div>`,
			`<k-combobox class="k-pick" data-island>`, `method="get" action="/settings/model"`,
			`role="combobox"`, `name="q" value="ds"`, `aria-controls="model-list"`,
			`role="listbox"`, `role="option" class="k-option" id="model-o0" name="model" value="deepseek-chat"`,
			`data-pick-filter`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s widgets lack %s:\n%s", lang, want, got)
			}
		}
		if strings.Contains(got, "tabindex") {
			t.Errorf("%s: the server draws a tabindex; only k-tabs and k-menu rove:\n%s", lang, got)
		}
		filter := got[strings.Index(got, `method="get"`):]
		if i := strings.Index(filter, "</form>"); strings.Contains(filter[:i], "_token") {
			t.Errorf("%s: the GET filter form carries the token into its URL", lang)
		}
		all.WriteString("== " + lang + " ==\n" + got)
	}
	golden.Assert(t, "widgets", all.String())
}

// A widget with bad ids, repeated ids, no rows, a selection outside its tabs,
// an unsafe address or a request without a token is refused and writes nothing.
//
//dsh:test DH-T-UIKIT-4
func TestWidgetsRefuse(t *testing.T) {
	en := ui.Req{Lang: "en"}
	check := func(name string, f func(*bytes.Buffer) error) {
		t.Helper()
		var w bytes.Buffer
		if err := f(&w); !errors.Is(err, kit.ErrInvalid) || w.Len() != 0 {
			t.Errorf("%s rendered %q, %v; want refused", name, w.String(), err)
		}
	}
	for name, f := range map[string]func(*menu.Menu){
		"no id":          func(m *menu.Menu) { m.ID = "" },
		"bad id":         func(m *menu.Menu) { m.ID = "1x" },
		"no items":       func(m *menu.Menu) { m.Items = nil },
		"only separator": func(m *menu.Menu) { m.Items = []menu.Item{{Separator: true}} },
		"dup id":         func(m *menu.Menu) { m.Items[1].ID = "rename" },
		"dup reason id":  func(m *menu.Menu) { m.Items[0].ID = "share-why" },
		"opener clash":   func(m *menu.Menu) { m.Items[0].ID = "session-menu-open" },
		"off origin":     func(m *menu.Menu) { m.Items[0].Href = "https://example.com/" },
		"no token":       func(m *menu.Menu) { m.Items[1].Do.Token = "" },
		"no label":       func(m *menu.Menu) { m.Items[0].Label = kit.Text{} },
	} {
		m := sessionMenu()
		f(&m)
		check("menu "+name, func(w *bytes.Buffer) error { return menu.Views.Menu.Render(w, en, m) })
	}
	for name, f := range map[string]func(*menu.Tabs){
		"no tabs":   func(s *menu.Tabs) { s.Tabs = nil },
		"selected":  func(s *menu.Tabs) { s.Selected = 2 },
		"negative":  func(s *menu.Tabs) { s.Selected = -1 },
		"off href":  func(s *menu.Tabs) { s.Tabs[0].Href = "//example.com/" },
		"dup panel": func(s *menu.Tabs) { s.Tabs[1].ID = "t-chat" },
	} {
		s := tabs()
		f(&s)
		check("tabs "+name, func(w *bytes.Buffer) error { return menu.Views.Tabs.Render(w, en, s) })
	}
	for name, f := range map[string]func(*menu.PickList){
		"query name":   func(p *menu.PickList) { p.Name = menu.FieldQuery },
		"token name":   func(p *menu.PickList) { p.Name = "_token" },
		"filter query": func(p *menu.PickList) { p.Filter = "/settings/model?x=1" },
		"filter off":   func(p *menu.PickList) { p.Filter = "https://example.com/" },
		"no token":     func(p *menu.PickList) { p.Choose.Token = "" },
		"no label":     func(p *menu.PickList) { p.Options[0].Label = kit.Text{} },
	} {
		p := pick()
		f(&p)
		check("pick list "+name, func(w *bytes.Buffer) error { return menu.Views.PickList.Render(w, en, p) })
	}
}

// Filter keeps the options whose label or value matches the query by the one
// pick-list rule, best match first, up to the limit, and counts every match.
//
//dsh:test DH-T-UIKIT-4
func TestFilterRanksByTheOneRule(t *testing.T) {
	opts := []menu.Option{
		{Value: "deepseek-chat", Label: kit.Verbatim("DeepSeek Chat")},
		{Value: "deepseek-reasoner", Label: kit.Verbatim("DeepSeek Reasoner")},
		{Value: "gpt", Label: kit.Msg(msg.KitFilter)},
		{Value: "rev-flow", Label: kit.Verbatim("Review flow")},
		{Value: "rv-fl", Label: kit.Verbatim("Rv fl")},
	}
	en := ui.Req{Lang: "en"}
	for _, c := range []struct {
		q     string
		limit int
		want  []string
		n     int
	}{
		{"", 0, []string{"deepseek-chat", "deepseek-reasoner", "gpt", "rev-flow", "rv-fl"}, 5},
		{"DSC", 0, []string{"deepseek-chat"}, 1},
		{"dsr", 0, []string{"deepseek-reasoner"}, 1},
		{"ds", 1, []string{"deepseek-chat"}, 2},
		{"flt", 0, []string{"gpt"}, 1},
		// A name prefix ranks above letters in order, though listed later.
		{"rv fl", 0, []string{"rv-fl", "rev-flow"}, 2},
		// Letters must start at a word start: "eek" is inside a word only.
		{"ekc", 0, nil, 0},
		{"zz", 0, nil, 0},
	} {
		got, n := menu.Filter(en, c.q, opts, c.limit)
		var vals []string
		for _, o := range got {
			vals = append(vals, o.Value)
		}
		if strings.Join(vals, ",") != strings.Join(c.want, ",") || n != c.n {
			t.Errorf("Filter(%q, %d) = %v, %d; want %v, %d", c.q, c.limit, vals, n, c.want, c.n)
		}
	}
}

// The kit's islands are the five kit modules, each a small ES module whose
// default export is the element class, pinned by its integrity.
//
//dsh:test DH-T-UIKIT-4
func TestIslandsAreTheKitModules(t *testing.T) {
	is := menu.Islands()
	if len(is) != len(assets.KitModules) {
		t.Fatalf("%d islands for %d kit modules", len(is), len(assets.KitModules))
	}
	for i, island := range is {
		p := assets.KitModules[i]
		if !strings.HasPrefix(island.Tag, "k-") || island.Module.URL != assets.URL(p) || island.Module.Integrity != assets.Integrity(p) || island.Fallback == nil {
			t.Errorf("island %d = %+v, want %s's module", i, island, p)
		}
		b, err := fs.ReadFile(assets.Files(), p)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > assets.KitModuleLimit || !strings.Contains(string(b), "export default class extends HTMLElement") {
			t.Errorf("%s: %d bytes (cap %d) or no element class", p, len(b), assets.KitModuleLimit)
		}
	}
}
