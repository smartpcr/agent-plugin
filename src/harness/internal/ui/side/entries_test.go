package side_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/creator"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
)

// A start-page entry a person hides stays hidden in later requests yet stays
// usable from the More menu; showing it puts it back. Only a registered kind's
// entry can be toggled, and the plugin links are drawn only when their routes
// exist (DH-ADR-UISIDE-9, DH-T-UISIDE-18).
func TestStartPageEntries(t *testing.T) {
	root, do, _, aside, _ := mount(t)
	sf, err := side.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	nf, err := root.Apply("notes", func(c *cordis.Context) error {
		return sf.Kinds.Register(c, side.Kind{Name: "note", Title: msg.SideKindFile, Claim: func(a string) bool { return strings.HasPrefix(a, "note:") },
			Body:     func(context.Context, ui.Req, session.ID, string) (ui.SafeHTML, error) { return ui.SafeHTML{}, nil },
			New:      func(sid string) string { return "/sessions/" + sid + "/notes/new" },
			NewLabel: msg.SideTitle})
	})
	if err == nil {
		err = nf.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: owner.Kind, ID: owner.ID}, FormToken: peer{owner}.FormToken()}
	toggle := func(id, hide string) int {
		return do(http.MethodPost, side.PathEntries, url.Values{"_token": {peer{owner}.FormToken()}, "id": {id}, "hide": {hide}},
			"Referer", "http://dsh.test/sessions/s1").Code
	}
	const button = `action="/sessions/s1/notes/new"`

	body := aside(rq, "t1")
	if strings.Count(body, button) != 1 || strings.Contains(body, "entries-hidden") || !strings.Contains(body, `name="id" value="note"><input type="hidden" name="hide" value="on">`) {
		t.Fatalf("the shown entry is not drawn with a Hide control:\n%s", body)
	}
	if strings.Contains(body, "Browse plugins") || strings.Contains(body, "Create your plugin") {
		t.Fatalf("plugin links drawn without their routes:\n%s", body)
	}

	if code := toggle("note", "on"); code != http.StatusSeeOther {
		t.Fatalf("hide answered %d", code)
	}
	for range 2 {
		body = aside(rq, "t1")
		more := body[strings.Index(body, `id="`+side.MoreID+`"`):]
		if strings.Count(body, button) != 1 || !strings.Contains(more, button) || !strings.Contains(more, `class="entries-hidden" data-entry="note"`) ||
			!strings.Contains(more, `name="hide" value="off"`) {
			t.Fatalf("the hidden entry is not only in the More menu:\n%s", body)
		}
	}
	if code := toggle("terminal", "on"); code != http.StatusUnprocessableEntity {
		t.Errorf("hiding an unknown entry answered %d", code)
	}
	if code := toggle("note", "maybe"); code == http.StatusSeeOther {
		t.Error("a hide value outside on|off was stored")
	}

	routes, err := web.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	pf, err := root.Apply("plugins", func(c *cordis.Context) error {
		ok := func(*web.Request) web.Response { return web.Go("/") }
		_, err := routes.Handle(c,
			web.Route{Name: entries.RoutePlugins, Method: http.MethodGet, Pattern: "/plugins", Kind: web.Page, Access: access.Admitted(), Handle: ok},
			creator.Route(creator.Deps{}))
		return err
	})
	if err == nil {
		err = pf.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if body = aside(rq, "t1"); !strings.Contains(body, `<a href="/plugins">Browse plugins</a>`) || !strings.Contains(body, `action="/plugins/create"`) {
		t.Fatalf("plugin links missing with their routes registered:\n%s", body)
	}
	// The LAN principal may see the side panel, so what it lacks is the menu's own
	// choice.
	acc, err := access.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.RegisterPolicy(nil, "guest", access.PolicyFunc(func(access.Principal) []access.Binding {
		return []access.Binding{{
			Role:     access.Role{Name: "side", ResourceKind: access.ResourceSession, Actions: []string{"side.show"}},
			Resource: access.Resource{Kind: access.ResourceSession, ID: "s1"},
		}}
	})); err != nil {
		t.Fatal(err)
	}
	guest := ui.Req{Lang: "en", Principal: ui.Principal{Kind: "guest", ID: "lan-1"}}
	if body = aside(guest, "t2"); !strings.Contains(body, `>Browse plugins</a>`) || strings.Contains(body, "Create your plugin") || strings.Contains(body, entries.RouteCreate) {
		t.Fatalf("a LAN principal's More menu offers the owner's creator:\n%s", body)
	}

	if code := toggle("note", "off"); code != http.StatusSeeOther {
		t.Fatalf("show answered %d", code)
	}
	if body = aside(rq, "t1"); strings.Contains(body, "entries-hidden") || strings.Count(body, button) != 1 {
		t.Fatalf("showing the entry did not put it back:\n%s", body)
	}
}
