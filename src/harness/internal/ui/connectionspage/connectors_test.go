package connectionspage_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/cliaccount"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/hosted"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/skillset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/connectionspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
)

func cards(t *testing.T, d settings.Deps) string {
	t.Helper()
	h, err := settings.ConnectionCards(t.Context(), ui.Req{Lang: "en", FormToken: "form-owner"}, d)
	if err != nil {
		t.Fatal(err)
	}
	return h.String()
}

func sources(s ...connector.AccountSource) func() []connector.AccountSource {
	return func() []connector.AccountSource { return s }
}

// A configured CLI connector is shown on a host without the MCP fleet, and
// nothing then says that connectors are not available.
func TestConnectorsWithoutTheMCPFleet(t *testing.T) {
	s := cards(t, settings.Deps{Connectors: sources(gh(t))})
	if !strings.Contains(s, `id="connector-gh" data-connector="gh" data-kind="cliaccount" data-phase="connected"`) || !strings.Contains(s, `id="connections-mcp-off"`) {
		t.Errorf("the page lacks the CLI connector or the MCP note:\n%s", s)
	}
	if strings.Contains(s, `id="connections-held"`) {
		t.Errorf("the page says connectors are not available:\n%s", s)
	}
}

var buttonRE = regexp.MustCompile(`data-action="([^"]+)" hx-post="([^"]+)" hx-target="([^"]+)"`)

// Each connector's actions are drawn as its registrant gives them: a hosted
// connector's and a skill set's as buttons with a route and an answer slot on
// the page, a CLI account's as what its own tool does.
func TestConnectorActionsAsGiven(t *testing.T) {
	link, unlink := "link /connections/wiki/authorize #account-wiki-answer", "unlink /connections/wiki/sign-out #account-wiki-answer"
	install, verify := "install /connectors/notes/install #connector-notes-answer", "verify /connectors/notes/verify #connector-notes-answer"
	account := func(p oauth.Phase) settings.Deps {
		a := fixedAccounts{{Server: "wiki", Phase: p}}
		return settings.Deps{Accounts: func() (connectionspage.Accounts, bool) { return a, true }, Connectors: sources(views(hosted.Views(a)))}
	}
	set := func(as ...connector.Action) settings.Deps {
		return settings.Deps{SkillSets: func() (connectionspage.SkillSets, bool) {
			return &countedSets{views: views{{Connector: "notes", Kind: connector.SkillSet, Actions: as}}}, true
		}}
	}
	for name, c := range map[string]struct {
		d       settings.Deps
		buttons []string
		text    string
	}{
		"hosted linked":        {account(oauth.Linked), []string{link, unlink}, ""},
		"hosted unlinked":      {account(oauth.Unlinked), []string{link}, ""},
		"hosted unavailable":   {account(oauth.Unavailable), []string{unlink}, ""},
		"skill set not there":  {set(connector.Install), []string{install}, ""},
		"skill set installed":  {set(connector.Install, connector.Verify), []string{install, verify}, ""},
		"command-line account": {settings.Deps{Connectors: sources(views{{Connector: "gh", Kind: connector.CLIAccount, Actions: []connector.Action{connector.Link, connector.Unlink}}})}, nil, `tool: <span>Link</span> <span>Unlink</span>`},
	} {
		s := cards(t, c.d)
		var got []string
		for _, m := range buttonRE.FindAllStringSubmatch(s, -1) {
			got = append(got, strings.Join(m[1:], " "))
			if !strings.Contains(s, `id="`+strings.TrimPrefix(m[3], "#")+`"`) {
				t.Errorf("%s: no slot %s on the page", name, m[3])
			}
		}
		if strings.Join(got, "; ") != strings.Join(c.buttons, "; ") || !strings.Contains(s, c.text) {
			t.Errorf("%s offers %q, want %q and %q:\n%s", name, got, c.buttons, c.text, s)
		}
	}
}

// notes is a skill-set service over root with the set "notes" registered, not
// installed, and the set's digest.
func notes(t *testing.T, root string) (*skillset.Service, string) {
	t.Helper()
	src := t.TempDir()
	err := os.MkdirAll(filepath.Join(src, "guide"), 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, "guide", "SKILL.md"), []byte("# Guide\n"), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	in, err := skillset.Inspect(t.Context(), src, 0)
	if err != nil {
		t.Fatal(err)
	}
	svc := skillset.New(root)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Register(skillset.Set{Name: "notes", Source: src, Digest: in.Digest}); err != nil {
		t.Fatal(err)
	}
	return svc, in.Digest
}

func gh(t *testing.T) *cliaccount.Service {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := cliaccount.New(cliaccount.Limits{}, nil)
	if err := cli.Register(cliaccount.Registration{Name: "gh", Path: exe}); err != nil {
		t.Fatal(err)
	}
	return cli
}

// The settings page as the catalogue mounts it lists the connectors of the
// services in its tree, here without the MCP fleet.
func TestMountedPageListsTheConnectorsOfItsTree(t *testing.T) {
	set, _ := notes(t, t.TempDir())
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	owner := peer{access.OwnerPrincipal()}
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Peer: func(*http.Request) (listen.Peer, bool) { return owner, true }})
	_, err := web.Key.Provide(root, routes)
	errs := []error{err}
	_, err = stream.Key.Provide(root, stream.New())
	errs = append(errs, err)
	_, err = cliaccount.Key.Provide(root, gh(t))
	errs = append(errs, err)
	_, err = skillset.Key.Provide(root, set)
	errs = append(errs, err)
	f, err := root.Use(settings.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err = errors.Join(append(errs, err)...); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	resp, err := srv.Client().Get(srv.URL + settings.Href(settings.Connections))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="connector-gh"`, `id="connector-notes"`, `hx-post="/connectors/notes/install"`} {
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), want) {
			t.Errorf("the mounted page (%d) lacks %q", resp.StatusCode, want)
		}
	}
}

// A skill set's row follows its files: not installed, installed, changed on
// disk with the reason, and installed again; the owner installs and verifies
// it from the page.
func TestSkillSetPhasesAndActions(t *testing.T) {
	root := t.TempDir()
	svc, digest := notes(t, root)
	d := settings.Deps{SkillSets: func() (connectionspage.SkillSets, bool) { return settings.SkillSets(svc, true) }}
	row := func(phase string) string {
		return `id="connector-notes" data-connector="notes" data-kind="skillset" data-phase="` + phase + `"`
	}
	if s := cards(t, d); !strings.Contains(s, row("off")) {
		t.Fatalf("before the install:\n%s", s)
	}
	owner := peer{access.OwnerPrincipal()}
	routes, fields := settings.ConnectionAccountRoutes(d), url.Values{web.TokenField: {owner.FormToken()}}
	post := serve(t, owner, routes)
	step := func(action string, want ...string) {
		t.Helper()
		code, body := post("/connectors/notes/"+action, fields)
		for _, w := range want {
			if code != http.StatusOK || !strings.Contains(body, w) {
				t.Fatalf("%s = %d without %q:\n%s", action, code, w, body)
			}
		}
	}
	step("install", `id="connector-notes-answer"`, `data-outcome="installed"`, row("connected"))
	step("verify", `data-outcome="verified"`, row("connected"))
	installed := filepath.Join(root, "notes", strings.TrimPrefix(digest, "sha256:"), "guide", "SKILL.md")
	if err := os.Chmod(installed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("# Changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reason := "<code>" + string(skillset.ReasonDigestMismatch) + "</code>"
	if s := cards(t, d); !strings.Contains(s, row("failed")) || !strings.Contains(s, reason) {
		t.Fatalf("after a change on disk:\n%s", s)
	}
	step("verify", `data-outcome="failed"`, reason, row("failed"))
	step("install", `data-outcome="installed"`, row("connected"))

	if code, _ := post("/connectors/other/install", fields); code != http.StatusNotFound {
		t.Errorf("an unknown set = %d, want 404", code)
	}
	if code, _ := post("/connectors/notes/install", url.Values{}); code != http.StatusForbidden {
		t.Errorf("without the form token = %d, want 403", code)
	}
	guest := peer{access.Principal{ID: "guest"}}
	if code, _ := serve(t, guest, routes)("/connectors/notes/install", url.Values{web.TokenField: {guest.FormToken()}}); code != http.StatusForbidden {
		t.Errorf("another principal = %d, want 403", code)
	}
}

type countedAccounts struct {
	fixedAccounts
	reads *atomic.Int32
}

func (c countedAccounts) Accounts(context.Context) []oauth.Account {
	c.reads.Add(1)
	return c.fixedAccounts
}

type countedSets struct {
	views
	reads atomic.Int32
}

func (c *countedSets) Accounts(context.Context) []connector.AccountView {
	c.reads.Add(1)
	return c.views
}
func (*countedSets) Do(context.Context, string, connector.Action) error { return nil }

type countedWeb struct {
	noKey
	checks *atomic.Int32
}

func (c countedWeb) Check(ctx context.Context, s string) connweb.Availability {
	c.checks.Add(1)
	return c.noKey.Check(ctx, s)
}

// Watching the accounts reads them on every interval, once each, never asks a
// web provider, and verifies the skill sets only every SetsEvery.
func TestWatchingReadsOnlyWhatItDraws(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reads, checks atomic.Int32
		sets := &countedSets{views: views{{Connector: "notes", Kind: connector.SkillSet, Phase: connector.Connected}}}
		svc := connweb.New(connweb.Config{})
		if _, err := svc.RegisterSearch(countedWeb{checks: &checks}); err != nil {
			t.Fatal(err)
		}
		d := settings.Deps{
			Accounts: func() (connectionspage.Accounts, bool) {
				return countedAccounts{fixedAccounts{{Server: "wiki", Phase: oauth.Unlinked}}, &reads}, true
			},
			SkillSets: func() (connectionspage.SkillSets, bool) { return sets, true },
			Web:       func() (connweb.Service, bool) { return svc, true },
		}
		cards(t, d)
		if checks.Load() == 0 {
			t.Fatal("the page itself does not ask the provider, so the test proves nothing")
		}
		checks.Store(0)
		reads.Store(0)
		sets.reads.Store(0)
		w := watch(t, d)
		<-time.After(connectionspage.SetsEvery + time.Second)
		if !strings.Contains(w.since(0), `id="connector-notes"`) {
			t.Fatalf("the stream drew no connector:\n%s", w.since(0))
		}
		if n := reads.Load(); n < 40 || n > 46 {
			t.Errorf("%d account reads in 11 s, want one per 250 ms", n)
		}
		if n := checks.Load(); n != 0 {
			t.Errorf("watching asked the web provider %d times", n)
		}
		if n := sets.reads.Load(); n != 2 {
			t.Errorf("the skill sets were verified %d times in 11 s, want 2", n)
		}
	})
}
