package settings_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

var (
	owner = peer{access.OwnerPrincipal()}
	guest = peer{access.Principal{Kind: "guest", ID: "g1"}}
)

type probeConfig struct {
	Level string `json:"level,omitempty" dsh:"live"`
}

func newForm(t *testing.T) *form.Service {
	t.Helper()
	f, _, _ := newFormConfig(t)
	return f
}

// newFormConfig is the form over a probe profile, its configuration service and
// the user layer's file, which a test edits to change the configuration from
// outside the routes.
func newFormConfig(t *testing.T) (*form.Service, *config.Service, string) {
	t.Helper()
	component := cordis.Define("x.probe", func(*cordis.Context, probeConfig) error { return nil })
	cat, err := catalog.Build([]catalog.Item{{Name: "x.probe", Component: component, Config: reflect.TypeFor[probeConfig]()}})
	if err != nil {
		t.Fatal(err)
	}
	home := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	layer := profile.LayerPath(home, def.Name)
	temphome.Write(t, layer, "- insert:\n    - id: probe\n      name: x.probe\n      config:\n        level: info\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	return form.New(cs, cat), cs, layer
}

// newSecrets is a store over a private home's secrets directory.
func newSecrets(t *testing.T) *secret.Store {
	t.Helper()
	l := home.New(filepath.Join(t.TempDir(), "home"))
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	return secret.NewStore(file.New(l.Secrets(), file.Options{}))
}

type env struct {
	srv *httptest.Server
	tok string
}

func newEnv(t *testing.T, d settings.Deps, p peer) *env {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return p, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, settings.Routes(d)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	e := &env{srv: srv, tok: p.FormToken()}
	origin = e.srv.URL
	return e
}

func (e *env) do(t *testing.T, method, path, ifMatch string, fields url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if method != http.MethodGet {
		if fields == nil {
			fields = url.Values{}
		}
		fields.Set(web.TokenField, e.tok)
		body = strings.NewReader(fields.Encode())
	}
	req, err := http.NewRequest(method, e.srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("Accept", "application/json")
	if ifMatch != "" {
		req.Header.Set("If-Match", `"`+ifMatch+`"`)
	}
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

type versioned struct {
	Code    string `json:"code"`
	Version string `json:"version"`
}

func decode(t *testing.T, body string) versioned {
	t.Helper()
	var v versioned
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return v
}

// TestTwoWritesOnOneVersion is DH-T-API-23: of two writes made against the same
// version the first applies and the second is told the version it missed.
func TestTwoWritesOnOneVersion(t *testing.T) {
	f := newForm(t)
	e := newEnv(t, settings.Deps{Form: func() (*form.Service, bool) { return f, true }}, owner)

	status, body := e.do(t, http.MethodGet, "/api/settings/user", "", nil)
	if status != http.StatusOK {
		t.Fatalf("read = %d %s", status, body)
	}
	read := decode(t, body).Version

	write := func(level string) (int, string) {
		return e.do(t, http.MethodPut, "/api/settings/user", read, url.Values{"id": {"probe"}, "path": {"config.level"}, "value": {`"` + level + `"`}})
	}
	status, body = write("debug")
	first := decode(t, body)
	if status != http.StatusOK || first.Version == "" || first.Version == read {
		t.Fatalf("first write = %d %s, want a new version", status, body)
	}
	status, body = write("warn")
	second := decode(t, body)
	if status != http.StatusConflict || second.Code != web.CodeSettingsConflict || second.Version != first.Version {
		t.Fatalf("second write = %d %s, want 409 %s carrying %q", status, body, web.CodeSettingsConflict, first.Version)
	}
	if _, body = e.do(t, http.MethodGet, "/api/settings/user", "", nil); !strings.Contains(body, "debug") || strings.Contains(body, "warn") {
		t.Fatalf("after the race the layer reads %s, want the first write only", body)
	}

	if status, _ = e.do(t, http.MethodPut, "/api/settings/user", "", url.Values{"id": {"probe"}, "path": {"config.level"}, "value": {`"x"`}}); status != http.StatusPreconditionFailed {
		t.Fatalf("a write without If-Match = %d, want 412", status)
	}
	if status, _ = e.do(t, http.MethodGet, "/api/settings/project", "", nil); status != http.StatusNotFound {
		t.Fatalf("another layer = %d, want 404", status)
	}
}

// TestCredentialWritesNeverEchoTheValue covers the credential half: a create
// on an absent credential applies once, the repeat is a 409 with the current
// version, and no answer carries the value.
func TestCredentialWritesNeverEchoTheValue(t *testing.T) {
	const value = "sk-route-test-FAKE-0123456789"
	store := newSecrets(t)
	e := newEnv(t, settings.Deps{Secrets: func() (*secret.Store, bool) { return store, true }, Log: t.Logf}, owner)
	path := "/api/credentials/deepseek/api-key"

	status, body := e.do(t, http.MethodPut, path, secret.RevisionAbsent, url.Values{"value": {value}})
	var view settings.CredentialView
	if status != http.StatusOK || json.Unmarshal([]byte(body), &view) != nil || !view.Configured || view.Version == "" {
		t.Fatalf("create = %d %s", status, body)
	}
	answers := []string{body}
	status, body = e.do(t, http.MethodPut, path, secret.RevisionAbsent, url.Values{"value": {value + "x"}})
	if got := decode(t, body); status != http.StatusConflict || got.Code != web.CodeSettingsConflict || got.Version != view.Version {
		t.Fatalf("second create = %d %s, want 409 carrying %q", status, body, view.Version)
	}
	answers = append(answers, body)
	status, body = e.do(t, http.MethodGet, path, "", nil)
	if status != http.StatusOK {
		t.Fatalf("read = %d %s", status, body)
	}
	answers = append(answers, body)
	stale := view.Version
	status, body = e.do(t, http.MethodPut, path, view.Version, url.Values{"value": {value + "-rotated"}})
	if status != http.StatusOK {
		t.Fatalf("rotate = %d %s", status, body)
	}
	answers = append(answers, body)
	if status, _ = e.do(t, http.MethodDelete, path, "", nil); status != http.StatusPreconditionFailed {
		t.Fatalf("delete without If-Match = %d, want 412", status)
	}
	// A page read before the rotation cannot erase the rotated value.
	status, body = e.do(t, http.MethodDelete, path, stale, nil)
	if got := decode(t, body); status != http.StatusConflict || got.Code != web.CodeSettingsConflict || got.Version == stale || got.Version == "" {
		t.Fatalf("stale delete = %d %s, want 409 with the rotated version", status, body)
	}
	if _, body = e.do(t, http.MethodGet, path, "", nil); !strings.Contains(body, `"configured":true`) {
		t.Fatalf("a stale delete removed the credential: %s", body)
	}
	for _, a := range answers {
		if strings.Contains(a, value) || strings.Contains(a, value[:12]) {
			t.Fatalf("an answer carries the credential: %s", a)
		}
	}
	if status, _ = e.do(t, http.MethodDelete, path, decode(t, body).Version, nil); status != http.StatusNoContent {
		t.Fatalf("delete at the current version = %d, want 204", status)
	}
	if status, _ = e.do(t, http.MethodGet, "/api/credentials/NotARef", "", nil); status != http.StatusNotFound {
		t.Fatalf("a bad name = %d, want 404", status)
	}
}

// A non-owner reaches neither settings nor credentials.
func TestGuestIsRefused(t *testing.T) {
	f := newForm(t)
	store := newSecrets(t)
	e := newEnv(t, settings.Deps{Form: func() (*form.Service, bool) { return f, true },
		Secrets: func() (*secret.Store, bool) { return store, true }}, guest)
	for _, path := range []string{"/api/settings/user", "/api/credentials/deepseek/api-key"} {
		if status, _ := e.do(t, http.MethodGet, path, "", nil); status != http.StatusForbidden {
			t.Fatalf("guest GET %s = %d, want 403", path, status)
		}
	}
	if status, _ := e.do(t, http.MethodPut, "/api/credentials/deepseek/api-key", secret.RevisionAbsent, url.Values{"value": {"x"}}); status != http.StatusForbidden {
		t.Fatalf("guest PUT = %d, want 403", status)
	}
}

// Every write through the settings route is audited with who made it, the
// field, its value before and after and the outcome, applied or refused; a
// guest's refused request never reaches the form and records nothing.
func TestSettingsWritesAreAudited(t *testing.T) {
	f := newForm(t)
	var audit []string
	rec := func(format string, args ...any) { audit = append(audit, fmt.Sprintf(format, args...)) }
	e := newEnv(t, settings.Deps{Form: func() (*form.Service, bool) { return f, true }, Audit: rec}, owner)
	_, body := e.do(t, http.MethodGet, "/api/settings/user", "", nil)
	read := decode(t, body).Version
	put := func(v string) {
		e.do(t, http.MethodPut, "/api/settings/user", read, url.Values{"id": {"probe"}, "path": {"config.level"}, "value": {`"` + v + `"`}})
	}
	put("debug")
	put("warn")
	if len(audit) != 2 {
		t.Fatalf("audit = %q, want two records", audit)
	}
	who := "audit: settings: " + owner.Principal().Kind
	if id := owner.Principal().ID; id != "" {
		who += ":" + id
	}
	who += " via web set probe config.level from "
	if !strings.HasPrefix(audit[0], who) || !strings.HasSuffix(audit[0], `to "debug": applied`) {
		t.Errorf("first record = %q", audit[0])
	}
	if !strings.HasPrefix(audit[1], who+`"debug" to "warn": stale`) {
		t.Errorf("second record = %q", audit[1])
	}

	audit = nil
	g := newEnv(t, settings.Deps{Form: func() (*form.Service, bool) { return f, true }, Audit: rec}, guest)
	g.do(t, http.MethodPut, "/api/settings/user", read, url.Values{"id": {"probe"}, "path": {"config.level"}, "value": {`"x"`}})
	if len(audit) != 0 {
		t.Errorf("a refused guest write was audited as an edit: %q", audit)
	}
}

// A secret field's values never reach the audit record.
func TestAuditNeverNamesASecret(t *testing.T) {
	line := form.Edit{By: "owner", Channel: "web", ID: "p", Path: "config.key", Before: []byte(`"old-sk"`), After: []byte(`"new-sk"`), Secret: true, Result: form.Result{Status: form.Applied}}.Audit()
	if strings.Contains(line, "sk") || !strings.Contains(line, "(secret)") {
		t.Errorf("audit = %q", line)
	}
}
