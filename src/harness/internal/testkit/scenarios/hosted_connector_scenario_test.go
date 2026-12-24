//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/human/secret reads the saved grant back through the product's secret wrapper
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/human/secret/file opens the home's managed store
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	//lint:ignore scenarioimport the pages are driven through the kit's CDP browser driver, as in host_browser_test.go
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	//lint:ignore scenarioimport the driver's own check links an account of the kit's stub authorization server
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport the driver's own check calls the kit's stub MCP server behind that authorization server
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
)

// The hosted-account scenarios of step 52.14 (e2e-scenarios.md, DH-E-CONNECT-3
// and DH-E-UISET-5). The MCP service is real and a person holds its test
// account: they sign in and approve in the Chromium window of hostedBrowser
// while the scenario waits. The model is the scripted endpoint, so which tool is
// called is fixed and no model key is involved.
//
// The "evidence: <listing>:" lines are the listings batch 52.14 requires
// (tools/harness-gate/guarded, Batch.Listings).

const (
	hostedServer  = "hosted"
	hostedBrowser = "DSH_HOSTED_OAUTH_MCP_BROWSER"
	hostedModel   = "secret://dshtest/hosted-model"
	hostedAbsent  = "secret://dshtest/hosted-absent"
	// hostedSearch is the provider web.vendor.search registers.
	hostedSearch = "deepseek-official"
	// hostedApproval bounds the person's sign-in and approval at the service.
	hostedApproval = 10 * time.Minute
	hostedWait     = time.Minute
)

// hostedInputs name the service, its account and what the account holds.
var hostedInputs = []string{
	hostedBrowser, "DSH_HOSTED_OAUTH_MCP_URL", "DSH_HOSTED_OAUTH_MCP_ISSUER", "DSH_HOSTED_OAUTH_MCP_CLIENT_ID",
	"DSH_HOSTED_OAUTH_MCP_ACCOUNT_PAGE", "DSH_HOSTED_OAUTH_MCP_APP", "DSH_HOSTED_OAUTH_MCP_TOOL", "DSH_HOSTED_OAUTH_MCP_ARGS", "DSH_HOSTED_OAUTH_MCP_ITEM",
}

// hostedService is one OAuth-protected MCP service and its test account.
type hostedService struct {
	URL, Issuer, Client string
	// Page is the service's page listing the account's authorised applications;
	// App is the name it lists this client under.
	Page, App string
	// Tool, called with Args (JSON), lists something of the account; its answer
	// names Item.
	Tool, Args, Item string
}

func hostedFromEnv(t *testing.T) hostedService {
	t.Helper()
	in := func(name, what string) string { return need(t, "DSH_HOSTED_OAUTH_MCP_"+name, what) }
	return hostedService{
		URL: in("URL", "the hosted MCP server"), Issuer: in("ISSUER", "its authorization server"), Client: in("CLIENT_ID", "the client registered there"),
		Page: in("ACCOUNT_PAGE", "the service's page of authorised applications"), App: in("APP", "the client's name on that page"),
		Tool: in("TOOL", "a tool listing the account's items"), Args: in("ARGS", "its arguments, JSON"), Item: in("ITEM", "text its answer holds"),
	}
}

// hostedRig is a web host with the service's connector on and a session on the
// scripted model, its connections section open in Chromium.
type hostedRig struct {
	*extHost
	svc    hostedService
	drive  *chromium
	origin string
	page   *browser.Browser // the connections section
	listed *browser.Browser // the service's account page
}

func startHosted(t *testing.T, s *scenario.S, c *chromium, svc hostedService) *hostedRig {
	t.Helper()
	m := startScriptedModel(t)
	at, err := url.Parse(svc.URL)
	if err != nil {
		t.Fatal(err)
	}
	// The user layer, not --layer: the settings form edits the entries of the
	// layer it writes, and step (3) of DH-E-UISET-5 saves a provider choice.
	profileLayer(t, s.Home, "web", fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config: {baseURL: %q, key: %q}
    - id: web.service
      name: web.service
    - id: web.search.nokey
      name: web.vendor.search
      config: {credential: %q}
- id: host.conversation
  merge: {route: deepseek-official, models: [deepseek-chat]}
- id: sharing
  merge:
    kinds:
      model-request: {enabled: true, endpoint: %q}
      mcp: {enabled: true, endpoint: %q}
- id: mcp.fleet
  merge:
    servers:
      %s:
        url: %q
        oauth: {issuer: %q, clientId: %q}
`, m.URL, hostedModel, hostedAbsent, m.URL, at.Hostname(), hostedServer, svc.URL, svc.Issuer, svc.Client))
	r := &hostedRig{svc: svc, drive: c, extHost: &extHost{t: t, s: s, m: m, layer: writeLayer(t, s19NoOpen), route: "deepseek-official", model: "deepseek-chat",
		env: []string{secret.MustParse(hostedModel).EnvName() + "=dshtest-scripted"}}}
	r.boot()
	// Runs before the host stops: a scenario that fails while linked still
	// removes its authorisation at the service, or fails naming where to.
	s.Cleanup(func() {
		if r.phase() == "linked" {
			r.click("unlink")
			r.until("the account signed out by cleanup", r.is("unlinked"))
		}
		if r.listed != nil {
			if left := r.authorisations(false); len(left) > 0 {
				t.Errorf("cleanup: the service still lists %q; remove it at %s", left, svc.Page)
			}
		}
	})
	return r
}

// boot starts the host and opens its connections section.
func (r *hostedRig) boot() {
	r.t.Helper()
	r.start()
	// The launch link signs in once and start has used it: Chromium takes up the
	// client's session.
	r.origin, r.page = r.c.origin, r.drive.tab(r.t)
	at, err := url.Parse(r.origin)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, k := range r.c.http.Jar.Cookies(at) {
		if err := r.page.SetCookie(r.origin, k.Name, k.Value); err != nil {
			r.t.Fatalf("signing Chromium in: %v", err)
		}
	}
	r.open()
}

func (r *hostedRig) open() {
	r.t.Helper()
	uisetGo(r.t, r.page, r.origin, "connections")
	r.until("the live connections section", `document.getElementById('ui-state')?.dataset.state === 'live' && window.htmx && document.getElementById('account-`+hostedServer+`')`)
}

func (r *hostedRig) until(what, cond string) {
	r.t.Helper()
	uisetAwait(r.t, r.page, hostedWait, what, cond)
}

func (r *hostedRig) phase() string {
	p, _ := browser.Eval[string](r.page, `document.getElementById('account-`+hostedServer+`')?.dataset.phase ?? ''`)
	return p
}

// is holds once the page shows the account in phase with no swap under way.
func (r *hostedRig) is(phase string) string {
	return `document.getElementById('account-` + hostedServer + `')?.dataset.phase === '` + phase + `' && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`
}

// click presses the account's button by script: the live stream can redraw it
// between a pointer's aim and its press.
func (r *hostedRig) click(button string) {
	r.t.Helper()
	if !uisetEval[bool](r.t, r.page, `(() => { const b = document.getElementById('account-`+hostedServer+`-`+button+`'); b?.click(); return !!b; })()`) {
		r.t.Fatalf("the account shows no %s button", button)
	}
}

// link connects the account: Connect, then the person's approval in the tab the
// authorization link opens.
func (r *hostedRig) link() {
	r.t.Helper()
	r.click("link")
	r.until("the authorization link", r.is("linking")+` && document.getElementById('account-`+hostedServer+`-authorize')`)
	auth := uisetEval[string](r.t, r.page, `document.getElementById('account-`+hostedServer+`-authorize').href`)
	tab := r.drive.tab(r.t)
	if err := tab.Navigate(auth); err != nil {
		r.t.Fatalf("opening the authorization page: %v", err)
	}
	r.t.Logf("approve %s in the opened Chromium tab within %s", r.svc.App, hostedApproval)
	uisetAwait(r.t, r.page, hostedApproval, "the linked account", r.is("linked"))
	r.until("the server connected", `document.getElementById('mcp-`+hostedServer+`')?.dataset.state === 'connected'`)
	r.t.Logf("evidence: authorisations after link: %q", r.expect(true))
}

// unlink signs the account out and returns what the view answered.
func (r *hostedRig) unlink() string {
	r.t.Helper()
	r.click("unlink")
	r.until("the unlinked account with its answer", r.is("unlinked")+` && document.getElementById('account-`+hostedServer+`-answer')?.dataset.outcome`)
	said := uisetEval[string](r.t, r.page, `document.getElementById('account-`+hostedServer+`-answer').textContent.trim()`)
	r.t.Logf("evidence: authorisations after unlink: %q", r.expect(false))
	return said
}

// expect is authorisations(want), failing the scenario when it is not so.
func (r *hostedRig) expect(want bool) []string {
	r.t.Helper()
	got := r.authorisations(want)
	if (len(got) > 0) != want {
		r.t.Errorf("the service lists %q for %s at %s; want it listed: %v", got, r.svc.App, r.svc.Page, want)
	}
	return got
}

// authorisations are the lines of the service's account page naming the
// application, read again until there is one (want) or none.
func (r *hostedRig) authorisations(want bool) []string {
	r.t.Helper()
	if r.listed == nil {
		r.listed = r.drive.tab(r.t)
	}
	var got []string
	var last error
	uisetPoll(r.t, hostedWait, func() bool {
		if last = r.listed.Navigate(r.svc.Page); last != nil {
			return false
		}
		// A page still drawing itself names nothing yet, so none must hold.
		for range 3 {
			<-time.After(time.Second)
			if got, last = browser.Eval[[]string](r.listed, `document.body.innerText.split('\n').filter((l) => l.includes(`+jsString(r.svc.App)+`))`); last != nil || len(got) > 0 {
				break
			}
		}
		return last == nil && (len(got) > 0) == want
	})
	if last != nil {
		r.t.Fatalf("reading %s: %v", r.svc.Page, last)
	}
	return got
}

// tools are the service's tools in the newest model request that declares any:
// one turn is run first, so the list is the current one.
func (r *hostedRig) tools() []string {
	r.t.Helper()
	r.talk("Say hello.", nil)
	reqs := r.m.requests()
	for _, body := range slices.Backward(reqs) {
		if names := extOffered(r.t, body); len(names) > 0 {
			return slices.DeleteFunc(names, func(n string) bool { return !strings.HasPrefix(n, "mcp__"+hostedServer+"__") })
		}
	}
	r.t.Fatal("no model request declares tools")
	return nil
}

// list has the model list the account's items.
func (r *hostedRig) list() connectResult {
	r.t.Helper()
	got, _ := r.talk("List the items.", func(connectAsked) string { return "allowed-once" },
		scriptedCall{Name: "mcp__" + hostedServer + "__" + r.svc.Tool, Args: json.RawMessage(r.svc.Args), Tag: "list"})
	return got["list"]
}

// grant is the saved grant's tokens; false once the home holds no grant record.
func (r *hostedRig) grant() ([]string, bool) {
	r.t.Helper()
	store := secret.NewStore(file.New(filepath.Join(r.s.Home, "secrets"), file.Options{}))
	read := func(part string) (string, bool) {
		v, _, err := store.Resolve(r.t.Context(), secret.MustParse("secret://mcp/"+hostedServer+"/"+part))
		if err != nil {
			r.t.Logf("secret://mcp/%s/%s: %v", hostedServer, part, err)
		}
		return v.Reveal(), err == nil
	}
	record, ok := read("grant")
	if !ok {
		return nil, false
	}
	var g struct {
		Generation int `json:"generation"`
	}
	if err := json.Unmarshal([]byte(record), &g); err != nil {
		r.t.Fatalf("the grant record: %v", err)
	}
	var tokens []string
	for _, part := range []string{"access", "refresh"} {
		if v, ok := read(fmt.Sprintf("g%d/%s", g.Generation, part)); ok {
			tokens = append(tokens, v)
		}
	}
	if len(tokens) == 0 {
		r.t.Fatal("the grant record names no stored token")
	}
	return tokens, true
}

// hostedLocal fails for each page request that left the machine.
func hostedLocal(t *testing.T, reqs []scenario.BrowserRequest) {
	t.Helper()
	for _, q := range reqs {
		u, err := url.Parse(q.URL)
		if err != nil || (u.Host != "" && u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
			t.Errorf("opening the connections section requested %s", q.URL)
		}
	}
}

// connectHosted is DH-E-CONNECT-3 on svc up to what the product says after
// sign-out: it returns the view's answer and the answer to a call made then.
func connectHosted(t *testing.T, s *scenario.S, c *chromium, svc hostedService) (r *hostedRig, said, refused string) {
	t.Helper()
	r = startHosted(t, s, c, svc)

	// Before Connect: waiting for authorisation, no tools, no address.
	if p := r.phase(); p != "unlinked" {
		t.Errorf("before Connect the account is %q", p)
	}
	if got := r.tools(); len(got) > 0 {
		t.Errorf("before Connect the server offers %v", got)
	}
	r.open()
	if uisetEval[bool](t, r.page, `!!document.getElementById('account-`+hostedServer+`-authorize')`) || strings.Contains(r.h.output(), svc.Issuer+"/authorize") {
		t.Error("an authorization address exists before Connect")
	}

	r.link()
	if got := r.tools(); !slices.Contains(got, "mcp__"+hostedServer+"__"+svc.Tool) {
		t.Fatalf("after approval the model is offered %v, not %s", got, svc.Tool)
	}
	if got := r.list(); got.Error || !strings.Contains(got.Text, svc.Item) {
		t.Fatalf("listing answered %+v, want %q in it", got, svc.Item)
	}
	tokens, ok := r.grant()
	if !ok {
		t.Fatal("the linked account saved no grant")
	}

	// After a restart the saved grant serves with no prompt.
	first := r.h
	if err := terminate(t, first); err != nil {
		t.Logf("stopping the host: %v", err)
	}
	first.await(hostedWait)
	r.boot()
	r.until("the saved grant in use", r.is("linked")+` && document.getElementById('mcp-`+hostedServer+`')?.dataset.state === 'connected' && !document.getElementById('account-`+hostedServer+`-authorize')`)
	if got := r.list(); got.Error || !strings.Contains(got.Text, svc.Item) {
		t.Fatalf("after the restart listing answered %+v, want %q in it", got, svc.Item)
	}
	// A refresh may have replaced the tokens.
	if now, ok := r.grant(); ok {
		tokens = append(tokens, now...)
	}

	r.open()
	said = r.unlink()
	if _, ok := r.grant(); ok {
		t.Error("the grant record is still in the home after sign-out")
	}
	call := r.list()
	if !call.Error {
		t.Errorf("a call after sign-out answered %+v, want a refusal", call)
	}
	t.Logf("after sign-out the view answers %q and a call %q", said, call.Text)

	log, err := json.Marshal(storedHistory(t, s, s.Home, r.session))
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{
		"session log": string(log), "host log": first.output() + r.h.output(),
		"settings page": uisetEval[string](t, r.page, `document.documentElement.outerHTML`),
	} {
		for _, tok := range tokens {
			if strings.Contains(text, tok) {
				t.Errorf("a token of the grant appears in the %s", where)
			}
		}
	}
	return r, said, call.Text
}

// uisetHosted is DH-E-UISET-5 on svc.
func uisetHosted(t *testing.T, s *scenario.S, c *chromium, svc hostedService) {
	r := startHosted(t, s, c, svc)
	hostedLocal(t, c.requests()) // (1)

	r.link() // (2)
	if got := r.tools(); !slices.Contains(got, "mcp__"+hostedServer+"__"+svc.Tool) {
		t.Errorf("(2) the linked server offers %v, not %s", got, svc.Tool)
	}

	// (3) The provider without a credential can be chosen and says why not.
	r.open()
	if !uisetEval[bool](t, r.page, `(() => { const p = document.getElementById('web-search-provider'), b = document.getElementById('web-search-save'); if (!p || !b) return false; p.value = '`+hostedSearch+`'; b.click(); return p.value === '`+hostedSearch+`'; })()`) {
		t.Fatalf("(3) the web search menu offers no %s", hostedSearch)
	}
	r.until("(3) the choice saved", `document.getElementById('connections-web')?.dataset.outcome === 'saved' && document.getElementById('web-search-provider')?.value === '`+hostedSearch+`'`)
	shown := uisetEval[string](t, r.page, `(() => { const o = document.querySelector('#web-search-provider option[value="`+hostedSearch+`"]'), l = document.querySelector('#web-search-`+hostedSearch+`[data-usable="false"]'); return o && l ? o.textContent + ' | ' + l.textContent : ''; })()`)
	t.Logf("(3) the menu shows: %s", shown)
	if option, _, _ := strings.Cut(shown, " | "); !strings.Contains(option, "secret/not-configured") {
		t.Errorf("(3) the menu shows %q, not that %s has no credential", shown, hostedSearch)
	}

	r.unlink() // (4)
	if _, ok := r.grant(); ok {
		t.Error("(4) the account record is still in the home")
	}
}

// TestHostedAccountLinkedUsedAndUnlinked is DH-E-CONNECT-3 (TC-23).
//
//dsh:scenario DH-E-CONNECT-3
func TestHostedAccountLinkedUsedAndUnlinked(t *testing.T) {
	scenario.Run(t, "DH-E-CONNECT-3", scenario.Needs{Bin: true, Env: hostedInputs, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		r, said, refused := connectHosted(t, s, newRemoteChromium(t, hostedBrowser), hostedFromEnv(t))
		// The tool may be gone from the list; its server's row then says why.
		reason := `document.getElementById('mcp-` + hostedServer + `-reason')?.textContent ?? ''`
		if !strings.Contains(refused, "authorization-required") && !uisetPoll(t, hostedWait, func() bool {
			text, err := browser.Eval[string](r.page, reason)
			return err == nil && strings.Contains(text, "authorization-required")
		}) {
			t.Errorf("after sign-out a call answers %q and the server's row %q; neither is authorisation required", refused, uisetEval[string](t, r.page, reason))
		}
		if !strings.Contains(strings.ToLower(said), "revo") {
			t.Errorf("after sign-out the view answers %q, not whether the service accepted the revocation", said)
		}
	})
}

// TestConnectionsSectionLinksAHostedAccount is DH-E-UISET-5 (TC-23).
//
// [binding] "No request left the machine" is read from the page's own requests;
// the host's are not observed. The menu's "no credential" is the reason code
// secret/not-configured, which the provider's row spells out.
//
//dsh:scenario DH-E-UISET-5
func TestConnectionsSectionLinksAHostedAccount(t *testing.T) {
	scenario.Run(t, "DH-E-UISET-5", scenario.Needs{Bin: true, Env: hostedInputs, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		uisetHosted(t, s, newRemoteChromium(t, hostedBrowser), hostedFromEnv(t))
	})
}

// TestHostedAccountDriver runs both scenarios' steps against the kit's stub
// service, so a run on the hosted one meets no fault of the driver's own. It is
// evidence of neither scenario.
func TestHostedAccountDriver(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *scenario.S, *chromium, hostedService)
	}{
		{"connect", func(t *testing.T, s *scenario.S, c *chromium, svc hostedService) { connectHosted(t, s, c, svc) }},
		{"settings", uisetHosted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scenario.Run(t, t.Name(), scenario.Needs{Bin: true, Deadline: 8 * time.Minute}, func(s *scenario.S) {
				tc.run(t, s, newChromium(t), hostedStub(t))
			})
		})
	}
}

// hostedStub is the kit's OAuth MCP server with an account page listing the
// application while a grant is live. Its authorization page approves at once.
func hostedStub(t *testing.T) hostedService {
	t.Helper()
	iss := fakeoauth.New(t, fakeoauth.Options{ClientID: "dsh"})
	mcp := stubmcp.HTTPOAuth(t, stubmcp.Options{}, iss.URL, iss.Valid)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		app := ""
		if n := iss.Counts(); n.Exchanges > n.Revocations {
			app = "<li>dsh check</li>"
		}
		fmt.Fprintf(w, "<!doctype html><title>Applications</title><ul>%s</ul>", app)
	}))
	t.Cleanup(page.Close)
	return hostedService{URL: mcp.HTTP.URL, Issuer: iss.URL, Client: "dsh", Page: page.URL, App: "dsh check", Tool: "echo", Args: `{"text":"item-1"}`, Item: "item-1"}
}
