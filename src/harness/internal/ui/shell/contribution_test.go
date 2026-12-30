package shell_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Rule 5 (TC-08a): a One region has one writer. #header declared One by ui.shell
// takes ui.shell's own contributions, also from a fiber below it, and a feature's
// contribution fails its load naming the region and the owner.
//
//dsh:test DH-T-UICORE-4
func TestSecondWriterForAOneRegionFailsAtLoad(t *testing.T) {
	root, s := testkit.Tree(t), shell.New()
	text := func(v string) func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
		return func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) { return mark(v), nil }
	}
	owner, err := root.Apply(shell.Name, func(c *cordis.Context) error {
		if err := s.Declare(c, shell.Region{Name: shell.RegionHeader, Kind: shell.One, Phases: []string{"override", "default"}}); err != nil {
			return err
		}
		if err := s.Contribute(c, shell.Contribution{Region: shell.RegionHeader, ID: "title", Phase: "default", Render: text("title")}); err != nil {
			return err
		}
		sub, err := c.Apply("ui.shell.part", func(c *cordis.Context) error {
			return s.Contribute(c, shell.Contribution{Region: shell.RegionHeader, ID: "part", Phase: "override", Render: text("part")})
		})
		if err != nil {
			return err
		}
		return sub.Wait()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Wait(); err != nil {
		t.Fatalf("the owner's own contributions to its One region were refused: %v", err)
	}
	before := s.Epoch()

	// Every way a feature can write to the region is refused for ownership first,
	// also when its entry would otherwise fail for a reused id, a phase the
	// region lacks, a Match, or no id.
	for _, c := range []shell.Contribution{
		{Region: shell.RegionHeader, ID: "intruder", Phase: "override", Render: text("intruder")},
		{Region: shell.RegionHeader, ID: "title", Phase: "default", Render: text("intruder")},
		{Region: shell.RegionHeader, ID: "intruder", Phase: "late", Render: text("intruder")},
		{Region: shell.RegionHeader, ID: "intruder", Match: func(ui.Req, shell.Scope) bool { return true }},
		{Region: shell.RegionHeader, Render: text("intruder")},
	} {
		f, err := root.Apply("feature", func(ctx *cordis.Context) error { return s.Contribute(ctx, c) })
		if err != nil {
			t.Fatal(err)
		}
		err = f.Wait()
		if err == nil {
			t.Fatalf("a feature's contribution %+v to ui.shell's One region loaded", c)
		}
		for _, want := range []string{`"` + shell.RegionHeader + `"`, `"` + shell.Name + `"`, "one writer per region"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("contribution id %q phase %q: load error %q does not name %s", c.ID, c.Phase, err, want)
			}
		}
		f.Dispose()
	}
	if s.Epoch() != before {
		t.Errorf("a refused contribution moved the epoch from %d to %d", before, s.Epoch())
	}
	if got := s.RenderRegion(context.Background(), ui.Req{}, shell.RegionHeader, shell.Scope{}, ui.SafeHTML{}).String(); got != "part" {
		t.Errorf("#header = %q, want the owner's override %q", got, "part")
	}
	for _, c := range s.Contributions() {
		if c.ID == "intruder" {
			t.Errorf("the refused contribution is placed: %+v", c)
		}
	}
}

// TC-08a: a feature's #nav item leaves with the feature. Unloading it bumps
// Epoch, the next full render lacks the item, and an open in-memory stream gets
// exactly one shell replacement of #nav for the change, without the item.
//
//dsh:test DH-T-UICORE-8
func TestAFeaturesUILeavesWithIt(t *testing.T) {
	root, s, hub := testkit.Tree(t), shell.New(shell.WithTabIDs(func() string { return "t" })), stream.New()
	f, err := root.Apply(shell.Name, func(ctx *cordis.Context) error {
		for _, r := range []shell.Region{{Name: shell.RegionNotices, Kind: shell.List}, {Name: shell.RegionNav, Kind: shell.List},
			{Name: shell.RegionHeader, Kind: shell.List}, {Name: shell.RegionAside, Kind: shell.Keyed}} {
			if err := s.Declare(ctx, r); err != nil {
				return err
			}
		}
		return hub.Register(ctx, shell.Source(s, nil))
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	feature, err := root.Apply("feature", func(ctx *cordis.Context) error {
		return s.Contribute(ctx, shell.Contribution{Region: shell.RegionNav, ID: "feature.link",
			Render: func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
				return mark(`<a href="/feature">feature-item</a>`), nil
			}})
	})
	if err != nil || feature.Wait() != nil {
		t.Fatal(err, feature.Wait())
	}
	page := func() string {
		var b strings.Builder
		if err := s.Render(context.Background(), &b, ui.Req{Lang: "en"}, shell.Page{Title: "T", Main: mark("<p>main</p>")}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if !strings.Contains(page(), "feature-item") {
		t.Fatal("the page lacks the feature's #nav item while it is loaded")
	}

	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(access.OwnerPrincipal()).ID(),
		Kind: stream.KindSession, Session: "s1", Journal: journal{make(chan event.Record)},
		Principal: access.OwnerPrincipal(), Env: ui.Req{Lang: "en"}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	navs := func() []string {
		var out []string
		for _, ev := range w.shellEvents() {
			if strings.HasPrefix(ev, `<div id="nav" hx-swap-oob="innerHTML"`) {
				out = append(out, ev)
			}
		}
		return out
	}
	waitFor(t, "the baseline #nav", func() bool { return len(navs()) == 1 })
	if !strings.Contains(navs()[0], "feature-item") {
		t.Fatalf("baseline #nav = %q, want the feature's item", navs()[0])
	}

	before := s.Epoch()
	feature.Dispose()
	if s.Epoch() != before+1 {
		t.Errorf("Epoch = %d after the unload, want %d", s.Epoch(), before+1)
	}
	if strings.Contains(page(), "feature-item") {
		t.Error("the next shell render still shows the unloaded feature's item")
	}
	waitFor(t, "the #nav replacement", func() bool { return len(navs()) >= 2 })
	never(t, 50*time.Millisecond, func() bool { return len(navs()) > 2 },
		"the unload wrote more than one #nav replacement")
	got := navs()[1:]
	if len(got) != 1 {
		t.Fatalf("the unload wrote %d #nav replacements, want one: %q", len(got), got)
	}
	if strings.Contains(got[0], "feature-item") || !strings.Contains(got[0], `data-shell-epoch="`+strconv.FormatUint(before+1, 10)+`"`) {
		t.Errorf("#nav replacement = %q, want epoch %d without the item", got[0], before+1)
	}
	for _, p := range s.Contributions() {
		if p.ID == "feature.link" {
			t.Errorf("the unloaded feature's contribution is still listed: %+v", p)
		}
	}
}

// Every page draws shell.main in #main beneath its view, in Order, under the
// page's scope: a part drawn for a session alone is left out of other pages.
func TestMainRegionDrawsBeneathEveryPage(t *testing.T) {
	root, s := testkit.Tree(t), shell.New(shell.WithTabIDs(func() string { return "t" }))
	f, err := root.Apply(shell.Name, func(ctx *cordis.Context) error {
		if err := s.Declare(ctx, shell.Region{Name: shell.RegionMain, Kind: shell.List}); err != nil {
			return err
		}
		for _, c := range []struct {
			id    string
			order int
		}{{"composer", 20}, {"interaction", 10}} {
			if err := s.Contribute(ctx, shell.Contribution{Region: shell.RegionMain, ID: c.id, Order: c.order,
				Render: func(_ context.Context, _ ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
					if c.id == "composer" && sc.Session == "" {
						return ui.SafeHTML{}, nil
					}
					return mark("<i>" + c.id + "</i>"), nil
				}}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	render := func(sid string, partial bool) string {
		var b strings.Builder
		if err := s.Render(context.Background(), &b, ui.Req{Lang: "en", Partial: partial}, shell.Page{Title: "T", Session: sid, Cursor: 7, Main: mark("<p>main</p>")}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	page := func(sid string) string { return render(sid, false) }
	// A reset refetches #main as a partial and replaces all of it: the region
	// beneath the view comes with it, or the composer and approvals are lost,
	// and the cursor the view was drawn through, which the stream script reads.
	if got, want := render("s1", true), `<p>main</p><i>interaction</i><i>composer</i><template data-reset-cursor="7"></template>`; got != want {
		t.Errorf("partial = %q, want %q", got, want)
	}
	if got, want := render("", true), `<p>main</p><i>interaction</i>`; got != want {
		t.Errorf("partial of no session = %q, want %q", got, want)
	}
	if got, want := page("s1"), `<main id="main"><p>main</p><i>interaction</i><i>composer</i></main>`; !strings.Contains(got, want) {
		t.Errorf("session page lacks %s:\n%s", want, got)
	}
	if got, want := page(""), `<main id="main"><p>main</p><i>interaction</i></main>`; !strings.Contains(got, want) {
		t.Errorf("a page of no session lacks %s:\n%s", want, got)
	}
}
