package deepseekapi_test

import (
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type mounted struct {
	svc   web.Service
	rec   *egresstest.Recorder
	fiber *cordis.Fiber
	mu    sync.Mutex
	auths map[string]string
}

func (m *mounted) auth(path string) string { m.mu.Lock(); defer m.mu.Unlock(); return m.auths[path] }

// mount composes web.service and web.vendor.api over the recording egress, a
// sharing gate whose model-request is enabled when modelRequest is, and a store
// holding the default key plus a separate fetch key.
func mount(t *testing.T, modelRequest bool) *mounted {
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
	m.rec = egresstest.New(t, srv.URL)

	dir := filepath.Join(t.TempDir(), "secrets")
	st := secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	fetchKey := secret.MustParse("secret://deepseek/fetch-key")
	for ref, v := range map[secret.Ref]string{deepseekapi.DefaultCredential: keyValue, fetchKey: "sk-fetch-dummy-9"} {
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
