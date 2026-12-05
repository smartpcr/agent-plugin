package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/answerer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
)

var permRef = agent.Ref{Session: "s-perm", Incarnation: 1}

// permEnv is one process: a live session pinned to the default preset with one
// session grant, the real permission, approval and sandbox services over it,
// and the live settings form over a home whose user layer inserts
// permission.presets with the config check the launch runs.
type permEnv struct {
	svc    *permission.Service
	grants *approval.Grants
	form   *form.Service
	deps   settings.Deps
}

func newPermEnv(t *testing.T) *permEnv {
	t.Helper()
	bg := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	sessions := session.NewService(root, memstore.New(), session.Config{})
	var octx *cordis.Context
	f, err := root.Apply("test.sandbox", func(c *cordis.Context) error { octx = c; return nil })
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := policy.New(policy.Config{}, policy.Deps{Owner: octx, Sessions: sessions})
	if err != nil {
		t.Fatal(err)
	}
	humans := human.New()
	answerer.Register(t, root, humans, "ui", answerer.AllowSession())
	if _, err := humans.Bind(root, permRef, human.Binding{Channel: "ui"}); err != nil {
		t.Fatal(err)
	}
	e := &permEnv{grants: approval.NewGrants()}
	apr := approval.New(approval.Config{Registry: humans, Grants: e.grants, Sessions: sessions, Policy: approval.PolicyAsk})
	if _, err := apr.Bind(root, sessions); err != nil {
		t.Fatal(err)
	}
	cfg := permission.DefaultConfig()
	cfg.Presets = append(cfg.Presets, permission.Preset{Name: permission.Auto, Mode: sandbox.DangerFullAccess, Approval: approval.PolicyNever})
	if e.svc, err = permission.New(cfg, permission.Deps{Sessions: sessions, Sandbox: resolver, Approval: apr, Grants: e.grants, Views: views.New()}); err != nil {
		t.Fatal(err)
	}
	h, err := sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(permRef.Session)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	if err := e.svc.Pin(bg, permRef); err != nil {
		t.Fatal(err)
	}
	if _, err := apr.Request(bg, h, approval.Request{Agent: permRef, Tool: "write", Call: "c1", Origin: "model", Reason: "writes",
		Subject: &approval.Subject{Kind: approval.ScopeDirectory, Path: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	if n := len(e.grants.List(permRef)); n != 1 {
		t.Fatalf("the session holds %d grants before the switch, want 1", n)
	}

	cat, err := catalog.Build([]catalog.Item{{Name: permission.Name, Component: permission.Component, Config: reflect.TypeFor[permission.Config]()}})
	if err != nil {
		t.Fatal(err)
	}
	home := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	temphome.Write(t, profile.LayerPath(home, def.Name), "- insert:\n    - id: permissions\n      name: permission.presets\n      config:\n        defaultPreset: workspace-write\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, TreeChecks: []config.TreeCheck{permission.CheckTree()},
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
		}})
	if err != nil {
		t.Fatal(err)
	}
	e.form = form.New(cs, cat)
	e.deps = settings.Deps{
		Form:        func() (*form.Service, bool) { return e.form, true },
		Permissions: func() (settings.PermissionService, bool) { return e.svc, true },
		Agents:      func() []agent.Ref { return []agent.Ref{permRef} },
		Grants:      func(r agent.Ref) int { return len(e.grants.List(r)) },
	}
	return e
}

func (e *permEnv) current(t *testing.T) string {
	t.Helper()
	cur, err := e.svc.Current(context.Background(), permRef.Session)
	if err != nil {
		t.Fatal(err)
	}
	return cur
}

var (
	permOutcomeRE = regexp.MustCompile(`id="settings-permissions" data-outcome="([a-z]+)"`)
	revisionRE    = regexp.MustCompile(`&#34;If-Match&#34;:&#34;[0-9a-f]+&#34;`)
)

func outcomeOf(body string) string {
	if m := permOutcomeRE.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

// storedDefault is the default preset the settings form holds, and the form's
// revision.
func (e *permEnv) storedDefault(t *testing.T) (string, string) {
	t.Helper()
	f := mustDescribe(t, e.form)
	for _, en := range f.Entries {
		for _, fd := range en.Fields {
			if en.Name == permission.Name && fd.Path == "config.defaultPreset" {
				var s string
				_ = json.Unmarshal(fd.Value, &s)
				return s, f.Revision
			}
		}
	}
	t.Fatalf("no defaultPreset field in %+v", f.Entries)
	return "", ""
}

// TestPermissionsSectionEqualsGolden is DH-D-UISET-8: the new-session preset
// is a form of the live setting offering every preset but auto, and the running
// session shows its preset, a switch over every preset and its grant count; no
// choice is custom.
func TestPermissionsSectionEqualsGolden(t *testing.T) {
	e := newPermEnv(t)
	for _, lang := range []string{"en", "zh"} {
		h, err := settings.PermissionCards(context.Background(), ui.Req{Lang: lang, FormToken: "form-owner"}, e.deps)
		if err != nil {
			t.Fatal(err)
		}
		// The revision hashes the temp home's layer path; the golden holds its place.
		golden.Assert(t, "permissions-"+lang, revisionRE.ReplaceAllString(h.String(), "&#34;If-Match&#34;:&#34;REV&#34;"))
	}
	h, _ := settings.PermissionCards(context.Background(), ui.Req{Lang: "en"}, e.deps)
	s := h.String()
	if strings.Contains(s, `id="permissions-default-auto"`) || !strings.Contains(s, `id="permission-s-perm-auto"`) {
		t.Errorf("auto must be a session choice and never a default choice:\n%s", s)
	}
	if strings.Contains(s, `value="custom"`) {
		t.Errorf("custom is offered as a choice:\n%s", s)
	}
	if !strings.Contains(s, `id="permission-s-perm-grants"`) || !strings.Contains(s, "1 session grants") {
		t.Errorf("the session's grant is not counted:\n%s", s)
	}
	off, _ := settings.PermissionCards(context.Background(), ui.Req{Lang: "en"}, settings.Deps{})
	if !strings.Contains(off.String(), `id="permissions-off"`) {
		t.Errorf("without the service:\n%s", off)
	}
}

// TestSessionSwitchLeavesTheDefaultAndEndsGrants is DH-D-UISET-8: the owner's
// switch of a running session moves that session alone and ends its grants;
// the default for new sessions is untouched. Then a default edit through the
// settings routes moves the default alone, and auto, custom or a preset the
// table lacks is refused as the default.
func TestSessionSwitchLeavesTheDefaultAndEndsGrants(t *testing.T) {
	e := newPermEnv(t)
	owner := peer{access.OwnerPrincipal()}
	srv := serveAs(t, owner, append(settings.PermissionRoutes(e.deps),
		settingroutes.Routes(settingroutes.Deps{Form: func() (*form.Service, bool) { return e.form, true }})...)...)
	if cur := e.current(t); cur != permission.PresetWorkspaceWrite {
		t.Fatalf("pinned preset %q", cur)
	}

	code, body := send(t, srv, http.MethodPost, "/settings/permissions/s-perm",
		url.Values{web.TokenField: {owner.FormToken()}, "preset": {permission.PresetReadOnly}}, nil)
	if code != http.StatusOK || outcomeOf(body) != "switched" {
		t.Fatalf("switch = %d:\n%s", code, body)
	}
	if cur := e.current(t); cur != permission.PresetReadOnly {
		t.Errorf("after the switch the session is %q, want read-only", cur)
	}
	if n := len(e.grants.List(permRef)); n != 0 {
		t.Errorf("the switch left %d grants, want them ended", n)
	}
	if def, _ := e.storedDefault(t); def != permission.PresetWorkspaceWrite || e.svc.Default().Name != permission.PresetWorkspaceWrite {
		t.Errorf("a session switch moved the default to %q / %q", def, e.svc.Default().Name)
	}

	code, body = send(t, srv, http.MethodPost, "/settings/permissions/s-perm",
		url.Values{web.TokenField: {owner.FormToken()}, "preset": {permission.Custom}}, nil)
	if code != http.StatusOK || outcomeOf(body) != "failed" || e.current(t) != permission.PresetReadOnly {
		t.Errorf("a switch to custom = %d %s, session %q", code, outcomeOf(body), e.current(t))
	}
	code, body = send(t, srv, http.MethodPost, "/settings/permissions/s-gone",
		url.Values{web.TokenField: {owner.FormToken()}, "preset": {permission.PresetReadOnly}}, nil)
	if code != http.StatusOK || outcomeOf(body) != "failed" {
		t.Errorf("a switch of a session that is not running = %d %s", code, outcomeOf(body))
	}

	putDefault := func(value string) int {
		t.Helper()
		_, rev := e.storedDefault(t)
		code, _ := send(t, srv, http.MethodPut, "/api/settings/user",
			url.Values{web.TokenField: {owner.FormToken()}, "id": {"permissions"}, "path": {"config.defaultPreset"}, "as": {"text"}, "value": {value}},
			map[string]string{"If-Match": rev})
		return code
	}
	if code := putDefault(permission.PresetDangerFullAccess); code != http.StatusOK {
		t.Fatalf("default edit = %d", code)
	}
	if def, _ := e.storedDefault(t); def != permission.PresetDangerFullAccess {
		t.Errorf("the default reads %q after its edit", def)
	}
	if cur := e.current(t); cur != permission.PresetReadOnly {
		t.Errorf("a default edit moved the running session to %q", cur)
	}
	for _, bad := range []string{permission.Auto, permission.Custom, "nope"} {
		if code := putDefault(bad); code == http.StatusOK {
			t.Errorf("default %q was accepted", bad)
		}
		if def, _ := e.storedDefault(t); def != permission.PresetDangerFullAccess {
			t.Errorf("a refused default %q left %q", bad, def)
		}
	}
}

// A session switch is the owner's: another principal is refused and the
// session keeps its preset and grants.
func TestSessionSwitchIsTheOwners(t *testing.T) {
	e := newPermEnv(t)
	guest := peer{access.Principal{Kind: "guest", ID: "g1"}}
	srv := serveAs(t, guest, settings.PermissionRoutes(e.deps)...)
	code, _ := send(t, srv, http.MethodPost, "/settings/permissions/s-perm",
		url.Values{web.TokenField: {guest.FormToken()}, "preset": {permission.PresetDangerFullAccess}}, nil)
	if code != http.StatusForbidden {
		t.Errorf("a guest's switch = %d, want 403", code)
	}
	if cur := e.current(t); cur != permission.PresetWorkspaceWrite || len(e.grants.List(permRef)) != 1 {
		t.Errorf("after a refused switch the session is %q with %d grants", cur, len(e.grants.List(permRef)))
	}
}

// storedSessions resolves the sessions the store holds: s-perm runs, s-gone
// is stored but has no running agent.
type storedSessions struct{}

func (storedSessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s-perm" && v != "s-gone" {
		return nil, errors.Join(access.ErrUnknown, errors.New(v))
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// serveAs mounts rs with every request answered as p, session parameters
// resolving over storedSessions.
func serveAs(t *testing.T, p peer, rs ...web.Route) *httptest.Server {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: storedSessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return p, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, rs...)
		return err
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv
}
