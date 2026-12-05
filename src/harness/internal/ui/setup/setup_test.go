package setup_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/setup"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// fakeKey is the key every test pastes; no answer or log line may carry it.
const fakeKey = "sk-setup-FAKE-never-leaks-1234"

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

// serve is an httptest server of rs answering as who.
func serve(t *testing.T, who peer, rs ...web.Route) *httptest.Server {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return who, true }})
	rf, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, rs...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rf.Dispose)
	if err := rf.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv
}

type answer struct {
	status   int
	body     string
	redirect string
}

// send sends what htmx sends for a form (or a navigation when htmx is false).
func send(t *testing.T, srv *httptest.Server, who peer, method, target string, fields url.Values, htmx bool) answer {
	t.Helper()
	var body io.Reader
	if fields != nil {
		fields.Set(web.TokenField, who.FormToken())
		body = strings.NewReader(fields.Encode())
	}
	req, err := http.NewRequest(method, srv.URL+target, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set(web.HeaderToken, who.FormToken())
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	c := *srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	to := resp.Header.Get("HX-Redirect")
	if to == "" {
		to = resp.Header.Get("Location")
	}
	return answer{resp.StatusCode, string(b), to}
}

// world is a fake tree: the openai-chat route is served once a save stored
// its key; the store is a map.
type world struct {
	mu      sync.Mutex
	keys    map[string]string
	served  bool
	consent atomic.Bool
	saves   atomic.Int32
	fail    error
	unread  error
	logs    []string
}

func (w *world) deps() setup.Deps {
	return setup.Deps{
		Routes: func(context.Context) ([]setup.Route, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.unread != nil {
				return nil, w.unread
			}
			rs := []setup.Route{{ID: "deepseek-official", Models: []string{"deepseek-chat"}, Key: "secret://deepseek/api-key"}}
			if w.served {
				rs = append(rs, setup.Route{ID: "openai-chat-1", Models: []string{"gpt-x"}, Key: "secret://openai-chat-1/api-key"})
			}
			return rs, nil
		},
		Configured: func(_ context.Context, ref string) bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.keys[ref] != ""
		},
		Consent:   w.consent.Load,
		Protocols: form.ProviderNames,
		Save: func(_ context.Context, c setup.Credential) error {
			w.saves.Add(1)
			if w.fail != nil {
				return w.fail
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			w.keys["secret://openai-chat-1/api-key"] = c.Key
			go func() { // the tree reloads after the write
				time.Sleep(20 * time.Millisecond)
				w.mu.Lock()
				w.served = true
				w.mu.Unlock()
			}()
			return nil
		},
		Settle: 2 * time.Second,
		Log: func(f string, a ...any) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.logs = append(w.logs, fmt.Sprintf(f, a...))
		},
	}
}

func newWorld() *world { return &world{keys: map[string]string{}} }

var owner = peer{access.OwnerPrincipal()}

type keyedConfig struct {
	Route   string   `json:"route,omitempty"`
	BaseURL string   `json:"baseURL,omitempty"`
	Key     string   `json:"key,omitempty"`
	Models  []string `json:"models"`
}

// realStores are a settings service over keyed probe items and a file secret
// store in a temp home.
func realStores(t *testing.T) (*form.Service, *secret.Store) {
	t.Helper()
	var items []catalog.Item
	for _, name := range form.ProviderNames {
		items = append(items, catalog.Item{Name: name, Config: reflect.TypeFor[keyedConfig](),
			Component: cordis.Define(name, func(*cordis.Context, keyedConfig) error { return nil })})
	}
	cat, err := catalog.Build(items)
	if err != nil {
		t.Fatal(err)
	}
	h := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: h, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	l := home.New(filepath.Join(t.TempDir(), "home"))
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	return form.New(cs, cat), secret.NewStore(file.New(l.Secrets(), file.Options{}))
}

// SaveProvider stores the key under the new provider's reference and adds the
// provider; a provider the settings refuse leaves no key behind.
func TestSaveProviderStoresOrRollsBack(t *testing.T) {
	ctx := context.Background()
	svc, store := realStores(t)
	if err := setup.SaveProvider(ctx, svc, store, setup.Credential{Provider: "llm.openai-chat", Key: fakeKey,
		BaseURL: "ftp://bad.example", Model: "gpt-x"}); err == nil || strings.Contains(err.Error(), fakeKey) {
		t.Fatalf("a refused provider = %v", err)
	}
	ref := secret.MustParse(form.KeyRef("openai-chat-1"))
	if info, err := store.Describe(ctx, ref); err != nil || info.Configured {
		t.Fatalf("a refused save left its key: %+v %v", info, err)
	}
	if len(svc.Providers()) != 0 {
		t.Fatalf("a refused save added %v", svc.Providers())
	}

	if err := setup.SaveProvider(ctx, svc, store, setup.Credential{Provider: "llm.openai-chat", Key: fakeKey,
		BaseURL: "http://127.0.0.1:9/v1", Model: "gpt-x"}); err != nil {
		t.Fatal(err)
	}
	ps := svc.Providers()
	if len(ps) != 1 || ps[0].ID != "openai-chat-1" || ps[0].Route != "openai-chat-1" || ps[0].KeyUsed() != ref.String() {
		t.Fatalf("providers = %+v", ps)
	}
	v, _, err := store.Resolve(ctx, ref)
	if err != nil || v.Reveal() != fakeKey {
		t.Fatalf("the stored key does not resolve: %v", err)
	}
	if err := setup.SaveProvider(ctx, svc, store, setup.Credential{Provider: "llm.openai-chat", Key: fakeKey + "2", Model: "gpt-y"}); err != nil {
		t.Fatal(err)
	}
	if ps := svc.Providers(); len(ps) != 2 || ps[1].ID != "openai-chat-2" {
		t.Fatalf("a second save takes the next id: %+v", ps)
	}
}

// DH-T-WEBAPP-5: a model is usable only when its route is served and the key
// its route names resolves; a route naming no key (a client route) counts.
func TestUsable(t *testing.T) {
	routes := []setup.Route{
		{ID: "keyed", Models: []string{"m1", "m2"}, Key: "secret://keyed/api-key"},
		{ID: "client", Models: []string{"c1"}},
		{ID: "empty", Key: "secret://empty/api-key"},
	}
	for _, c := range []struct {
		name string
		have map[string]bool
		want []string
	}{
		{"no key resolves", nil, []string{"client/c1"}},
		{"keyed resolves", map[string]bool{"secret://keyed/api-key": true}, []string{"keyed/m1", "keyed/m2", "client/c1"}},
		{"a route without models adds none", map[string]bool{"secret://empty/api-key": true}, []string{"client/c1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := setup.Usable(routes, func(ref string) bool { return c.have[ref] })
			if !slices.Equal(got, c.want) {
				t.Fatalf("Usable = %v, want %v", got, c.want)
			}
		})
	}
	if got := setup.Usable(routes[:1], nil); got != nil {
		t.Fatalf("a nil resolver resolves nothing, got %v", got)
	}
}

// DH-T-WEBAPP-5: an empty home is not ready; a save stores the key, the route
// is served and the save answers with the session view; the state is computed
// from the world, not remembered.
func TestSaveMakesTheProductReady(t *testing.T) {
	w := newWorld()
	w.consent.Store(true)
	s := setup.New(w.deps())
	ctx := context.Background()
	if st, err := s.State(ctx); err != nil || st.Open() {
		t.Fatalf("an empty home is not open: %+v %v", st, err)
	}
	srv := serve(t, owner, s.Routes()...)
	if a := send(t, srv, owner, http.MethodGet, setup.Path, nil, false); a.status != http.StatusOK ||
		!strings.Contains(a.body, `id="setup-form"`) || !strings.Contains(a.body, `type="password"`) {
		t.Fatalf("GET /setup = %d %s", a.status, a.body)
	}
	a := send(t, srv, owner, http.MethodPost, setup.CredentialPath, url.Values{
		"provider": {"llm.openai-chat"}, "key": {fakeKey}, "model": {"gpt-x"}}, true)
	if a.redirect != "/" {
		t.Fatalf("a save answers the session view, got %d %q %s", a.status, a.redirect, a.body)
	}
	st, err := s.State(ctx)
	if err != nil || !st.Ready || !slices.Equal(st.Usable, []string{"openai-chat-1/gpt-x"}) {
		t.Fatalf("after the save State = %+v %v", st, err)
	}
	if a := send(t, srv, owner, http.MethodGet, setup.Path, nil, false); a.status != http.StatusSeeOther || a.redirect != "/" {
		t.Fatalf("a ready product's /setup goes to /, got %d %q", a.status, a.redirect)
	}
	if strings.Contains(a.body, fakeKey) || strings.Contains(strings.Join(w.logs, "\n"), fakeKey) {
		t.Fatal("the key reached an answer or a log")
	}
}

// DH-T-WEBAPP-6: each refusal is a 422 that redraws the form without the key,
// stores nothing and never echoes the key; with model requests off nothing is
// saved (DH-ADR-9).
func TestSaveRefusals(t *testing.T) {
	for _, c := range []struct {
		name    string
		consent bool
		fail    error
		fields  url.Values
		want    string
		saved   int32
	}{
		{"consent off", false, nil, url.Values{"provider": {"llm.gemini"}, "key": {fakeKey}, "model": {"g"}}, "Data sharing", 0},
		{"empty key", true, nil, url.Values{"provider": {"llm.gemini"}, "key": {"  "}, "model": {"g"}}, "API key", 0},
		{"env line", true, nil, url.Values{"provider": {"llm.gemini"}, "key": {"GEMINI_API_KEY=" + fakeKey}, "model": {"g"}}, "NAME=value", 0},
		{"no model", true, nil, url.Values{"provider": {"llm.gemini"}, "key": {fakeKey}}, "model", 0},
		{"unknown protocol", true, nil, url.Values{"provider": {"llm.nope"}, "key": {fakeKey}, "model": {"g"}}, "not a provider protocol", 0},
		{"store refusal", true, &setup.Refusal{Why: "no writable secret store is configured"}, url.Values{"provider": {"llm.gemini"}, "key": {fakeKey}, "model": {"g"}}, "no writable secret store", 1},
		{"opaque failure", true, fmt.Errorf("disk: %s", fakeKey), url.Values{"provider": {"llm.gemini"}, "key": {fakeKey}, "model": {"g"}}, "could not be stored", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld()
			w.consent.Store(c.consent)
			w.fail = c.fail
			s := setup.New(w.deps())
			srv := serve(t, owner, s.Routes()...)
			a := send(t, srv, owner, http.MethodPost, setup.CredentialPath, c.fields, true)
			if a.status != http.StatusUnprocessableEntity || !strings.Contains(a.body, c.want) {
				t.Fatalf("got %d %s, want 422 naming %q", a.status, a.body, c.want)
			}
			if !strings.Contains(a.body, `id="setup-form"`) || !strings.Contains(a.body, `hx-swap-oob="true"`) {
				t.Fatalf("the refusal does not redraw the form: %s", a.body)
			}
			if strings.Contains(a.body, fakeKey) || strings.Contains(strings.Join(w.logs, "\n"), fakeKey) {
				t.Fatal("the key reached an answer or a log")
			}
			if got := w.saves.Load(); got != c.saved {
				t.Fatalf("Save called %d times, want %d", got, c.saved)
			}
			if st, _ := s.State(context.Background()); st.Ready {
				t.Fatal("a refused save made the product ready")
			}
		})
	}
}

// "Set up later" opens the session view for this service only: a new service
// (the next host process) asks again.
func TestLaterLastsForTheProcess(t *testing.T) {
	w := newWorld()
	s := setup.New(w.deps())
	srv := serve(t, owner, s.Routes()...)
	if a := send(t, srv, owner, http.MethodPost, setup.LaterPath, url.Values{}, true); a.redirect != "/" {
		t.Fatalf("later = %d %q", a.status, a.redirect)
	}
	if st, _ := s.State(context.Background()); !st.Open() || st.Ready {
		t.Fatalf("after later State = %+v", st)
	}
	if st, _ := setup.New(w.deps()).State(context.Background()); st.Open() {
		t.Fatal("a new process remembered the deferral")
	}
	h, err := s.Notice(context.Background(), ui.Req{Lang: "en"})
	if err != nil || !strings.Contains(string(h.String()), `href="/setup"`) {
		t.Fatalf("a deferred, unready product still carries the notice: %q %v", h, err)
	}
}

// Setup is the owner's: a guest is refused every route and nothing is saved.
func TestSetupIsTheOwners(t *testing.T) {
	w := newWorld()
	w.consent.Store(true)
	s := setup.New(w.deps())
	guest := peer{access.Principal{Kind: "guest", ID: "g1"}}
	srv := serve(t, guest, s.Routes()...)
	for _, c := range []struct {
		method, path string
		fields       url.Values
	}{
		{http.MethodGet, setup.Path, nil},
		{http.MethodPost, setup.CredentialPath, url.Values{"provider": {"llm.gemini"}, "key": {fakeKey}, "model": {"g"}}},
		{http.MethodPost, setup.LaterPath, url.Values{}},
	} {
		if a := send(t, srv, guest, c.method, c.path, c.fields, true); a.status != http.StatusForbidden {
			t.Fatalf("%s %s as a guest = %d", c.method, c.path, a.status)
		}
	}
	if w.saves.Load() != 0 {
		t.Fatal("a guest's save reached the store")
	}
	if st, _ := s.State(context.Background()); st.Open() {
		t.Fatal("a guest deferred setup")
	}
}

// flakyStore is a secret store whose Set runs afterSet once it stored, and
// whose UnsetIf records whether its context was already done and fails with
// unsetErr when set.
type flakyStore struct {
	*secret.Store
	afterSet  func()
	unsetErr  error
	unsetDone []error
}

func (s *flakyStore) Set(ctx context.Context, r secret.Ref, v secret.Value, rev string) (string, error) {
	got, err := s.Store.Set(ctx, r, v, rev)
	if err == nil && s.afterSet != nil {
		s.afterSet()
	}
	return got, err
}

func (s *flakyStore) UnsetIf(ctx context.Context, r secret.Ref, rev string) error {
	s.unsetDone = append(s.unsetDone, ctx.Err())
	if s.unsetErr != nil {
		return s.unsetErr
	}
	return s.Store.UnsetIf(ctx, r, rev)
}

// A refused add removes the stored key on a context of its own, so a request
// cancelled after the key was stored still leaves none; a removal that fails
// says the key is still stored and where, without the key.
func TestSaveProviderRollbackIsTruthful(t *testing.T) {
	refused := setup.Credential{Provider: "llm.openai-chat", Key: fakeKey, BaseURL: "ftp://bad.example", Model: "gpt-x"}
	ref := secret.MustParse(form.KeyRef("openai-chat-1"))

	t.Run("request cancelled after the key was stored", func(t *testing.T) {
		svc, store := realStores(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &flakyStore{Store: store, afterSet: cancel}
		err := setup.SaveProvider(ctx, svc, fs, refused)
		var r *setup.Refusal
		if !errors.As(err, &r) || r.Left != "" || strings.Contains(r.Why, "could not be removed") {
			t.Fatalf("refusal = %v", err)
		}
		if len(fs.unsetDone) != 1 || fs.unsetDone[0] != nil {
			t.Fatalf("the removal ran on a done context: %v", fs.unsetDone)
		}
		if info, err := store.Describe(context.Background(), ref); err != nil || info.Configured {
			t.Fatalf("the cancelled save left its key: %+v %v", info, err)
		}
	})

	t.Run("removal fails", func(t *testing.T) {
		svc, store := realStores(t)
		fs := &flakyStore{Store: store, unsetErr: herr.New(secret.ReasonBusy, "locked")}
		err := setup.SaveProvider(context.Background(), svc, fs, refused)
		var r *setup.Refusal
		if !errors.As(err, &r) || !strings.Contains(r.Why, "could not be removed") || r.Left != ref.String() ||
			strings.Contains(r.Why, fakeKey) {
			t.Fatalf("refusal = %v; want the key named as still stored, by reference only", err)
		}
		if info, err := store.Describe(context.Background(), ref); err != nil || !info.Configured {
			t.Fatalf("the refusal says the key is stored, the store says %+v %v", info, err)
		}
	})
}

// A refused save whose key could not be removed again says so, in the answer
// and in the log, naming the key's reference and never the key: neither claims
// the key was not stored.
func TestSaveThatLeftItsKeySaysSo(t *testing.T) {
	w := newWorld()
	w.consent.Store(true)
	ref := "secret://gemini-1/api-key"
	w.fail = &setup.Refusal{Why: "the settings refused the provider; its key could not be removed again: the secret store is busy", Left: ref}
	s := setup.New(w.deps())
	srv := serve(t, owner, s.Routes()...)
	a := send(t, srv, owner, http.MethodPost, setup.CredentialPath, url.Values{"provider": {"llm.gemini"}, "key": {fakeKey}, "model": {"g"}}, true)
	logs := strings.Join(w.logs, "\n")
	if a.status != http.StatusUnprocessableEntity || !strings.Contains(a.body, "still stored") || !strings.Contains(a.body, ref) ||
		strings.Contains(a.body, "not stored") {
		t.Fatalf("got %d %s, want 422 naming %s as still stored", a.status, a.body, ref)
	}
	if !strings.Contains(logs, "still stored at "+ref) || strings.Contains(logs, "not stored") {
		t.Fatalf("logs = %q", w.logs)
	}
	if strings.Contains(a.body, fakeKey) || strings.Contains(logs, fakeKey) {
		t.Fatal("the key reached an answer or a log")
	}
}

// An unreadable readiness is not drawn as ready: the notice says it could not
// be checked, the error is logged, and its text stays out of the page.
func TestUnreadableReadinessIsShown(t *testing.T) {
	w := newWorld()
	w.unread = errors.New("probe: routes unreadable " + fakeKey)
	s := setup.New(w.deps())
	h, err := s.Notice(context.Background(), ui.Req{Lang: "en"})
	if err != nil {
		t.Fatal(err)
	}
	got := h.String()
	if !strings.Contains(got, `data-state="unchecked"`) || !strings.Contains(got, `href="`+setup.Path+`"`) || strings.Contains(got, "unreadable") {
		t.Fatalf("notice = %s", got)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.logs) != 1 || !strings.Contains(w.logs[0], "cannot be read") {
		t.Fatalf("logs = %q", w.logs)
	}
}
