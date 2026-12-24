package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/connectionspage"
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

var (
	hxRE   = regexp.MustCompile(`hx-(?:get|post|put|patch|delete)="([^"]*)"`)
	nameRE = regexp.MustCompile(`name="([^"]*)"`)
)

// TestNoAccountLinkingControlWhileHeld is scenario "No account-linking control
// while H-16 and H-17 are open" (INV-14) on a host without an account service:
// the connections section's only
// control is the provider choice, which writes web.service's provider fields
// through /settings/connections and nothing else: no link, no other request,
// no other field. No settings route links an account, adds a connector,
// installs from a registry, reads an index or updates a plugin. The route list
// is a committed golden, so a new route shows up in review.
func TestNoAccountLinkingControlWhileHeld(t *testing.T) {
	d := connectionEnv(t).deps
	h, err := settings.ConnectionCards(context.Background(), ui.Req{Lang: "en", FormToken: "form-owner"}, d)
	if err != nil {
		t.Fatal(err)
	}
	s := h.String()
	if strings.Count(s, "<form") != 2 || !strings.Contains(s, `id="web-search-form"`) || !strings.Contains(s, `id="web-fetch-form"`) {
		t.Fatalf("the section draws other forms than the two provider choices:\n%s", s)
	}
	if strings.Contains(s, "<a ") {
		t.Errorf("the connections section has a link:\n%s", s)
	}
	for _, m := range hxRE.FindAllStringSubmatch(s, -1) {
		if m[1] != "/settings/connections" {
			t.Errorf("a control requests %s", m[1])
		}
	}
	for _, m := range nameRE.FindAllStringSubmatch(s, -1) {
		if !strings.Contains(" _token revision kind provider ", " "+m[1]+" ") {
			t.Errorf("a control posts field %q", m[1])
		}
	}
	if !strings.Contains(s, `id="connections-held"`) {
		t.Fatalf("the held note is missing:\n%s", s)
	}
	var list strings.Builder
	routes := append(append(append(append(settings.ProviderRoutes(d), settings.PluginRoutes(d)...), settings.PermissionRoutes(d)...),
		settings.ConnectionRoutes(d)...), settings.Route(d))
	for _, r := range routes {
		line := r.Method + " " + r.Pattern + " " + r.Name
		if linkingRE.MatchString(line) {
			t.Errorf("route %q links an account or installs", line)
		}
		list.WriteString(line + "\n")
	}
	golden.Assert(t, "settings-routes", list.String())
}

type connEnv struct {
	form *form.Service
	deps settings.Deps
}

// connectionEnv is connectionDeps over the live settings form of a home whose
// user layer inserts web.service.
func connectionEnv(t *testing.T) *connEnv {
	t.Helper()
	cat, err := catalog.Build([]catalog.Item{{Name: connweb.Name, Component: connweb.Component, Config: reflect.TypeFor[connweb.Config]()}})
	if err != nil {
		t.Fatal(err)
	}
	home := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	temphome.Write(t, profile.LayerPath(home, def.Name), "- insert:\n    - id: web\n      name: web.service\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat,
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
		}})
	if err != nil {
		t.Fatal(err)
	}
	e := &connEnv{form: form.New(cs, cat), deps: connectionDeps(t)}
	e.deps.Form = func() (*form.Service, bool) { return e.form, true }
	return e
}

// pinned is the provider web.service's field for kind holds, and the revision.
func (e *connEnv) pinned(t *testing.T, field string) (string, string) {
	t.Helper()
	f := mustDescribe(t, e.form)
	for _, en := range f.Entries {
		for _, fd := range en.Fields {
			if en.Name == connweb.Name && fd.Path == "config."+field {
				var s string
				_ = json.Unmarshal(fd.Value, &s)
				return s, f.Revision
			}
		}
	}
	t.Fatalf("no %s field in %+v", field, f.Entries)
	return "", ""
}

var connOutcomeRE = regexp.MustCompile(`id="connections-web" data-outcome="([a-z]+)"`)

type linkingAccounts struct{ phase oauth.Phase }

func (a *linkingAccounts) Link(context.Context, string) (string, error) {
	a.phase = oauth.Linking
	return "https://issuer.example/authorize?state=s1", nil
}
func (*linkingAccounts) SignOut(context.Context, string) (oauth.Revocation, error) {
	return oauth.Revocation{Outcome: oauth.RevocationNone}, nil
}
func (a *linkingAccounts) Accounts(context.Context) []oauth.Account {
	return []oauth.Account{{Server: "wiki", Phase: a.phase}}
}

// A provider choice saved while an account waits for its authorization
// replaces the web providers and nothing else, so the link the person has yet
// to click stays on the page.
func TestProviderChoiceKeepsAPendingLink(t *testing.T) {
	e := connectionEnv(t)
	accounts := &linkingAccounts{phase: oauth.Unlinked}
	e.deps.Accounts = func() (connectionspage.Accounts, bool) { return accounts, true }
	owner := peer{access.OwnerPrincipal()}
	h, err := settings.ConnectionCards(t.Context(), ui.Req{Lang: "en"}, e.deps)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(h.String(), `hx-put="/settings/connections" hx-target="#connections-web" hx-swap="outerHTML"`); n != 2 {
		t.Fatalf("%d provider choices replace the web providers, want 2:\n%s", n, h)
	}
	srv := serveAs(t, owner, append(settings.ConnectionRoutes(e.deps), settings.ConnectionAccountRoutes(e.deps)...)...)
	token := url.Values{web.TokenField: {owner.FormToken()}}
	if code, body := send(t, srv, http.MethodPost, "/connections/wiki/authorize", token, nil); code != http.StatusOK || !strings.Contains(body, `id="account-wiki-authorize"`) {
		t.Fatalf("authorize = %d:\n%s", code, body)
	}
	_, rev := e.pinned(t, "searchProvider")
	code, body := send(t, srv, http.MethodPut, settings.ConnectionsPath,
		url.Values{web.TokenField: {owner.FormToken()}, "revision": {rev}, "kind": {"search"}, "provider": {"brave"}}, nil)
	body = strings.TrimSpace(body)
	if code != http.StatusOK || !strings.HasPrefix(body, `<section class="settings-card" id="connections-web" data-outcome="saved"`) ||
		strings.Count(body, "<section") != 1 || !strings.HasSuffix(body, "</section>") || strings.Contains(body, "account-") || strings.Contains(body, "hx-swap-oob") {
		t.Errorf("the save answers %d with more than the web providers:\n%s", code, body)
	}
}

// TestProviderChoiceWritesTheLiveField is DH-D-UISET-7's provider menu: the
// owner pins a registered search provider and goes back to automatic, each
// against the revision the last answer drew; an unregistered provider, an
// unknown kind and an old revision are refused and write nothing; every
// attempted write is audited; another principal is refused.
func TestProviderChoiceWritesTheLiveField(t *testing.T) {
	e := connectionEnv(t)
	var audit []string
	e.deps.Audit = func(format string, args ...any) { audit = append(audit, fmt.Sprintf(format, args...)) }
	owner := peer{access.OwnerPrincipal()}
	srv := serveAs(t, owner, settings.ConnectionRoutes(e.deps)...)
	_, rev := e.pinned(t, "searchProvider")
	first := rev
	put := func(kind, provider, at string) (string, string) {
		t.Helper()
		code, body := send(t, srv, http.MethodPut, settings.ConnectionsPath,
			url.Values{web.TokenField: {owner.FormToken()}, "revision": {at}, "kind": {kind}, "provider": {provider}}, nil)
		o, m := connOutcomeRE.FindStringSubmatch(body), revisionRE.FindStringSubmatch(body)
		if code != http.StatusOK || o == nil || m == nil {
			t.Fatalf("put %s %q = %d:\n%s", kind, provider, code, body)
		}
		return o[1], m[1]
	}
	outcome, next := put("search", "brave", rev)
	if got, stored := e.pinned(t, "searchProvider"); outcome != "saved" || got != "brave" || stored != next {
		t.Fatalf("pin brave: outcome %q, field %q at %s, drawn %s", outcome, got, stored, next)
	}
	rev = next
	if outcome, next = put("search", "", rev); outcome != "saved" {
		t.Fatalf("back to automatic: %q", outcome)
	}
	if got, _ := e.pinned(t, "searchProvider"); got != "" {
		t.Errorf("automatic left %q", got)
	}
	rev = next
	for _, bad := range [][2]string{{"search", "nope"}, {"fetch", "brave"}, {"mail", ""}} {
		if outcome, next = put(bad[0], bad[1], rev); outcome != "failed" || next != rev {
			t.Errorf("%s %q: outcome %q, revision moved %v", bad[0], bad[1], outcome, next != rev)
		}
	}
	if outcome, _ = put("search", "deepseek-search-api", first); outcome != "failed" {
		t.Errorf("a save against the first revision: %q", outcome)
	}
	if got, _ := e.pinned(t, "searchProvider"); got != "" {
		t.Errorf("a refused write left %q", got)
	}
	who := "audit: settings: " + attributedName(owner) + " via ui set web "
	want := []string{
		`config.searchProvider from (unset) to "brave": applied`,
		`config.searchProvider from "brave" to "": applied`,
		`config.searchProvider from (unset) to "deepseek-search-api": stale`,
	}
	if len(audit) != len(want) {
		t.Fatalf("audit = %q, want %d records", audit, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(audit[i], who) || !strings.HasSuffix(audit[i], w) {
			t.Errorf("audit[%d] = %q, want %q ... %q", i, audit[i], who, w)
		}
	}

	guest := peer{access.Principal{Kind: "guest", ID: "g1"}}
	gsrv := serveAs(t, guest, settings.ConnectionRoutes(e.deps)...)
	code, _ := send(t, gsrv, http.MethodPut, settings.ConnectionsPath,
		url.Values{web.TokenField: {guest.FormToken()}, "revision": {rev}, "kind": {"search"}, "provider": {"brave"}}, nil)
	if got, _ := e.pinned(t, "searchProvider"); code != http.StatusForbidden || got != "" {
		t.Errorf("a guest's choice = %d, field %q", code, got)
	}
}
