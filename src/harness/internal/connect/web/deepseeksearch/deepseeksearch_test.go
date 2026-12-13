package deepseeksearch_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseeksearch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/vendorsearch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const keyValue = "sk-search-dummy-42"

var bg = context.Background()

// stepLog is a session log that stamps each record with the shared clock.
type stepLog struct {
	tick func() int64
	fail error
	mu   sync.Mutex
	recs []logged
}

type logged struct {
	tick  int64
	draft event.Draft
}

func (l *stepLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	if l.fail != nil {
		return event.Receipt{}, l.fail
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, logged{tick: l.tick(), draft: d})
	return event.Receipt{}, nil
}

func (l *stepLog) records() []logged {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]logged(nil), l.recs...)
}

type fixture struct {
	fake    *vendorsearch.Server
	search  *deepseeksearch.Search
	log     *stepLog
	ctx     context.Context
	clock   atomic.Int64
	status  []string
	statMu  sync.Mutex
	nStatus func() int
}

// setup starts the fake in mode and builds the provider over a store holding
// the key when stored is set.
func setup(t *testing.T, mode vendorsearch.Mode, stored bool) *fixture {
	t.Helper()
	f := &fixture{}
	tick := func() int64 { return f.clock.Add(1) }
	f.fake = vendorsearch.New(t, vendorsearch.Options{Mode: mode, Key: keyValue, Tick: tick})
	dir := filepath.Join(t.TempDir(), "secrets")
	st := secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	if stored {
		if _, err := st.Set(bg, deepseekapi.DefaultCredential, secret.NewValue(keyValue), secret.AnyRevision); err != nil {
			t.Fatal(err)
		}
	}
	auth := account.NewAuthorizer(account.Config{APIKey: deepseekapi.DefaultCredential, InferenceOrigin: f.fake.URL()}, st, nil)
	clients := func(_ context.Context, _ string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
		return &http.Client{CheckRedirect: redirect}, func() {}, nil
	}
	s, err := deepseeksearch.New(deepseeksearch.Config{}, deepseeksearch.Options{
		Auth: auth, Clients: clients, InferenceOrigin: f.fake.URL(), Mask: st.MaskString,
		Status: func(w string) { f.statMu.Lock(); f.status = append(f.status, w); f.statMu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.search = s
	f.log = &stepLog{tick: tick}
	f.ctx = web.WithLog(bg, f.log)
	f.nStatus = func() int { f.statMu.Lock(); defer f.statMu.Unlock(); return len(f.status) }
	return f
}

// TestSearchRequestIsLoggedBeforeItIsSent: the search/request record is
// appended before the fake receives the request, and names no secret.
func TestSearchRequestIsLoggedBeforeItIsSent(t *testing.T) {
	f := setup(t, vendorsearch.Sourced, true)
	if _, err := f.search.Search(f.ctx, web.SearchRequest{Query: "go release notes"}); err != nil {
		t.Fatal(err)
	}
	recs, reqs := f.log.records(), f.fake.Requests()
	if len(recs) != 1 || len(reqs) != 1 {
		t.Fatalf("logged %d, sent %d; want 1 and 1", len(recs), len(reqs))
	}
	if recs[0].tick >= reqs[0].Tick {
		t.Errorf("search/request logged at %d, request received at %d: not logged before send", recs[0].tick, reqs[0].Tick)
	}
	d := recs[0].draft
	if d.Type() != "search/request" {
		t.Errorf("logged %q, want search/request", d.Type())
	}
	for _, want := range []string{`"provider":"deepseek-official"`, `"query":"go release notes"`, `"credential":"api-key"`, `"max_uses":5`, vendorsearch.Path} {
		if !strings.Contains(d.Raw(), want) {
			t.Errorf("search/request %s lacks %s", d.Raw(), want)
		}
	}
	if strings.Contains(d.Raw(), keyValue) {
		t.Errorf("search/request carries the API key: %s", d.Raw())
	}
	if r := reqs[0]; r.Authorization != "Bearer "+keyValue || r.Version == "" || r.MaxUses != deepseeksearch.DefaultMaxUses || r.Query != "go release notes" {
		t.Errorf("request = %+v", r)
	}
}

// TestSourcesComeFromStructuredResults: a sourced answer's sources are the
// web_search results, with snippets from their citations, and no answer text.
func TestSourcesComeFromStructuredResults(t *testing.T) {
	f := setup(t, vendorsearch.Sourced, true)
	res, err := f.search.Search(f.ctx, web.SearchRequest{Query: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != deepseeksearch.ID || res.Unsourced || res.Answer != "" || res.Warning != "" {
		t.Fatalf("result = %+v", res)
	}
	if len(res.Sources) != len(vendorsearch.DefaultSources) {
		t.Fatalf("sources = %+v", res.Sources)
	}
	for i, want := range vendorsearch.DefaultSources {
		if got := res.Sources[i]; got.URL != want.URL || got.Title != want.Title || got.Snippet != want.Snippet {
			t.Errorf("source %d = %+v, want %+v", i, got, want)
		}
	}
	res, err = f.search.Search(f.ctx, web.SearchRequest{Query: "q", MaxResults: 1})
	if err != nil || len(res.Sources) != 1 || res.Sources[0].URL != vendorsearch.DefaultSources[0].URL {
		t.Errorf("maxResults 1: %+v, %v", res.Sources, err)
	}
}

// TestUnsourcedAnswersAreLabelledAndWarned: each answer without sources is kept
// and flagged unsourced; the third in a row carries the warning, raised on the
// status once; a sourced answer ends the run.
func TestUnsourcedAnswersAreLabelledAndWarned(t *testing.T) {
	f := setup(t, vendorsearch.Unsourced, true)
	for i := 1; i <= 4; i++ {
		res, err := f.search.Search(f.ctx, web.SearchRequest{Query: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Unsourced || len(res.Sources) != 0 || !strings.Contains(res.Answer, "The answer.") {
			t.Fatalf("answer %d = %+v, want an unsourced answer with its text", i, res)
		}
		if got, want := res.Warning != "", i >= deepseeksearch.UnsourcedRun; got != want {
			t.Errorf("answer %d warning = %q, want warned %v", i, res.Warning, want)
		}
	}
	if n := f.nStatus(); n != 1 {
		t.Errorf("status warned %d times, want once", n)
	}
	if a := f.search.Check(bg, ""); !a.Usable || a.Warning != deepseeksearch.UnsourcedWarning {
		t.Errorf("check = %+v, want the warning", a)
	}
	f.fake.SetMode(vendorsearch.Sourced)
	if res, err := f.search.Search(f.ctx, web.SearchRequest{Query: "q"}); err != nil || res.Unsourced || res.Warning != "" {
		t.Fatalf("sourced answer = %+v, %v", res, err)
	}
	if a := f.search.Check(bg, ""); a.Warning != "" {
		t.Errorf("check still warns after a sourced answer: %+v", a)
	}
}

// TestServerErrorIsAProviderError: a 5xx answer is web/provider-error.
func TestServerErrorIsAProviderError(t *testing.T) {
	f := setup(t, vendorsearch.ServerError, true)
	_, err := f.search.Search(f.ctx, web.SearchRequest{Query: "q"})
	if !herr.Has(err, web.ReasonProviderError) {
		t.Fatalf("err = %v, want %s", err, web.ReasonProviderError)
	}
	if strings.Contains(err.Error(), keyValue) {
		t.Errorf("error carries the key: %v", err)
	}
}

// TestUnloggedRequestIsNotSent: without a session log, or when the log refuses
// the record, nothing is sent.
func TestUnloggedRequestIsNotSent(t *testing.T) {
	f := setup(t, vendorsearch.Sourced, true)
	if _, err := f.search.Search(bg, web.SearchRequest{Query: "q"}); !herr.Has(err, deepseeksearch.ReasonNotLogged) {
		t.Errorf("no log: err = %v, want %s", err, deepseeksearch.ReasonNotLogged)
	}
	f.log.fail = errors.New("log closed")
	if _, err := f.search.Search(f.ctx, web.SearchRequest{Query: "q"}); !herr.Has(err, deepseeksearch.ReasonNotLogged) {
		t.Errorf("refusing log: err = %v, want %s", err, deepseeksearch.ReasonNotLogged)
	}
	if n := len(f.fake.Requests()); n != 0 {
		t.Errorf("fake received %d requests that were not logged", n)
	}
}

// TestUnusableWithoutAKey: with no key stored the provider is unusable and
// sends nothing (D-M5-3).
func TestUnusableWithoutAKey(t *testing.T) {
	f := setup(t, vendorsearch.Sourced, false)
	if a := f.search.Check(bg, ""); a.Usable || a.Reason == "" {
		t.Errorf("check = %+v, want unusable with a reason", a)
	}
	if _, err := f.search.Search(f.ctx, web.SearchRequest{Query: "q"}); err == nil {
		t.Error("search succeeded without a key")
	}
	if n := len(f.fake.Requests()) + len(f.log.records()); n != 0 {
		t.Errorf("%d requests or records without a key", n)
	}
}

// TestComponentServesThroughEgress: web.vendor.search registers deepseek-official
// in web.service, sends under the model-request permit and goes away on dispose.
func TestComponentServesThroughEgress(t *testing.T) {
	fake := vendorsearch.New(t, vendorsearch.Options{Key: keyValue})
	rec := egresstest.New(t, fake.URL())
	dir := filepath.Join(t.TempDir(), "secrets")
	st := secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	if _, err := st.Set(bg, deepseekapi.DefaultCredential, secret.NewValue(keyValue), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	if _, err := egress.Key.Provide(root, rec.Service()); err != nil {
		t.Fatal(err)
	}
	gate := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: {Enabled: true, Endpoint: fake.URL()}}}
	if _, err := sharing.Key.Provide(root, sharing.New(gate, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := secret.Key.Provide(root, st); err != nil {
		t.Fatal(err)
	}
	use := func(c *cordis.Component, cfg any) *cordis.Fiber {
		f, err := root.Use(c, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
			t.Fatalf("%s: %v", c.Name(), err)
		}
		return f
	}
	use(web.Item().Component, web.Config{})
	fiber := use(deepseeksearch.Item().Component, deepseeksearch.Config{InferenceOrigin: fake.URL()})
	var svc web.Service
	g, err := root.Inject([]string{web.Key.Name()}, func(x *cordis.Context) (err error) {
		svc, err = web.Key.Get(x)
		return err
	})
	if err != nil || g.Wait() != nil {
		t.Fatalf("inject: %v", err)
	}
	ctx := web.WithLog(bg, &stepLog{tick: func() int64 { return 0 }})
	res, err := svc.Search(ctx, web.SearchRequest{Query: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != deepseeksearch.ID || len(res.Sources) == 0 {
		t.Fatalf("search = %+v", res)
	}
	if n := len(rec.Requests()); n != 1 {
		t.Errorf("egress recorded %d requests, want 1", n)
	}
	fiber.Dispose()
	if _, err := svc.Search(ctx, web.SearchRequest{Query: "q"}); err == nil {
		t.Error("search succeeded after web.vendor.search was disposed")
	}
	for _, cfg := range []deepseeksearch.Config{{Credential: keyValue}, {BaseURL: "relative/path"}} {
		f, err := root.Use(deepseeksearch.Item().Component, cfg)
		if err == nil {
			err = f.Wait()
		}
		if err == nil || strings.Contains(err.Error(), keyValue) {
			t.Errorf("config %+v: err = %v, want a refusal that names no key", cfg, err)
		}
	}
}

// rawProvider builds the provider, with the key stored, over a loopback server
// answering with h; follow is the client's redirect policy.
func rawProvider(t *testing.T, h http.HandlerFunc, follow func(*http.Request, []*http.Request) error) *deepseeksearch.Search {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	st := storeWithKey(t)
	auth := account.NewAuthorizer(account.Config{APIKey: deepseekapi.DefaultCredential, InferenceOrigin: srv.URL}, st, nil)
	clients := func(_ context.Context, _ string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
		if follow != nil {
			redirect = follow
		}
		return &http.Client{CheckRedirect: redirect}, func() {}, nil
	}
	s, err := deepseeksearch.New(deepseeksearch.Config{}, deepseeksearch.Options{Auth: auth, Clients: clients, InferenceOrigin: srv.URL, Mask: st.MaskString})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestVendorFailuresAreTyped: each failing answer is a typed error that names
// no key, and a redirect is never followed.
func TestVendorFailuresAreTyped(t *testing.T) {
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if status >= 300 && status < 400 {
				w.Header().Set("Location", "/elsewhere")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	noFollow := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cases := []struct {
		name   string
		h      http.HandlerFunc
		follow func(*http.Request, []*http.Request) error
		reason herr.Reason
		detail string
	}{
		{"401", reply(http.StatusUnauthorized, `{}`), nil, deepseekapi.ReasonCredentialRejected, "HTTP 401"},
		{"429", reply(http.StatusTooManyRequests, `{}`), nil, deepseekapi.ReasonRateLimited, "HTTP 429"},
		{"redirect refused by the client", reply(http.StatusFound, ``), nil, account.ReasonRedirectRefused, ""},
		{"redirect answered to a non-following client", reply(http.StatusFound, ``), noFollow, account.ReasonRedirectRefused, "HTTP 302"},
		{"connection dropped", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, nil, web.ReasonProviderError, deepseeksearch.ID},
		{"invalid body", reply(http.StatusOK, `not json`), nil, web.ReasonProviderError, "invalid response body"},
		{"no content", reply(http.StatusOK, `{}`), nil, web.ReasonProviderError, "invalid response body"},
		{"search tool failed", reply(http.StatusOK, `{"content":[{"type":"web_search_tool_result","content":{"type":"web_search_tool_result_error","error_code":"max_uses_exceeded"}}]}`), nil, web.ReasonProviderError, "max_uses_exceeded"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := rawProvider(t, c.h, c.follow)
			_, err := s.Search(web.WithLog(bg, &stepLog{tick: func() int64 { return 0 }}), web.SearchRequest{Query: "q"})
			if !herr.Has(err, c.reason) || !strings.Contains(err.Error(), c.detail) {
				t.Fatalf("err = %v, want %s naming %q", err, c.reason, c.detail)
			}
			if strings.Contains(err.Error(), keyValue) {
				t.Errorf("error carries the key: %v", err)
			}
		})
	}
}

// TestEmptyAnswerIsNeitherSourcedNorUnsourced: an answer with no text and no
// source is an empty result, not an unsourced one, and does not extend a run.
func TestEmptyAnswerIsNeitherSourcedNorUnsourced(t *testing.T) {
	s := rawProvider(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"content":[]}`)) }, nil)
	res, err := s.Search(web.WithLog(bg, &stepLog{tick: func() int64 { return 0 }}), web.SearchRequest{Query: "q"})
	if err != nil || res.Unsourced || len(res.Sources) != 0 || res.Answer != "" || res.Warning != "" {
		t.Fatalf("result = %+v, %v", res, err)
	}
}

// TestClientSourceFailureSendsNothing: when no client can be had for the
// vendor's origin the search fails with that error after logging.
func TestClientSourceFailureSendsNothing(t *testing.T) {
	f := setup(t, vendorsearch.Sourced, true)
	refused := errors.New("egress refused the origin")
	auth := account.NewAuthorizer(account.Config{APIKey: deepseekapi.DefaultCredential, InferenceOrigin: f.fake.URL()}, storeWithKey(t), nil)
	s, err := deepseeksearch.New(deepseeksearch.Config{}, deepseeksearch.Options{
		Auth: auth, InferenceOrigin: f.fake.URL(),
		Clients: func(context.Context, string, func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			return nil, nil, refused
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Search(f.ctx, web.SearchRequest{Query: "q"}); !errors.Is(err, refused) {
		t.Fatalf("err = %v, want %v", err, refused)
	}
	if n := len(f.fake.Requests()); n != 0 {
		t.Errorf("fake received %d requests", n)
	}
}

func storeWithKey(t *testing.T) *secret.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "secrets")
	st := secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	if _, err := st.Set(bg, deepseekapi.DefaultCredential, secret.NewValue(keyValue), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestNewAndRequestRefuseIncompleteInput: New needs an authorizer, a client
// source and an absolute base URL; search/request needs its four names.
func TestNewAndRequestRefuseIncompleteInput(t *testing.T) {
	auth := account.NewAuthorizer(account.Config{APIKey: deepseekapi.DefaultCredential, InferenceOrigin: "https://vendor.invalid"}, storeWithKey(t), nil)
	clients := func(context.Context, string, func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
		return http.DefaultClient, func() {}, nil
	}
	for name, c := range map[string]struct {
		cfg deepseeksearch.Config
		o   deepseeksearch.Options
	}{
		"no authorizer":     {deepseeksearch.Config{}, deepseeksearch.Options{Clients: clients, InferenceOrigin: "https://vendor.invalid"}},
		"no client source":  {deepseeksearch.Config{}, deepseeksearch.Options{Auth: auth, InferenceOrigin: "https://vendor.invalid"}},
		"relative base URL": {deepseeksearch.Config{BaseURL: "vendor/v1"}, deepseeksearch.Options{Auth: auth, Clients: clients}},
	} {
		if _, err := deepseeksearch.New(c.cfg, c.o); err == nil {
			t.Errorf("%s: New succeeded", name)
		}
	}
	if _, err := deepseeksearch.RequestType.Draft(deepseeksearch.Request{Provider: deepseeksearch.ID, Query: "q"}); err == nil {
		t.Error("a search/request without endpoint, model and credential kind was accepted")
	}
}
