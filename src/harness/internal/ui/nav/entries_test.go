package nav_test

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/creator"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/openin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// The sidebar offers the owner's actions to the owner only, and only while
// their routes are served: "Create your plugin" in the More menu and "Open in"
// in each row's actions.
func TestTheOwnersActionsAreTheOwners(t *testing.T) {
	s := serveSite(t)
	acc, _ := access.Key.Lookup(s.root)
	reader, _ := access.SessionRole("reader")
	if err := acc.RegisterPolicy(s.root, "guest", access.PolicyFunc(func(access.Principal) []access.Binding {
		return []access.Binding{{Role: reader, Resource: access.Resource{Kind: access.ResourceSession, ID: "s1"}},
			{Role: access.Role{Name: "see", ResourceKind: access.ResourceWorkspace}, Resource: access.Resource{Kind: access.ResourceWorkspace, ID: s.ws.ID}}}
	})); err != nil {
		t.Fatal(err)
	}
	draw := func(kind, id string) string {
		return s.shell.RenderRegion(context.Background(), ui.Req{Lang: "en", Principal: ui.Principal{Kind: kind, ID: id}}, shell.RegionNav,
			shell.Scope{Session: "s1"}, ui.SafeHTML{}).String()
	}
	const create, open = `action="/plugins/create"`, `hx-get="/sessions/s1/open-in"`
	check := func(name, body string, want bool) {
		t.Helper()
		if !strings.Contains(body, `id="sess-s1"`) {
			t.Fatalf("%s: no row:\n%s", name, body)
		}
		if strings.Contains(body, create) != want || strings.Contains(body, open) != want {
			t.Errorf("%s: want the owner's actions %v:\n%s", name, want, body)
		}
	}
	check("no routes", draw(access.KindOwner, ""), false)
	f, err := s.root.Apply("actions", func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx, append(openin.Routes(nil, nil, nil), creator.Route(creator.Deps{}))...)
		return err
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	check("owner", draw(access.KindOwner, ""), true)
	check("LAN principal", draw("guest", "lan-1"), false)
}
