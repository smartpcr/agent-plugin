package deepseekapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var (
	bg     = context.Background()
	apiKey = secret.MustParse("secret://deepseek/api-key")
	grant  = secret.MustParse("secret://deepseek/account")
)

const keyValue = "sk-vendor-dummy-1234"

// vendor is a loopback fake of the vendor's Search and Fetch APIs. Every event,
// the provider's pre-send record and the server's receipt, lands in one log.
type vendor struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	events []string
	bodies []map[string]any
	auths  []string
	answer func(n int, w http.ResponseWriter, r *http.Request)
}

func (v *vendor) log(e string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.events = append(v.events, e)
}

func (v *vendor) hits() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.bodies)
}

type clock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slept = append(c.slept, d)
	c.now = c.now.Add(d)
	return nil
}

type fixture struct {
	v      *vendor
	store  *secret.Store
	clock  *clock
	search *deepseekapi.Search
	fetch  *deepseekapi.Fetch
}

func setup(t *testing.T, cfg deepseekapi.Config, routes account.RouteKind, question string) *fixture {
	t.Helper()
	return setupWith(t, cfg, routes, question, nil)
}

// setupWith is setup with edit applied to the options before New.
func setupWith(t *testing.T, cfg deepseekapi.Config, routes account.RouteKind, question string, edit func(*deepseekapi.Options, *vendor, *secret.Store)) *fixture {
	t.Helper()
	v := &vendor{t: t}
	v.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		v.mu.Lock()
		v.bodies = append(v.bodies, body)
		v.auths = append(v.auths, r.Header.Get("Authorization"))
		n := len(v.bodies)
		v.events = append(v.events, "recv "+r.URL.Path)
		v.mu.Unlock()
		if v.answer != nil {
			v.answer(n, w, r)
			return
		}
		switch r.URL.Path {
		case "/v1/tools/search":
			_, _ = io.WriteString(w, `{"results":[{"title":"A","url":"https://a.example/","snippet":"sa","date":null},`+
				`{"title":"B","url":"https://b.example/","snippet":"","summary":"sum-b","date":"2026-01-01"}]}`)
		case "/v1/tools/fetch":
			_, _ = io.WriteString(w, `{"content":"# page"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(v.srv.Close)
	dir := filepath.Join(t.TempDir(), "secrets")
	st := secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	if _, err := st.Set(bg, apiKey, secret.NewValue(keyValue), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	auth := account.NewAuthorizer(account.Config{APIKey: apiKey, InferenceOrigin: v.srv.URL}, st, routes)
	clk := &clock{now: time.Unix(1_800_000_000, 0)}
	o := deepseekapi.Options{
		Auth: auth, InferenceOrigin: v.srv.URL, Now: clk.Now, Sleep: clk.Sleep, Mask: st.MaskString,
		Clients: func(_ context.Context, _ string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			c := *v.srv.Client()
			c.CheckRedirect = redirect
			return &c, func() {}, nil
		},
		Record: func(r deepseekapi.Request) {
			if strings.Contains(r.Endpoint, keyValue) {
				t.Errorf("the record carries the key: %+v", r)
			}
			v.log("record " + r.Provider + " " + string(r.Kind))
		},
		Question: func(context.Context) string { return question },
	}
	if edit != nil {
		edit(&o, v, st)
	}
	s, f, err := deepseekapi.New(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{v: v, store: st, clock: clk, search: s, fetch: f}
}

// DH-T-CONNECT-19: mapping and count; no prompt text by default; the record of a
// request precedes it and holds no secret; a fetch result has no status.
//
//dsh:test DH-T-CONNECT-19
func TestSearchAndFetchMapping(t *testing.T) {
	fx := setup(t, deepseekapi.Config{}, nil, "what is   the weather")
	res, err := fx.search.Search(bg, web.SearchRequest{Query: "weather", MaxResults: 3})
	if err != nil {
		t.Fatal(err)
	}
	want := []web.Source{{Title: "A", URL: "https://a.example/", Snippet: "sa"}, {Title: "B", URL: "https://b.example/", Snippet: "sum-b"}}
	if res.Provider != deepseekapi.SearchID || res.Query != "weather" || len(res.Sources) != 2 || res.Sources[0] != want[0] || res.Sources[1] != want[1] {
		t.Fatalf("mapped %+v", res)
	}
	body := fx.v.bodies[0]
	if body["count"] != float64(3) || body["query"] != "weather" || body["need_content"] != false {
		t.Errorf("request body %v", body)
	}
	if _, ok := body["ori_question"]; ok {
		t.Error("the user's question was sent with sendOriginalQuestion off")
	}
	if fx.v.auths[0] != "Bearer "+keyValue {
		t.Errorf("authorization %q", fx.v.auths[0])
	}
	got, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://page.example/x"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != deepseekapi.FetchID || got.Status != 0 || got.FinalURL != "" || got.Body.Kind != web.BodyText || got.Body.Text != "# page" {
		t.Errorf("fetch %+v", got)
	}
	wantEvents := []string{"record deepseek-search-api api-key", "recv /v1/tools/search", "record deepseek-fetch-api api-key", "recv /v1/tools/fetch"}
	if strings.Join(fx.v.events, "|") != strings.Join(wantEvents, "|") {
		t.Errorf("events %q", fx.v.events)
	}

	fx = setup(t, deepseekapi.Config{SendOriginalQuestion: true, Count: 2}, nil, "  what  is\n"+strings.Repeat("é", 200))
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q", MaxResults: 7}); err != nil {
		t.Fatal(err)
	}
	q, _ := fx.v.bodies[0]["ori_question"].(string)
	if !strings.HasPrefix(q, "what is é") || len([]rune(q)) != 128 || fx.v.bodies[0]["count"] != float64(2) {
		t.Errorf("bounded question %q, count %v", q, fx.v.bodies[0]["count"])
	}
}

// The limiter, shared by search and fetch, holds the third start in one second.
func TestLimiterOnFakeClock(t *testing.T) {
	fx := setup(t, deepseekapi.Config{RequestsPerSecond: 2}, nil, "")
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); err != nil {
		t.Fatal(err)
	}
	if len(fx.clock.slept) != 0 {
		t.Fatalf("slept before the limit: %v", fx.clock.slept)
	}
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "b"}); err != nil {
		t.Fatal(err)
	}
	if len(fx.clock.slept) != 1 || fx.clock.slept[0] != time.Second+time.Millisecond {
		t.Errorf("third start waited %v", fx.clock.slept)
	}
}

// One bounded retry on 429: after the named wait; never a second; not when the
// wait would pass the call's deadline.
func TestOneRetryOnRateLimit(t *testing.T) {
	limited := func(times int) func(int, http.ResponseWriter, *http.Request) {
		return func(n int, w http.ResponseWriter, _ *http.Request) {
			if n <= times {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = io.WriteString(w, `{"results":[]}`)
		}
	}
	fx := setup(t, deepseekapi.Config{}, nil, "")
	fx.v.answer = limited(1)
	if res, err := fx.search.Search(bg, web.SearchRequest{Query: "q"}); err != nil || len(res.Sources) != 0 {
		t.Fatalf("retry: %+v, %v", res, err)
	}
	if fx.v.hits() != 2 || len(fx.clock.slept) != 1 || fx.clock.slept[0] != 2*time.Second {
		t.Errorf("hits %d, slept %v", fx.v.hits(), fx.clock.slept)
	}

	fx = setup(t, deepseekapi.Config{}, nil, "")
	fx.v.answer = limited(5)
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q"}); !herr.Has(err, deepseekapi.ReasonRateLimited) {
		t.Fatalf("two 429s = %v", err)
	}
	if fx.v.hits() != 2 {
		t.Errorf("hits %d, want 2", fx.v.hits())
	}

	fx = setup(t, deepseekapi.Config{}, nil, "")
	fx.v.answer = limited(5)
	ctx, cancel := context.WithDeadline(bg, fx.clock.Now().Add(time.Second))
	defer cancel()
	if _, err := fx.search.Search(ctx, web.SearchRequest{Query: "q"}); !herr.Has(err, deepseekapi.ReasonRateLimited) {
		t.Fatalf("past the deadline = %v", err)
	}
	if fx.v.hits() != 1 {
		t.Errorf("retried past the deadline: %d hits", fx.v.hits())
	}
}

// A 401 withholds the provider, with no further request, until the credential
// changes.
func TestRejectedCredentialWithheldUntilChanged(t *testing.T) {
	fx := setup(t, deepseekapi.Config{}, nil, "")
	fx.v.answer = func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"bad key `+keyValue+`"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"content":"ok"}`)
	}
	_, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"})
	if !herr.Has(err, deepseekapi.ReasonCredentialRejected) || strings.Contains(err.Error(), keyValue) {
		t.Fatalf("401 = %v", err)
	}
	if a := fx.fetch.Check(bg, ""); a.Usable || a.Reason != deepseekapi.ReasonCredentialRejected {
		t.Errorf("after 401 Check = %+v", a)
	}
	if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); !herr.Has(err, deepseekapi.ReasonCredentialRejected) || fx.v.hits() != 1 {
		t.Fatalf("withheld fetch = %v after %d hits", err, fx.v.hits())
	}
	if _, err := fx.store.Set(bg, apiKey, secret.NewValue("sk-vendor-dummy-5678"), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	if got, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); err != nil || got.Body.Text != "ok" {
		t.Fatalf("after the key changed: %+v, %v", got, err)
	}
}

// A 401 is charged to the credential that request carried: when the key is
// rotated while the request is in flight, the new key is not withheld.
func TestRejectionBoundToTheSentCredential(t *testing.T) {
	fx := setup(t, deepseekapi.Config{}, nil, "")
	const rotated = "sk-vendor-dummy-rotated"
	fx.v.answer = func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			if _, err := fx.store.Set(bg, apiKey, secret.NewValue(rotated), secret.AnyRevision); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+rotated {
			t.Errorf("second request sent %q", r.Header.Get("Authorization"))
		}
		_, _ = io.WriteString(w, `{"content":"ok"}`)
	}
	if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); !herr.Has(err, deepseekapi.ReasonCredentialRejected) {
		t.Fatalf("401 = %v", err)
	}
	if a := fx.fetch.Check(bg, ""); !a.Usable {
		t.Errorf("the rotated key is withheld: %+v", a)
	}
	if got, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); err != nil || got.Body.Text != "ok" {
		t.Fatalf("with the rotated key: %+v, %v", got, err)
	}
	if _, err := fx.store.Set(bg, apiKey, secret.NewValue(keyValue), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	if a := fx.fetch.Check(bg, ""); a.Usable || a.Reason != deepseekapi.ReasonCredentialRejected {
		t.Errorf("the rejected key, stored again, = %+v", a)
	}
}

// A late 401 for an older credential does not lift the rejection of the newer,
// current one: A is in flight, the key rotates to B, B is rejected, then A's
// rejection arrives.
func TestLateRejectionKeepsNewerRejection(t *testing.T) {
	fx := setup(t, deepseekapi.Config{}, nil, "")
	const rotated = "sk-vendor-dummy-b"
	arrived, release := make(chan struct{}), make(chan struct{})
	fx.v.answer = func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+keyValue {
			close(arrived)
			<-release
		}
		w.WriteHeader(http.StatusUnauthorized)
	}
	errA := make(chan error, 1)
	go func() {
		_, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/a"})
		errA <- err
	}()
	<-arrived
	if _, err := fx.store.Set(bg, apiKey, secret.NewValue(rotated), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/b"}); !herr.Has(err, deepseekapi.ReasonCredentialRejected) {
		t.Fatalf("B = %v", err)
	}
	close(release)
	if err := <-errA; !herr.Has(err, deepseekapi.ReasonCredentialRejected) {
		t.Fatalf("A = %v", err)
	}
	if a := fx.fetch.Check(bg, ""); a.Usable || a.Reason != deepseekapi.ReasonCredentialRejected {
		t.Errorf("the rejected current key B is usable after A's late 401: %+v", a)
	}
	if fx.v.hits() != 2 {
		t.Errorf("%d requests", fx.v.hits())
	}
}

// Billing never falls back: a route on the withdrawn account kind (DH-ADR-41)
// is refused by name and not given the API key.
func TestBillingChoosesOneKind(t *testing.T) {
	onAccount := func(string) (account.Kind, bool) { return account.WithdrawnAccount, true }
	fx := setup(t, deepseekapi.Config{FetchBilling: deepseekapi.BillingAPIKey}, onAccount, "")
	if a := fx.search.Check(bg, "r"); a.Usable || a.Reason != account.ReasonKindWithdrawn {
		t.Errorf("account route = %+v", a)
	}
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q"}); !herr.Has(err, account.ReasonKindWithdrawn) {
		t.Errorf("search = %v", err)
	}
	if a := fx.fetch.Check(bg, "r"); a.Usable || a.Reason != account.ReasonKindWithdrawn {
		t.Errorf("account route with api-key billing = %+v", a)
	}
	if fx.v.hits() != 0 {
		t.Error("a refused kind still sent a request")
	}
}

// A billing value outside auto and api-key fails construction rather than
// charging the default credential; the withdrawn account billing is refused by
// name (DH-ADR-41).
func TestInvalidBillingRefused(t *testing.T) {
	o := deepseekapi.Options{
		Auth: account.NewAuthorizer(account.Config{APIKey: apiKey}, secret.NewStore(), nil),
		Clients: func(context.Context, string, func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			return nil, nil, nil
		},
	}
	for name, cfg := range map[string]deepseekapi.Config{
		"searchBilling": {SearchBilling: "acount"},
		"fetchBilling":  {FetchBilling: "API-KEY"},
	} {
		if s, f, err := deepseekapi.New(cfg, o); err == nil || s != nil || f != nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, cfg := range map[string]deepseekapi.Config{
		"searchBilling": {SearchBilling: "account"},
		"fetchBilling":  {FetchBilling: "account"},
	} {
		if _, _, err := deepseekapi.New(cfg, o); !herr.Has(err, account.ReasonKindWithdrawn) || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), `"account"`) {
			t.Errorf("%s account: %v", name, err)
		}
	}
	for _, b := range []deepseekapi.Billing{"", deepseekapi.BillingAuto, deepseekapi.BillingAPIKey} {
		if _, _, err := deepseekapi.New(deepseekapi.Config{SearchBilling: b, FetchBilling: b}, o); err != nil {
			t.Errorf("%q: %v", b, err)
		}
	}
}

// A redirect is not followed with the credential; a bad body is a provider error.
func TestRedirectRefusedAndInvalidBody(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the redirect target was reached")
	}))
	defer other.Close()
	fx := setup(t, deepseekapi.Config{}, nil, "")
	fx.v.answer = func(_ int, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	}
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q"}); !herr.Has(err, account.ReasonRedirectRefused) {
		t.Errorf("redirect = %v", err)
	}
	fx.v.answer = func(_ int, w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"results":[{"url":""}]}`)
	}
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q"}); herr.Kind(err) != web.ReasonProviderError {
		t.Errorf("invalid body = %v", err)
	}
	fx.v.answer = func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":"upstream down"}`)
	}
	if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); herr.Kind(err) != web.ReasonProviderError || !strings.Contains(err.Error(), "upstream down") {
		t.Errorf("502 = %v", err)
	}
}

// Behind the seam, the providers are selected like any other.
func TestRegistersBehindTheSeam(t *testing.T) {
	fx := setup(t, deepseekapi.Config{}, nil, "")
	r := web.New(web.Config{})
	if _, err := r.RegisterSearch(fx.search); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RegisterFetch(fx.fetch); err != nil {
		t.Fatal(err)
	}
	if a := r.Check(bg, web.KindSearch, ""); !a.Usable || a.Provider != deepseekapi.SearchID {
		t.Errorf("search check %+v", a)
	}
	if res, err := r.Search(bg, web.SearchRequest{Query: "q", Region: "de"}); err != nil || res.Controls[web.ControlRegion] != web.ControlApplied {
		t.Errorf("seam search %+v, %v", res, err)
	}
	if _, err := r.Search(bg, web.SearchRequest{Query: "q"}); err != nil {
		t.Fatal(err)
	}
	fx.v.mu.Lock()
	defer fx.v.mu.Unlock()
	if got := fx.v.bodies[0]["localization"]; got != "de" {
		t.Errorf("localization sent = %v", got)
	}
	if _, ok := fx.v.bodies[1]["localization"]; ok {
		t.Error("localization sent without a region")
	}
}

// Refusals before any request, a cancelled wait on the real clock, and the
// vendor's error-text forms.
func TestRefusalsAndErrorTexts(t *testing.T) {
	if _, _, err := deepseekapi.New(deepseekapi.Config{}, deepseekapi.Options{}); err == nil {
		t.Error("New without an authorizer")
	}
	fx := setup(t, deepseekapi.Config{}, nil, "")
	if err := fx.store.Unset(bg, apiKey); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q"}); !herr.Has(err, secret.ReasonNotConfigured) {
		t.Errorf("no key = %v", err)
	}
	fx = setup(t, deepseekapi.Config{}, nil, "")
	if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "file:///etc/passwd"}); err == nil || fx.v.hits() != 0 {
		t.Errorf("a non-web URL = %v", err)
	}
	for body, want := range map[string]string{`{"error":{"message":"m1"}}`: ": m1", `{"message":"m2"}`: ": m2", `not json`: "HTTP 500 from"} {
		fx.v.answer = func(_ int, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, body)
		}
		if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); err == nil || !strings.HasSuffix(err.Error(), strings.TrimPrefix(want, "HTTP 500 from")) || !strings.Contains(err.Error(), "HTTP 500") {
			t.Errorf("%s = %v", body, err)
		}
	}
	fx.v.answer = func(_ int, w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) }
	if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); herr.Kind(err) != web.ReasonProviderError {
		t.Errorf("no content = %v", err)
	}

	_, real, err := deepseekapi.New(deepseekapi.Config{RequestsPerSecond: 1}, deepseekapi.Options{
		Auth: account.NewAuthorizer(account.Config{APIKey: apiKey, InferenceOrigin: fx.v.srv.URL}, fx.store, nil),
		Clients: func(context.Context, string, func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			return fx.v.srv.Client(), func() {}, nil
		},
		InferenceOrigin: fx.v.srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	fx.v.answer = nil
	if _, err := real.Fetch(bg, web.FetchRequest{URL: "https://p.example/"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	if _, err := real.Fetch(ctx, web.FetchRequest{URL: "https://p.example/"}); err == nil {
		t.Error("the limiter's wait outlived its context")
	}
}

// DH-D-CONNECT-8: a request on a conversation route that names its credential
// takes the credential and the endpoint from that one route; the configured
// ones (here another origin) serve only a route naming none, and a route on the
// account is refused, never given a key.
func TestRequestsTakeTheirRoutesCredential(t *testing.T) {
	routeKey := secret.MustParse("secret://deepseek/route-key")
	fx := setupWith(t, deepseekapi.Config{}, nil, "", func(o *deepseekapi.Options, v *vendor, st *secret.Store) {
		if _, err := st.Set(bg, routeKey, secret.NewValue("sk-route-5678"), secret.AnyRevision); err != nil {
			t.Fatal(err)
		}
		o.Auth = account.NewAuthorizer(account.Config{APIKey: apiKey, InferenceOrigin: "https://elsewhere.test"}, st, nil)
		o.InferenceOrigin, o.Store = "https://elsewhere.test", st
		loopback := o.Clients
		o.Clients = func(ctx context.Context, origin string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			if origin != v.srv.URL {
				return nil, nil, errors.New("client refused for " + origin)
			}
			return loopback(ctx, origin, redirect)
		}
		o.Routes = func(_ context.Context, route string) (deepseekapi.RouteCredential, bool) {
			switch route {
			case "r/key":
				return deepseekapi.RouteCredential{Kind: account.KindAPIKey, Ref: routeKey, Origin: v.srv.URL}, true
			case "r/account":
				return deepseekapi.RouteCredential{Kind: account.WithdrawnAccount, Ref: grant, Origin: v.srv.URL}, true
			}
			return deepseekapi.RouteCredential{}, false
		}
	})
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q", Route: "r/key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.fetch.Fetch(bg, web.FetchRequest{URL: "https://page.example/", Route: "r/key"}); err != nil {
		t.Fatal(err)
	}
	if fx.v.hits() != 2 || fx.v.auths[0] != "Bearer sk-route-5678" || fx.v.auths[1] != "Bearer sk-route-5678" {
		t.Fatalf("hits %d, authorizations %q", fx.v.hits(), fx.v.auths)
	}
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q", Route: "r/account"}); !herr.Has(err, account.ReasonKindWithdrawn) {
		t.Fatalf("account route: %v", err)
	}
	if a := fx.search.Check(bg, "r/account"); a.Usable {
		t.Fatal("a route on the withdrawn account kind was usable")
	}
	if _, err := fx.search.Search(bg, web.SearchRequest{Query: "q", Route: "r/none"}); err == nil || !strings.Contains(err.Error(), "elsewhere.test") {
		t.Fatalf("a route naming no credential did not use the configured origin: %v", err)
	}
	if fx.v.hits() != 2 {
		t.Fatalf("%d requests reached the vendor", fx.v.hits())
	}
}

// DH-D-CONNECT-8, under replay: a call carrying the credential its step logged
// bills that credential at its origin after the route's registration names
// another or is removed, and is refused, never moved to the configured key,
// once that credential is gone or cannot be named; a call carrying none
// follows the current registration.
func TestLoggedCredentialOutlivesItsRegistration(t *testing.T) {
	routeKey := secret.MustParse("secret://deepseek/route-key")
	nextKey := secret.MustParse("secret://deepseek/next-key")
	var reg map[string]deepseekapi.RouteCredential
	var store *secret.Store
	fx := setupWith(t, deepseekapi.Config{}, nil, "", func(o *deepseekapi.Options, v *vendor, st *secret.Store) {
		for ref, val := range map[secret.Ref]string{routeKey: "sk-route-5678", nextKey: "sk-next-9012"} {
			if _, err := st.Set(bg, ref, secret.NewValue(val), secret.AnyRevision); err != nil {
				t.Fatal(err)
			}
		}
		store = st
		o.Auth = account.NewAuthorizer(account.Config{APIKey: apiKey, InferenceOrigin: "https://elsewhere.test"}, st, nil)
		o.InferenceOrigin, o.Store = "https://elsewhere.test", st
		loopback := o.Clients
		o.Clients = func(ctx context.Context, origin string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			if origin != v.srv.URL {
				return nil, nil, errors.New("client refused for " + origin)
			}
			return loopback(ctx, origin, redirect)
		}
		reg = map[string]deepseekapi.RouteCredential{"r/x": {Kind: account.KindAPIKey, Ref: routeKey, Origin: v.srv.URL}}
		o.Routes = func(_ context.Context, route string) (deepseekapi.RouteCredential, bool) {
			rc, ok := reg[route]
			return rc, ok
		}
	})
	logged := web.WithCredential(bg, web.Credential{Kind: "api-key", Ref: routeKey.String(), Origin: fx.v.srv.URL})
	search := func(ctx context.Context) error {
		_, err := fx.search.Search(ctx, web.SearchRequest{Query: "q", Route: "r/x"})
		return err
	}

	reg["r/x"] = deepseekapi.RouteCredential{Kind: account.KindAPIKey, Ref: nextKey, Origin: "https://elsewhere.test"}
	if err := search(bg); err == nil || !strings.Contains(err.Error(), "elsewhere.test") {
		t.Fatalf("a call with no logged credential did not follow the replaced registration: %v", err)
	}
	if a := fx.search.Check(logged, "r/x"); !a.Usable {
		t.Fatalf("the logged credential was not usable after replacement: %+v", a)
	}
	if err := search(logged); err != nil {
		t.Fatalf("replaced registration: %v", err)
	}
	delete(reg, "r/x")
	if _, err := fx.fetch.Fetch(logged, web.FetchRequest{URL: "https://page.example/", Route: "r/x"}); err != nil {
		t.Fatalf("removed registration: %v", err)
	}
	if fx.v.hits() != 2 || fx.v.auths[0] != "Bearer sk-route-5678" || fx.v.auths[1] != "Bearer sk-route-5678" {
		t.Fatalf("hits %d, authorizations %q", fx.v.hits(), fx.v.auths)
	}

	if err := store.Unset(bg, routeKey); err != nil {
		t.Fatal(err)
	}
	if err := search(logged); err == nil {
		t.Fatal("a call whose logged credential is gone was sent")
	}
	if a := fx.search.Check(logged, "r/x"); a.Usable {
		t.Fatal("a gone logged credential was usable")
	}
	acct := web.WithCredential(bg, web.Credential{Kind: "account", Ref: grant.String(), Origin: fx.v.srv.URL})
	if err := search(acct); !herr.Has(err, account.ReasonKindWithdrawn) {
		t.Fatalf("logged account credential: %v", err)
	}
	for _, bad := range []web.Credential{
		{Kind: "api-key", Ref: "sk-not-a-reference", Origin: fx.v.srv.URL},
		{Kind: "api-key", Ref: routeKey.String()},
		{Kind: "oauth", Ref: routeKey.String(), Origin: fx.v.srv.URL},
	} {
		if err := search(web.WithCredential(bg, bad)); !herr.Has(err, deepseekapi.ReasonCredentialUnavailable) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if fx.v.hits() != 2 {
		t.Fatalf("%d requests reached the vendor", fx.v.hits())
	}
}
