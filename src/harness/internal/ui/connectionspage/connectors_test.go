package connectionspage_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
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
		return settings.Deps{Accounts: func() (connectionspage.Accounts, bool) { return a, true }, Hosted: hosted.Views}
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
// services in its tree, here without the MCP fleet, and a tab watching it
// follows an install made on the page before the skill sets' own interval.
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
	hub := stream.New()
	_, err = stream.Key.Provide(root, hub)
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

	w := watchOn(t, hub)
	w.after(t, 0, `id="connector-notes"[^>]* data-phase="off"`)
	at := w.len()
	installed, err := srv.Client().Do(posted(t, srv.URL, "/connectors/notes/install", url.Values{web.TokenField: {owner.FormToken()}}))
	if err != nil {
		t.Fatal(err)
	}
	_ = installed.Body.Close()
	if installed.StatusCode != http.StatusOK {
		t.Fatalf("install = %d", installed.StatusCode)
	}
	w.after(t, at, `id="connector-notes"[^>]* data-phase="connected"`)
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

// countedSecrets is a secret source that holds nothing.
type countedSecrets struct{ reads atomic.Int32 }

func (*countedSecrets) Origin() string { return "counted" }
func (c *countedSecrets) Lookup(context.Context, secret.Ref) (secret.Value, bool, error) {
	c.reads.Add(1)
	return secret.Value{}, false, nil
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

// installable is the skill set "notes", off until it is installed.
type installable struct{ installed atomic.Bool }

func (s *installable) Accounts(context.Context) []connector.AccountView {
	v := connector.AccountView{Connector: "notes", Kind: connector.SkillSet, Phase: connector.Off, Actions: []connector.Action{connector.Install}}
	if s.installed.Load() {
		v.Phase = connector.Connected
	}
	return []connector.AccountView{v}
}

func (s *installable) Do(context.Context, string, connector.Action) error {
	s.installed.Store(true)
	return nil
}

// What an action's answer shows of a skill set stays when another row changes
// before the tab's next regular read of the sets: the set the action installed,
// and one installed elsewhere that an account's answer was the first to show.
func TestRedrawKeepsWhatAnActionShowed(t *testing.T) {
	const connected, off = `id="connector-notes" data-connector="notes" data-kind="skillset" data-phase="connected"`,
		`id="connector-notes" data-connector="notes" data-kind="skillset" data-phase="off"`
	for name, c := range map[string]struct {
		path      string
		elsewhere bool
	}{
		"install":        {"/connectors/notes/install", false},
		"account action": {"/connections/wiki/sign-out", true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var accounts atomic.Pointer[fixedAccounts]
				accounts.Store(&fixedAccounts{{Server: "wiki", Phase: oauth.Linking}})
				set := &installable{}
				d := settings.Deps{
					Accounts:          func() (connectionspage.Accounts, bool) { return *accounts.Load(), true },
					SkillSets:         func() (connectionspage.SkillSets, bool) { return set, true },
					ConnectionActions: new(atomic.Uint64),
				}
				w := watch(t, d)
				<-time.After(time.Second)
				if s := w.since(0); !strings.Contains(s, off) {
					t.Fatalf("the first frames do not show the set off:\n%s", s)
				}

				at := w.len()
				set.installed.Store(c.elsewhere)
				// A server's connections would keep the bubble's clock from advancing.
				const origin = "http://127.0.0.1:7777"
				owner, rec := peer{access.OwnerPrincipal()}, httptest.NewRecorder()
				mount(t, owner, func() string { return origin }, settings.ConnectionAccountRoutes(d)).
					ServeHTTP(rec, posted(t, origin, c.path, url.Values{web.TokenField: {owner.FormToken()}}))
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), connected) {
					t.Fatalf("%s = %d without the set connected:\n%s", c.path, rec.Code, rec.Body)
				}
				accounts.Store(&fixedAccounts{{Server: "wiki", Phase: oauth.Linked}})
				<-time.After(connectionspage.SetsEvery / 2)
				s := w.since(at)
				if !strings.Contains(s, `id="account-wiki" data-phase="linked"`) {
					t.Fatalf("the account's change drew nothing:\n%s", s)
				}
				if !strings.Contains(s, connected) || strings.Contains(s, off) {
					t.Errorf("the redraw took back what the action showed:\n%s", s)
				}
			})
		})
	}
}

type countedWeb struct {
	noKey
	checks *atomic.Int32
}

func (c countedWeb) Check(ctx context.Context, s string) connweb.Availability {
	c.checks.Add(1)
	return c.noKey.Check(ctx, s)
}

var (
	targetRE = regexp.MustCompile(`hx-target="#([^"]+)"`)
	slotRE   = regexp.MustCompile(`<div class="settings-note" id="([^"]+)" role="status" hx-preserve="true"></div>`)
)

// aimed is the answer slots s holds, after checking that they are exactly the
// ones its buttons answer into, each once.
func aimed(t *testing.T, s string) string {
	t.Helper()
	targets, slots := map[string]bool{}, map[string]int{}
	for _, m := range targetRE.FindAllStringSubmatch(s, -1) {
		targets[m[1]] = true
	}
	for _, m := range slotRE.FindAllStringSubmatch(s, -1) {
		slots[m[1]]++
	}
	for id := range targets {
		if slots[id] != 1 {
			t.Errorf("%d slots %s for the buttons that answer into it:\n%s", slots[id], id, s)
		}
	}
	for id := range slots {
		if !targets[id] {
			t.Errorf("slot %s has no button:\n%s", id, s)
		}
	}
	return slotIDs(s)
}

// slotIDs is each slot s holds, once and in order.
func slotIDs(s string) string {
	ids := map[string]bool{}
	for _, m := range slotRE.FindAllStringSubmatch(s, -1) {
		ids[m[1]] = true
	}
	return strings.Join(slices.Sorted(maps.Keys(ids)), " ")
}

// An account and a skill set that appear while the page is open arrive with
// the slots their buttons answer into, on the stream and beside another
// action's answer, and leave with them. Each slot asks the browser to keep the
// one it shows, so a redraw for one row never takes another's link away.
func TestRowsBringTheirAnswerSlots(t *testing.T) {
	t.Run("first service mounted, last withdrawn", firstAndLastService)

	var accounts atomic.Pointer[fixedAccounts]
	var set atomic.Pointer[countedSets]
	accounts.Store(&fixedAccounts{{Server: "wiki", Phase: oauth.Linking}})
	set.Store(&countedSets{})
	d := settings.Deps{
		Accounts:  func() (connectionspage.Accounts, bool) { return *accounts.Load(), true },
		Hosted:    hosted.Views,
		SkillSets: func() (connectionspage.SkillSets, bool) { return set.Load(), true },
	}
	appear := func() {
		accounts.Store(&fixedAccounts{{Server: "tickets", Phase: oauth.Unlinked}, {Server: "wiki", Phase: oauth.Linking}})
		set.Store(&countedSets{views: views{{Connector: "notes", Kind: connector.SkillSet, Actions: []connector.Action{connector.Install}}}})
	}
	const one, all = "account-wiki-answer", "account-tickets-answer account-wiki-answer connector-notes-answer"
	if got := aimed(t, cards(t, d)); got != one {
		t.Fatalf("slots of the first page: %q, want %q", got, one)
	}
	synctest.Test(t, func(t *testing.T) {
		w := watch(t, d)
		<-time.After(time.Second)
		if got := aimed(t, w.since(0)); got != one {
			t.Fatalf("slots of the first frames: %q, want %q", got, one)
		}
		at := w.len()
		appear()
		<-time.After(connectionspage.SetsEvery + time.Second)
		if got := slotIDs(w.since(at)); got != all {
			t.Errorf("slots after two sources appeared: %q, want %q", got, all)
		}
		at = w.len()
		accounts.Store(&fixedAccounts{{Server: "wiki", Phase: oauth.Linking}})
		set.Store(&countedSets{})
		<-time.After(connectionspage.SetsEvery + time.Second)
		if last := w.since(at); !strings.Contains(last, `id="connections-mcp"`) || slotIDs(last[strings.LastIndex(last, `id="connections-mcp"`):]) != one {
			t.Errorf("slots after they went away, want %q:\n%s", one, last)
		}
	})

	appear()
	owner := peer{access.OwnerPrincipal()}
	_, body := serve(t, owner, settings.ConnectionAccountRoutes(d))("/connections/wiki/sign-out", url.Values{web.TokenField: {owner.FormToken()}})
	answer, live, _ := strings.Cut(body, "<section")
	if !strings.Contains(answer, `id="account-wiki-answer" role="status" data-outcome="unlinked"`) || strings.Contains(answer, "hx-preserve") {
		t.Errorf("the answer does not take its slot's place:\n%s", answer)
	}
	if got := aimed(t, live); got != all {
		t.Errorf("slots beside an answer: %q, want %q", got, all)
	}
}

// A page opened with no account or connector service says so in the card that
// the stream later redraws: the first service of any kind replaces the note
// with its rows, and the note comes back when the last one is withdrawn.
func firstAndLastService(t *testing.T) {
	accounts := func() (connectionspage.Accounts, bool) {
		return fixedAccounts{{Server: "wiki", Phase: oauth.Unlinked}}, true
	}
	set := &countedSets{views: views{{Connector: "notes", Kind: connector.SkillSet, Actions: []connector.Action{connector.Install}}}}
	for _, c := range []struct {
		name, row, slots string
		mounted          settings.Deps
	}{
		{"accounts", "connector-wiki", "account-wiki-answer", settings.Deps{Accounts: accounts, Hosted: hosted.Views}},
		{"skill sets", "connector-notes", "connector-notes-answer",
			settings.Deps{SkillSets: func() (connectionspage.SkillSets, bool) { return set, true }}},
		{"CLI accounts", "connector-gh", "", settings.Deps{Connectors: sources(views{{Connector: "gh", Kind: connector.CLIAccount}})}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var now atomic.Pointer[settings.Deps]
				now.Store(&settings.Deps{})
				d := settings.Deps{
					Accounts: func() (connectionspage.Accounts, bool) {
						if f := now.Load().Accounts; f != nil {
							return f()
						}
						return nil, false
					},
					Hosted: hosted.Views,
					Connectors: func() []connector.AccountSource {
						if f := now.Load().Connectors; f != nil {
							return f()
						}
						return nil
					},
					SkillSets: func() (connectionspage.SkillSets, bool) {
						if f := now.Load().SkillSets; f != nil {
							return f()
						}
						return nil, false
					},
				}
				page := cards(t, d)
				// shows checks the connectors' card s holds last, which must
				// name an element the first page has.
				shows := func(when, s string, held bool) {
					t.Helper()
					at := strings.LastIndex(s, `<section class="settings-card" id="connections-connectors"`)
					if at < 0 || strings.Count(page, `id="connections-connectors"`) != 1 {
						t.Fatalf("%s: no connectors' card to draw in place:\n%s\non the page\n%s", when, s, page)
					}
					card, _, _ := strings.Cut(s[at:], "</section>")
					if strings.Contains(card, `id="connections-held"`) != held || strings.Contains(card, `id="`+c.row+`"`) == held {
						t.Errorf("%s: want the unavailable note %v and the row %v:\n%s", when, held, !held, card)
					}
				}
				shows("the first page", page, true)
				w := watch(t, d)
				<-time.After(time.Second)
				shows("the first frame", w.since(0), true)

				at := w.len()
				now.Store(&c.mounted)
				<-time.After(time.Second)
				shows("the first service mounted", w.since(at), false)
				if got := aimed(t, w.since(at)); got != c.slots {
					t.Errorf("slots of the first service: %q, want %q", got, c.slots)
				}

				at = w.len()
				now.Store(&settings.Deps{})
				<-time.After(time.Second)
				shows("the last service withdrawn", w.since(at), true)
				if got := aimed(t, w.since(at)); got != "" {
					t.Errorf("slots with no service: %q, want none", got)
				}
			})
		})
	}
}

// Watching reads each saved grant once per oauth.GrantsEvery, however many tabs
// watch and for the servers' rows and the hosted connectors' together, never
// asks a web provider, and verifies the skill sets only every SetsEvery.
func TestWatchingReadsOnlyWhatItDraws(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var checks atomic.Int32
		grants := &countedSecrets{}
		accounts, err := oauth.New(oauth.Options{Secrets: secret.NewStore(grants), Origin: func() string { return "http://127.0.0.1:7777" }},
			oauth.Server{Name: "wiki", Issuer: "https://auth.example.com", Resource: "https://wiki.example.com"},
			oauth.Server{Name: "tickets", Issuer: "https://auth.example.com", Resource: "https://tickets.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		sets := &countedSets{views: views{{Connector: "notes", Kind: connector.SkillSet, Phase: connector.Connected}}}
		svc := connweb.New(connweb.Config{})
		if _, err := svc.RegisterSearch(countedWeb{checks: &checks}); err != nil {
			t.Fatal(err)
		}
		d := settings.Deps{
			Accounts:  func() (connectionspage.Accounts, bool) { return accounts, true },
			Hosted:    hosted.Views,
			SkillSets: func() (connectionspage.SkillSets, bool) { return sets, true },
			Web:       func() (connweb.Service, bool) { return svc, true },
		}
		cards(t, d)
		if checks.Load() == 0 {
			t.Fatal("the page itself does not ask the provider, so the test proves nothing")
		}
		<-time.After(oauth.GrantsEvery)
		checks.Store(0)
		grants.reads.Store(0)
		sets.reads.Store(0)
		w, other := watch(t, d), watch(t, d)
		<-time.After(connectionspage.SetsEvery + time.Second)
		if !strings.Contains(other.since(0), `id="account-wiki"`) {
			t.Fatalf("the second tab drew no account:\n%s", other.since(0))
		}
		for _, row := range []string{`id="account-wiki"`, `id="connector-wiki"`, `id="connector-notes"`} {
			if !strings.Contains(w.since(0), row) {
				t.Fatalf("the stream drew no %s:\n%s", row, w.since(0))
			}
		}
		if n := grants.reads.Load(); n != 4 {
			t.Errorf("two tabs read the grants of two servers %d times in 11 s, want 4", n)
		}
		if n := checks.Load(); n != 0 {
			t.Errorf("watching asked the web provider %d times", n)
		}
		if n := sets.reads.Load(); n != 4 {
			t.Errorf("two tabs verified the skill sets %d times in 11 s, want 4", n)
		}
	})
}
