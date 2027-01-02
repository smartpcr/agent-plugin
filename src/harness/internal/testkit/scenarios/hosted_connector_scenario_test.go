//go:build scenario

package scenarios

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/util/herr tells a reference the store does not hold from a store that cannot be read
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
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
	"DSH_HOSTED_OAUTH_MCP_ACCOUNT_PAGE", "DSH_HOSTED_OAUTH_MCP_APP", "DSH_HOSTED_OAUTH_MCP_ANCHOR", "DSH_HOSTED_OAUTH_MCP_TOOL", "DSH_HOSTED_OAUTH_MCP_ARGS", "DSH_HOSTED_OAUTH_MCP_ITEM",
}

// hostedService is one OAuth-protected MCP service and its test account.
type hostedService struct {
	URL, Issuer, Client string
	// Page is the service's page listing the account's authorised applications;
	// App is the name it lists this client under and Anchor that of another
	// application the account keeps authorised: the page shows it once its list
	// has loaded for the signed-in account, whether or not App is in it.
	Page, App, Anchor string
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
		Anchor: in("ANCHOR", "another application that page keeps listing"),
		Tool:   in("TOOL", "a tool listing the account's items"), Args: in("ARGS", "its arguments, JSON"), Item: in("ITEM", "text its answer holds"),
	}
}

// hostedAnswers is the check of service:hosted-oauth-mcp: its address answers a
// request without a credential within hostedWait, a refusal included. Its error
// never holds the address.
func hostedAnswers(ctx context.Context, svc hostedService) error {
	ctx, cancel := context.WithTimeout(ctx, hostedWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, svc.URL, nil)
	if err != nil {
		return errors.New("the address of the hosted MCP server is no URL")
	}
	if req.URL.User != nil { // the client would send it
		return errors.New("the address of the hosted MCP server holds a credential")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("the hosted MCP server does not answer")
	}
	defer res.Body.Close()
	if res.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("the hosted MCP server answered %d", res.StatusCode)
	}
	return nil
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
	// granted holds from the approval until the service no longer lists the
	// application; seen is the listing that last named it and took how long that
	// one needed to show it. load bounds the wait for one reading's list; zero is
	// half of hostedWait.
	granted bool
	seen    hostedListing
	took    time.Duration
	load    time.Duration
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
	t.Logf("evidence: versions: Chromium %s", s19Version(t, r.page))
	return r
}

// disconnect is the cleanup of a scenario that ends while linked: it signs the
// account out on the running host and, whatever came of that, fails naming where
// to remove an authorisation the service still lists.
func (r *hostedRig) disconnect() {
	if !r.granted {
		return
	}
	defer func() {
		r.granted = false // an earlier host's cleanup has nothing to add
		if left := r.authorisations(false); len(left) > 0 {
			r.t.Errorf("cleanup: the service still lists %q; remove it at %s", left, r.svc.Page)
		}
	}()
	r.open()
	if r.phase() == "linked" {
		r.click("unlink")
		r.until("the account signed out by cleanup", r.is("unlinked"))
	}
	if len(r.grant()) > 0 {
		r.t.Error("cleanup: the grant is still in the home")
	}
}

// boot starts the host and opens its connections section.
func (r *hostedRig) boot() {
	r.t.Helper()
	r.start()
	// The launch link signs in once and start has used it: Chromium takes up the
	// client's session.
	r.origin, r.page = r.c.origin, r.drive.tab(r.t)
	// Cleanups run last first, so each host's own runs before that host stops.
	r.s.Cleanup(r.disconnect)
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
	r.granted = true
	if err := tab.Navigate(auth); err != nil {
		r.t.Fatalf("opening the authorization page: %v", err)
	}
	r.t.Logf("approve %s in the opened Chromium tab within %s", r.svc.App, hostedApproval)
	uisetAwait(r.t, r.page, hostedApproval, "the linked account", r.is("linked"))
	r.until("the server connected", `document.getElementById('mcp-`+hostedServer+`')?.dataset.state === 'connected'`)
	r.t.Logf("evidence: authorisations after link: %q", r.expect(true))
}

// hostedRevoked is what the view says for each data-revocation the sign-out of a
// linked account can have.
var hostedRevoked = map[string]string{
	"accepted":    "The service accepted the revocation.",
	"failed":      "The revocation was not confirmed:",
	"unsupported": "The service offers no revocation.",
}

// unlink signs the account out and returns what the view answered: its text and
// the outcome of the revocation, which the text must state.
func (r *hostedRig) unlink() (said, revocation string) {
	r.t.Helper()
	r.click("unlink")
	r.until("the unlinked account with its answer", r.is("unlinked")+` && document.getElementById('account-`+hostedServer+`-answer')?.dataset.outcome`)
	got := uisetEval[[]string](r.t, r.page, `(() => { const a = document.getElementById('account-`+hostedServer+`-answer'); return [a.textContent.trim(), a.dataset.revocation ?? '']; })()`)
	said, revocation = got[0], got[1]
	if text, ok := hostedRevoked[revocation]; !ok || !strings.Contains(said, text) {
		r.t.Errorf("after sign-out the view answers %q with data-revocation %q; want an outcome of the revocation and its text", said, revocation)
	}
	if len(r.grant()) > 0 {
		r.t.Error("after sign-out the grant is still in the home")
	}
	left := r.expect(false)
	r.granted = len(left) > 0
	r.t.Logf("evidence: authorisations after unlink: %q", left)
	return said, revocation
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
// application, read again until there is one (want) or the same listing no
// longer has any. A page that cannot show that fails the scenario.
func (r *hostedRig) authorisations(want bool) []string {
	r.t.Helper()
	if r.listed == nil {
		r.listed = r.drive.tab(r.t)
	}
	var got hostedListing
	var last error
	uisetPoll(r.t, hostedWait, func() bool {
		got, last = r.listing(want)
		return last == nil && (len(got.Apps) > 0) == want
	})
	if last != nil {
		r.t.Fatalf("reading %s, where %s may still be authorised: %v", r.svc.Page, r.svc.App, last)
	}
	return got.Apps
}

// hostedListing is one reading of the service's account page.
type hostedListing struct {
	At     string // its address, without query and fragment
	Status int    // of the document's response
	Title  string
	Head   string // its first heading
	SignIn bool   // it asks for a password
	Apps   []string
	Loaded bool // it shows the anchor
	// Rows, when it shows both, is whether the anchor and the application are
	// entries of one list: like elements of one parent.
	Rows bool
}

// hostedRead evaluates to the hostedListing of the page shown.
const hostedRead = `(() => {
	const app = %s, anchor = %s;
	const shows = (text) => [...document.body?.querySelectorAll('*') ?? []].findLast((e) => !e.matches('script, style, template') && e.checkVisibility() && e.innerText?.includes(text));
	const a = shows(anchor), b = shows(app);
	let row = a;
	while (row && b && row.parentElement && !row.parentElement.contains(b)) row = row.parentElement;
	const other = row && b && !row.contains(b) ? [...row.parentElement.children].find((e) => e.contains(b)) : null;
	return {
		At: location.origin + location.pathname, Status: performance.getEntriesByType('navigation')[0]?.responseStatus ?? 0,
		Title: document.title, Head: document.querySelector('h1')?.innerText ?? '', SignIn: !!document.querySelector('input[type=password]'),
		Apps: (document.body?.innerText ?? '').split('\n').filter((l) => l.includes(app)),
		Loaded: !!a, Rows: !!other && other.tagName === row.tagName && other.className === row.className };
})()`

// proves is nil when got is the account's loaded listing, so what it names and
// what it lacks are both evidence: the service answered it, signed in, and it
// shows the anchor. The anchor must have been an entry of the list that named the
// application, not text the page has before its list; a listing without the
// application must be that same page.
func (r *hostedRig) proves(got hostedListing) error {
	switch {
	case got.Status != http.StatusOK || got.SignIn:
		return fmt.Errorf("%+v is not the page of a signed-in account", got)
	case !got.Loaded:
		return fmt.Errorf("%+v does not show %s, so its list has not loaded", got, r.svc.Anchor)
	case len(got.Apps) > 0 && !got.Rows:
		return fmt.Errorf("%s is no entry of the list that names %s, so it does not show that the list has loaded: %+v", r.svc.Anchor, r.svc.App, got)
	case len(got.Apps) == 0 && r.seen.At == "":
		return fmt.Errorf("it never listed %s, so naming none proves nothing", r.svc.App)
	case len(got.Apps) == 0 && (got.At != r.seen.At || got.Title != r.seen.Title || got.Head != r.seen.Head):
		return fmt.Errorf("%+v is not the listing that named %s, %+v", got, r.svc.App, r.seen)
	}
	return nil
}

// listing opens the account page and reads it until it proves that the
// application is listed, or has proved for long enough that it is not: three
// times as long as the listing that named it took. A page that proves neither
// within load is an error; want accepts no absence as the answer before that.
func (r *hostedRig) listing(want bool) (got hostedListing, err error) {
	if err := r.listed.Navigate(r.svc.Page); err != nil {
		return got, err
	}
	began, hold := time.Now(), max(3*time.Second, 3*r.took)
	var gone time.Time // since when it proves the absence
	for limit := began.Add(cmp.Or(r.load, hostedWait/2)); ; {
		<-time.After(250 * time.Millisecond)
		if got, err = browser.Eval[hostedListing](r.listed, fmt.Sprintf(hostedRead, jsString(r.svc.App), jsString(r.svc.Anchor))); err != nil {
			return got, err
		}
		err = r.proves(got)
		switch now := time.Now(); {
		case err == nil && len(got.Apps) > 0:
			if want {
				r.seen, r.took = got, now.Sub(began)
			}
			return got, nil
		case err != nil:
			gone = time.Time{}
			if now.After(limit) {
				return got, err
			}
		case gone.IsZero():
			gone = now
		case now.Sub(gone) >= hold:
			return got, nil
		}
	}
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

// grant is the saved grant's tokens; none once the home holds nothing of it. A
// store that cannot say fails the scenario.
func (r *hostedRig) grant() []string {
	r.t.Helper()
	tokens, err := hostedGrant(r.t.Context(), file.New(filepath.Join(r.s.Home, "secrets"), file.Options{}))
	if err != nil {
		r.t.Fatal(err)
	}
	return tokens
}

// hostedGrant is the tokens of the grant store holds. It has none only when the
// store says that it holds no grant record and lists nothing else of the
// account; a failed read, and a token without its record, are errors.
func hostedGrant(ctx context.Context, store *file.Store) ([]string, error) {
	const base = "secret://mcp/" + hostedServer + "/"
	record, err := store.Get(ctx, secret.MustParse(base+"grant"))
	if herr.Has(err, secret.ReasonNotConfigured) {
		refs, err := store.Stored(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing the home's secret store: %w", err)
		}
		if refs = slices.DeleteFunc(refs, func(r secret.Ref) bool { return !strings.HasPrefix(r.String(), base) }); len(refs) > 0 {
			return nil, fmt.Errorf("the home holds no grant record and still %v", refs)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %sgrant: %w", base, err)
	}
	var g struct {
		Generation int `json:"generation"`
	}
	if err := json.Unmarshal([]byte(record.Reveal()), &g); err != nil {
		return nil, fmt.Errorf("the grant record: %w", err)
	}
	var tokens []string
	for _, part := range []string{"access", "refresh"} {
		v, err := store.Get(ctx, secret.MustParse(fmt.Sprintf("%sg%d/%s", base, g.Generation, part)))
		switch {
		case err == nil:
			tokens = append(tokens, v.Reveal())
		case !herr.Has(err, secret.ReasonNotConfigured):
			return nil, fmt.Errorf("reading the grant's %s token: %w", part, err)
		}
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("the grant record names no stored token")
	}
	return tokens, nil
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

// restartHosted is DH-E-CONNECT-3 on svc up to the restart: the account is
// linked, used, and used again by a second host. It returns the grant's tokens
// and the first host.
func restartHosted(t *testing.T, s *scenario.S, c *chromium, svc hostedService) (r *hostedRig, tokens []string, first *dshHost) {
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
	if tokens = r.grant(); len(tokens) == 0 {
		t.Fatal("the linked account saved no grant")
	}

	// After a restart the saved grant serves with no prompt.
	first = r.h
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
	return r, append(tokens, r.grant()...), first
}

// connectHosted is DH-E-CONNECT-3 on svc. It returns the outcome of the
// revocation as the view states it.
func connectHosted(t *testing.T, s *scenario.S, c *chromium, svc hostedService) string {
	t.Helper()
	r, tokens, first := restartHosted(t, s, c, svc)

	r.open()
	said, revocation := r.unlink()
	call := r.list()
	if !call.Error || !strings.HasPrefix(call.Text, "mcp/authorization-required: ") {
		t.Errorf("a call after sign-out answered %+v, want mcp/authorization-required", call)
	}
	t.Logf("after sign-out the view answers %q (revocation %s) and a call %q", said, revocation, call.Text)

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
	return revocation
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
}

// TestHostedAccountLinkedUsedAndUnlinked is DH-E-CONNECT-3 (TC-23).
//
//dsh:scenario DH-E-CONNECT-3
func TestHostedAccountLinkedUsedAndUnlinked(t *testing.T) {
	scenario.Run(t, "DH-E-CONNECT-3", scenario.Needs{Bin: true, Env: hostedInputs, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		svc := hostedFromEnv(t)
		m5Preflight(t, "hosted-oauth-mcp", hostedAnswers(s.Context(), svc))
		connectHosted(t, s, newRemoteChromium(t, hostedBrowser), svc)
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
		svc := hostedFromEnv(t)
		m5Preflight(t, "hosted-oauth-mcp", hostedAnswers(s.Context(), svc))
		uisetHosted(t, s, newRemoteChromium(t, hostedBrowser), svc)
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
		{"connect", func(t *testing.T, s *scenario.S, c *chromium, svc hostedService) {
			if got := connectHosted(t, s, c, svc); got != "accepted" {
				t.Errorf("the stub accepts the revocation; the view says %q", got)
			}
		}},
		{"settings", uisetHosted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scenario.Run(t, t.Name(), scenario.Needs{Bin: true, Deadline: 8 * time.Minute}, func(s *scenario.S) {
				tc.run(t, s, newChromium(t), hostedStub(t))
			})
		})
	}
}

// TestHostedCleanupSignsOutAfterARestart ends a scenario with the account linked
// on its second host, as one failing there does: its cleanup signs the account
// out while that host still runs.
func TestHostedCleanupSignsOutAfterARestart(t *testing.T) {
	svc := hostedStub(t)
	scenario.Run(t, t.Name(), scenario.Needs{Bin: true, Deadline: 8 * time.Minute}, func(s *scenario.S) {
		restartHosted(t, s, newChromium(t), svc)
	})
	resp, err := http.Get(svc.Page)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || strings.Contains(string(body), svc.App) {
		t.Errorf("after the cleanup the service lists %q (%v)", body, err)
	}
}

// TestHostedServiceAnswers: a service that refuses a request without a credential
// answers; one that fails or is gone does not, and the error keeps its address back.
// An address that holds a credential is not asked.
func TestHostedServiceAnswers(t *testing.T) {
	var status, asked atomic.Int32
	status.Store(http.StatusUnauthorized)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	t.Cleanup(srv.Close)
	svc := hostedService{URL: strings.Replace(srv.URL, "://", "://user:marker@", 1)}
	if err := hostedAnswers(t.Context(), svc); err == nil || strings.Contains(err.Error(), "marker") || asked.Load() != 0 {
		t.Errorf("an address with a credential: %v after %d requests, want an error without it and no request", err, asked.Load())
	}
	svc.URL = srv.URL
	if err := hostedAnswers(t.Context(), svc); err != nil {
		t.Errorf("a service that refuses: %v, want none", err)
	}
	fails := func(what string) {
		t.Helper()
		if err := hostedAnswers(t.Context(), svc); err == nil || strings.Contains(err.Error(), srv.URL) {
			t.Errorf("%s: %v, want an error without the address", what, err)
		}
	}
	status.Store(http.StatusBadGateway)
	fails("a service that fails")
	srv.Close()
	fails("a service that is gone")
}

// TestHostedListingNeedsItsLoadedList: only the signed-in account's page, with
// its list loaded, shows that the application is listed or is gone.
func TestHostedListingNeedsItsLoadedList(t *testing.T) {
	const (
		shell = "<!doctype html><title>Applications</title><h1>Applications</h1><ul></ul>"
		kept  = "<li>kept app</li>"
		app   = "<li>dsh check</li>"
	)
	listing := func(rows string) string { return strings.Replace(shell, "<ul>", "<ul>"+rows, 1) }
	show := func(status int, html string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(status)
			fmt.Fprint(w, html)
		}
	}
	late := func(ms int, rows string) http.HandlerFunc {
		return show(http.StatusOK, shell+fmt.Sprintf("<script>setTimeout(() => { document.querySelector(`ul`).innerHTML = `%s` }, %d)</script>", rows, ms))
	}
	var serve atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/apps", func(w http.ResponseWriter, q *http.Request) { serve.Load().(http.HandlerFunc)(w, q) })
	mux.HandleFunc("/login", show(http.StatusOK, "<!doctype html><title>Sign in</title><h1>Sign in to list dsh check and kept app</h1>"))
	page := httptest.NewServer(mux)
	t.Cleanup(page.Close)

	r := &hostedRig{svc: hostedService{Page: page.URL + "/apps", App: "dsh check", Anchor: "kept app"}, listed: newChromium(t).tab(t), load: time.Second}
	refuses := func(name string, h http.HandlerFunc, wants ...bool) {
		t.Helper()
		serve.Store(h)
		for _, want := range wants {
			if got, err := r.listing(want); err == nil {
				t.Errorf("%s is taken for the listing (want it listed: %v): %+v", name, want, got)
			}
		}
	}
	refuses("a page that never named the application", show(http.StatusOK, listing(kept)), false)
	refuses("a page naming the application without the anchor", show(http.StatusOK, listing(app)), true, false)
	refuses("an anchor outside the list", show(http.StatusOK, "<p>kept app</p>"+listing(app)), true)

	serve.Store(late(500, kept+app))
	if got, err := r.listing(true); err != nil || len(got.Apps) != 1 {
		t.Fatalf("the listing: %+v, %v", got, err)
	}
	both := []bool{true, false}
	refuses("a redirect to the sign-in", func(w http.ResponseWriter, q *http.Request) { http.Redirect(w, q, "/login", http.StatusFound) }, both...)
	refuses("a sign-in in place", show(http.StatusOK, listing(kept+app)+"<input type=password>"), both...)
	refuses("an error page", show(http.StatusInternalServerError, listing(kept+app)), both...)
	refuses("another page", show(http.StatusOK, "<!doctype html><title>Applications</title><h1>Try again later</h1><p>kept app</p>"), false)

	// The list arrives after any delay the listing before it would suggest.
	const slow = 8 * time.Second
	hold := max(3*time.Second, 3*r.took)
	if slow <= hold {
		t.Fatalf("the slow list of %s comes within the hold of %s", slow, hold)
	}
	refuses("a list still loading", late(int(slow.Milliseconds()), kept+app), false)
	r.load = 2 * slow
	if got, err := r.listing(false); err != nil || len(got.Apps) != 1 {
		t.Errorf("a slow list: %+v, %v; want the application found", got, err)
	}
	serve.Store(show(http.StatusOK, listing(kept)))
	if got, err := r.listing(false); err != nil || len(got.Apps) != 0 {
		t.Errorf("the list without the application: %+v, %v", got, err)
	}
}

// TestHostedGrantReadFailureIsNotAbsence: the home holds nothing of the account
// only when its store can be read and lists nothing of it.
func TestHostedGrantReadFailureIsNotAbsence(t *testing.T) {
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "secrets")
	store := file.New(dir, file.Options{})
	set := func(part, v string) {
		t.Helper()
		if _, err := store.Set(ctx, secret.MustParse("secret://mcp/"+hostedServer+"/"+part), secret.NewValue(v), ""); err != nil {
			t.Fatal(err)
		}
	}
	unset := func(part string) {
		t.Helper()
		if err := store.Unset(ctx, secret.MustParse("secret://mcp/"+hostedServer+"/"+part)); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(when string, want []string, fails bool) {
		t.Helper()
		if got, err := hostedGrant(ctx, store); !slices.Equal(got, want) || (err != nil) != fails {
			t.Errorf("%s: %d tokens, %v; want %d, an error: %v", when, len(got), err, len(want), fails)
		}
	}
	expect("an empty home", nil, false)
	set("grant", `{"generation":2}`)
	expect("a record without tokens", nil, true)
	set("g2/access", "a")
	set("g2/refresh", "r")
	expect("a linked account", []string{"a", "r"}, false)
	unset("grant")
	expect("tokens without their record", nil, true)
	unset("g2/access")
	expect("a refresh token without its record", nil, true)
	unset("g2/refresh")
	expect("a signed-out account", nil, false)
	set("grant", `{"generation":2}`)
	store = file.New(dir, file.Options{Keys: file.KeyFile(filepath.Join(t.TempDir(), "key"))})
	expect("a store its key does not open", nil, true)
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
		fmt.Fprintf(w, "<!doctype html><title>Applications</title><ul><li>kept app</li>%s</ul>", app)
	}))
	t.Cleanup(page.Close)
	return hostedService{URL: mcp.HTTP.URL, Issuer: iss.URL, Client: "dsh", Page: page.URL, App: "dsh check", Anchor: "kept app", Tool: "echo", Args: `{"text":"item-1"}`, Item: "item-1"}
}
