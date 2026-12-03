package deepseekapi_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type mounted struct {
	svc    web.Service
	rec    *egresstest.Recorder
	fiber  *cordis.Fiber
	origin string
	mu     sync.Mutex
	auths  map[string]string
}

func (m *mounted) auth(path string) string { m.mu.Lock(); defer m.mu.Unlock(); return m.auths[path] }

// mount composes web.service and web.vendor.api over the recording egress, a
// sharing gate whose model-request is enabled when modelRequest is, and a store
// holding the default key plus a separate fetch key.
func mount(t *testing.T, modelRequest bool) *mounted {
	t.Helper()
	return mountWith(t, modelRequest, nil)
}

// mountWith is mount with rt provided as llm.runtime when it is not nil.
func mountWith(t *testing.T, modelRequest bool, rt *llm.Runtime) *mounted {
	t.Helper()
	m := &mounted{auths: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.auths[r.URL.Path] = r.Header.Get("Authorization")
		m.mu.Unlock()
		switch r.URL.Path {
		case "/v1/tools/search":
			_, _ = io.WriteString(w, `{"results":[{"title":"A","url":"https://a.example/","snippet":"sa"}]}`)
		case "/v1/tools/fetch":
			_, _ = io.WriteString(w, `{"content":"# page"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	m.rec, m.origin = egresstest.New(t, srv.URL), srv.URL

	dir := filepath.Join(t.TempDir(), "secrets")
	st := secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	fetchKey := secret.MustParse("secret://deepseek/fetch-key")
	for ref, v := range map[secret.Ref]string{deepseekapi.DefaultCredential: keyValue, fetchKey: "sk-fetch-dummy-9", routeKey: "sk-route-dummy-7"} {
		if _, err := st.Set(bg, ref, secret.NewValue(v), secret.AnyRevision); err != nil {
			t.Fatal(err)
		}
	}

	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	if _, err := egress.Key.Provide(root, m.rec.Service()); err != nil {
		t.Fatal(err)
	}
	gate := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: {Enabled: modelRequest, Endpoint: srv.URL}}}
	if _, err := sharing.Key.Provide(root, sharing.New(gate, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := secret.Key.Provide(root, st); err != nil {
		t.Fatal(err)
	}
	if rt != nil {
		if _, err := llm.RuntimeKey.Provide(root, rt); err != nil {
			t.Fatal(err)
		}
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
	m.fiber = use(deepseekapi.Item().Component, deepseekapi.Config{
		InferenceOrigin: srv.URL, FetchCredential: fetchKey.String(),
	})
	g, err := root.Inject([]string{web.Key.Name()}, func(x *cordis.Context) (err error) {
		m.svc, err = web.Key.Get(x)
		return err
	})
	if err != nil || g.Wait() != nil {
		t.Fatalf("inject: %v", err)
	}
	return m
}

func TestMountedProvidersServeThroughEgress(t *testing.T) {
	m := mount(t, true)
	res, err := m.svc.Search(bg, web.SearchRequest{Query: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != deepseekapi.SearchID || len(res.Sources) != 1 {
		t.Fatalf("search = %+v", res)
	}
	got, err := m.svc.Fetch(bg, web.FetchRequest{URL: "https://a.example/"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != deepseekapi.FetchID {
		t.Fatalf("fetch provider = %q", got.Provider)
	}
	if a := m.auth("/v1/tools/search"); a != "Bearer "+keyValue {
		t.Errorf("search sent %q, want the default key", a)
	}
	if a := m.auth("/v1/tools/fetch"); a != "Bearer sk-fetch-dummy-9" {
		t.Errorf("fetch sent %q, want the fetchCredential key", a)
	}
	if n := len(m.rec.Requests()); n != 2 {
		t.Errorf("egress recorded %d requests, want 2", n)
	}

	m.fiber.Dispose()

	if _, err := m.svc.Search(bg, web.SearchRequest{Query: "q"}); err == nil {
		t.Error("search succeeded after web.vendor.api was disposed")
	}
}

func TestMountedProvidersNeedModelRequestConsent(t *testing.T) {
	m := mount(t, false)
	_, err := m.svc.Search(bg, web.SearchRequest{Query: "q"})
	if err == nil {
		t.Fatal("search went out with model-request off")
	}
	if !herr.Has(err, sharing.ReasonDisabled) {
		t.Errorf("refusal = %v, want %s", err, sharing.ReasonDisabled)
	}
	if n := len(m.rec.Requests()); n != 0 {
		t.Errorf("egress recorded %d requests with model-request off", n)
	}
}

var routeKey = secret.MustParse("secret://deepseek/route-key")

type noAdapter struct{}

func (noAdapter) Prepare(context.Context, vocab.RouteID, string, vocab.CallConfig) (llm.Call, error) {
	return nil, errors.New("not called")
}

// DH-D-CONNECT-8: mounted with llm.runtime, a request on a conversation route
// is sent with that route's credential to that route's origin, not with the
// configured search and fetch keys; a request naming no route keeps them.
func TestMountedProvidersFollowTheConversationRoute(t *testing.T) {
	rt := llm.New()
	m := mountWith(t, true, rt)
	cred := vocab.Credential{Kind: "api-key", Ref: routeKey.String(), Origin: m.origin}
	if _, err := rt.Register("test", llm.Route{ID: "deepseek-official", Models: []llm.Model{{Name: "m"}}, Adapter: noAdapter{},
		Credential: func(context.Context) (vocab.Credential, bool) { return cred, true }}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.svc.Search(bg, web.SearchRequest{Query: "q", Route: "deepseek-official"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.svc.Fetch(bg, web.FetchRequest{URL: "https://a.example/", Route: "deepseek-official"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/tools/search", "/v1/tools/fetch"} {
		if a := m.auth(path); a != "Bearer sk-route-dummy-7" {
			t.Errorf("%s sent %q, want the route's key", path, a)
		}
	}
	if _, err := m.svc.Fetch(bg, web.FetchRequest{URL: "https://a.example/"}); err != nil {
		t.Fatal(err)
	}
	if a := m.auth("/v1/tools/fetch"); a != "Bearer sk-fetch-dummy-9" {
		t.Errorf("a request on no route sent %q, want the fetchCredential key", a)
	}
}
