package settings_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
)

type webStub struct {
	id, label string
	avail     connweb.Availability
}

func (p webStub) Info() connweb.ProviderInfo { return connweb.ProviderInfo{ID: p.id, Label: p.label} }
func (p webStub) Check(context.Context, string) connweb.Availability {
	a := p.avail
	if a.Usable {
		a.Provider = p.id
	}
	return a
}
func (webStub) Search(context.Context, connweb.SearchRequest) (connweb.SearchResult, error) {
	return connweb.SearchResult{}, errors.New("not called")
}
func (webStub) Fetch(context.Context, connweb.FetchRequest) (connweb.FetchResult, error) {
	return connweb.FetchResult{}, errors.New("not called")
}

func connectionDeps(t *testing.T) settings.Deps {
	t.Helper()
	r := connweb.New(connweb.Config{})
	for _, p := range []webStub{
		{id: "deepseek-search-api", label: "DeepSeek search", avail: connweb.Availability{Usable: true}},
		{id: "brave", label: "Brave", avail: connweb.Availability{Reason: connweb.ReasonProviderUnavailable, Detail: "no API key"}},
	} {
		if _, err := r.RegisterSearch(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.RegisterFetch(webStub{id: "http", label: "Direct HTTP", avail: connweb.Availability{Usable: true}}); err != nil {
		t.Fatal(err)
	}
	return settings.Deps{
		MCP: func() ([]mcp.ServerHealth, bool) {
			return []mcp.ServerHealth{
				{Name: "files", Listed: true, Status: fleet.Status{State: fleet.Connected, Tools: 3}},
				{Name: "tickets", Listed: true, Status: fleet.Status{State: fleet.Failed, Message: "exit status 2"}},
				{Name: "wiki", Err: errors.New("command not found")},
			}, true
		},
		Web: func() (connweb.Service, bool) { return r, true },
	}
}

// TestConnectionsShowServersAndProvidersWithReasons is DH-D-UISET-7: every MCP
// server with its state, tool count or reason, and every web provider of each
// kind with why it is unusable and what automatic selection resolves to.
func TestConnectionsShowServersAndProvidersWithReasons(t *testing.T) {
	d := connectionDeps(t)
	for _, lang := range []string{"en", "zh"} {
		h, err := settings.ConnectionCards(context.Background(), ui.Req{Lang: lang, FormToken: "form-owner"}, d)
		if err != nil {
			t.Fatal(err)
		}
		golden.Assert(t, "connections-"+lang, h.String())
	}
	h, _ := settings.ConnectionCards(context.Background(), ui.Req{Lang: "en"}, d)
	for _, want := range []string{`id="mcp-files"`, "3 tools", "exit status 2", "command not found", `id="web-search-brave"`, "no API key", `id="web-fetch-http"`} {
		if !strings.Contains(h.String(), want) {
			t.Fatalf("the section has no %s:\n%s", want, h)
		}
	}
	off, _ := settings.ConnectionCards(context.Background(), ui.Req{Lang: "en"}, settings.Deps{})
	if s := off.String(); !strings.Contains(s, `id="connections-mcp-off"`) || !strings.Contains(s, `id="connections-web-off"`) {
		t.Fatalf("without services:\n%s", s)
	}
}

var linkingRE = regexp.MustCompile(`(?i)account|connector|oauth|authori[sz]e|link|install|registry|index|update`)

// TestNoAccountLinkingControlWhileHeld is scenario "No account-linking control
// while H-16 and H-17 are open" (INV-14): the connections section draws no
// control at all, and no settings route links an account, adds a connector,
// installs from a registry, reads an index or updates a plugin. The route list
// is a committed golden, so a new route shows up in review.
func TestNoAccountLinkingControlWhileHeld(t *testing.T) {
	d := connectionDeps(t)
	h, err := settings.ConnectionCards(context.Background(), ui.Req{Lang: "en", FormToken: "form-owner"}, d)
	if err != nil {
		t.Fatal(err)
	}
	for _, control := range []string{"<form", "<button", "<input", "<select", "<a ", "hx-"} {
		if strings.Contains(h.String(), control) {
			t.Fatalf("the connections section has a control (%s):\n%s", control, h)
		}
	}
	if !strings.Contains(h.String(), `id="connections-held"`) {
		t.Fatalf("the held note is missing:\n%s", h)
	}
	var list strings.Builder
	routes := append(append(append(settings.ProviderRoutes(d), settings.PluginRoutes(d)...), settings.PermissionRoutes(d)...), settings.Route(d))
	for _, r := range routes {
		line := r.Method + " " + r.Pattern + " " + r.Name
		if linkingRE.MatchString(line) {
			t.Errorf("route %q links an account or installs", line)
		}
		list.WriteString(line + "\n")
	}
	golden.Assert(t, "settings-routes", list.String())
}
