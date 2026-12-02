package workspaces_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

// menu.workspace (DH-T-UIKIT-16): a registered kind answers its contributions'
// rows for the workspace and ref, an unknown kind is 404, a workspace the host
// does not know is refused before any contribution runs, and no registry is 503.
func TestWorkspaceMenus(t *testing.T) {
	reg := menu.NewRegistry(menu.RegistryOptions{})
	var calls atomic.Int32
	var seen atomic.Value
	if _, err := reg.Add(menu.Contribution{ID: "open", Kind: "folder", Resolve: func(_ context.Context, _ access.Principal, tg menu.Target) ([]menu.Item, error) {
		calls.Add(1)
		seen.Store(tg)
		return []menu.Item{{ID: "reveal", Label: kit.Verbatim("Reveal " + tg.Ref), Href: "/files/" + tg.Ref}}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	e := newEnvAs(t, owner{}, nil, workspaces.Deps{Menus: func() (*menu.Registry, bool) { return reg, true }})
	w := must(e.reg.Add(bg, e.home))

	status, body := e.do(t, http.MethodGet, "/workspaces/"+w.ID+"/menus/folder", url.Values{"ref": {"docs"}})
	if status != http.StatusOK || !strings.Contains(body, `role="menu"`) || !strings.Contains(body, "Reveal docs") {
		t.Fatalf("folder menu: %d %s", status, body)
	}
	if tg := seen.Load().(menu.Target); tg.Workspace != w.ID || tg.Kind != "folder" || tg.Ref != "docs" || tg.Session != "" {
		t.Fatalf("contribution saw %+v", tg)
	}
	if status, body = e.do(t, http.MethodGet, "/workspaces/"+w.ID+"/menus/other", nil); status != http.StatusNotFound {
		t.Fatalf("unknown kind: %d %s", status, body)
	}
	before := calls.Load()
	if status, body = e.do(t, http.MethodGet, "/workspaces/wks_nope/menus/folder", nil); status < 400 || strings.Contains(body, "Reveal") {
		t.Fatalf("unknown workspace: %d %s", status, body)
	}
	if calls.Load() != before {
		t.Fatal("a contribution ran for a workspace the caller cannot see")
	}

	none := newEnv(t)
	w = must(none.reg.Add(bg, none.home))
	if status, body = none.do(t, http.MethodGet, "/workspaces/"+w.ID+"/menus/folder", nil); status != http.StatusServiceUnavailable || !strings.Contains(body, "no context menus") || strings.Contains(body, "%") {
		t.Fatalf("no registry: %d %s, want 503 naming the missing menus", status, body)
	}
	none.lang = "zh"
	if status, body = none.do(t, http.MethodGet, "/workspaces/"+w.ID+"/menus/folder", nil); status != http.StatusServiceUnavailable || !strings.Contains(body, "没有上下文菜单") {
		t.Fatalf("no registry in zh: %d %s", status, body)
	}
}
