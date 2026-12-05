package shell_test

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// A List region's labelled entry a person hid is left out of the region yet
// listed by Entries, drawn and marked hidden; an unlabelled one is always
// drawn; one owner filters a region, and unloading it shows everything again
// (DH-ADR-UISIDE-9).
func TestHiddenEntriesLeaveTheRegion(t *testing.T) {
	root, s := testkit.Tree(t), shell.New()
	draw := func(text string) func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
		return func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
			return ui.FromSanitizer([]byte(text)), nil
		}
	}
	hidden := func(_ context.Context, rq ui.Req) []string {
		if rq.Principal.ID == "me" {
			return []string{"a"}
		}
		return nil
	}
	f, err := root.Apply("nav", func(c *cordis.Context) error {
		return errorsJoin(s.Declare(c, shell.Region{Name: "nav", Kind: shell.List}),
			s.Contribute(c, shell.Contribution{Region: "nav", ID: "a", Order: 1, Label: "a.label", Render: draw("[A]")}),
			s.Contribute(c, shell.Contribution{Region: "nav", ID: "b", Order: 2, Label: "b.label", Render: draw("[B]")}),
			s.Contribute(c, shell.Contribution{Region: "nav", ID: "more", Order: 3, Render: draw("[M]")}))
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	hf, err := root.Apply("hide", func(c *cordis.Context) error { return s.Hide(c, "nav", hidden) })
	if err == nil {
		err = hf.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if af, err := root.Apply("again", func(c *cordis.Context) error { return s.Hide(c, "nav", hidden) }); err == nil && af.Wait() == nil {
		t.Error("a second filter of one region was accepted")
	}
	me, other := ui.Req{Principal: ui.Principal{ID: "me"}}, ui.Req{Principal: ui.Principal{ID: "other"}}
	region := func(rq ui.Req) string {
		return text(s.RenderRegion(context.Background(), rq, "nav", shell.Scope{}, ui.SafeHTML{}))
	}
	if got := region(me); got != "[B][M]" {
		t.Errorf("my region = %q", got)
	}
	if got := region(other); got != "[A][B][M]" {
		t.Errorf("another person's region = %q", got)
	}
	es := s.Entries(context.Background(), me, "nav", shell.Scope{})
	if len(es) != 2 || es[0].ID != "a" || !es[0].Hidden || text(es[0].HTML) != "[A]" || es[1].ID != "b" || es[1].Hidden {
		t.Errorf("entries = %+v", es)
	}
	hf.Dispose()
	if got := region(me); !strings.Contains(got, "[A]") {
		t.Errorf("unloading the filter left %q", got)
	}
}

func errorsJoin(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// text is h without the sanitizer's wrappers.
func text(h ui.SafeHTML) string {
	return strings.NewReplacer(`<div class="sanitized" hx-disable>`, "", "</div>", "").Replace(string(h.HTML()))
}
