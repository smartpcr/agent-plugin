package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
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
	revisionRE    = regexp.MustCompile(`name="revision" value="([0-9a-f]+)"`)
	defOutcomeRE  = regexp.MustCompile(`id="permissions-default" data-preset="([a-z-]+)" data-outcome="([a-z]+)"`)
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
		golden.Assert(t, "permissions-"+lang, revisionRE.ReplaceAllString(h.String(), `name="revision" value="REV"`))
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

// Known limit 47.14 (DH-S-47, DH-ADR-28): the permissions section names the
// design.md section 6 gaps the sandbox reports on this machine, says "none"
// when it reports none, and draws no card while no sandbox service runs.
func TestPermissionsNameTheGapsOnThisMachine(t *testing.T) {
	e := newPermEnv(t)
	draw := func(exposed []string, ok bool) string {
		d := e.deps
		d.Exposed = func() ([]string, bool) { return exposed, ok }
		h, err := settings.PermissionCards(context.Background(), ui.Req{Lang: "en"}, d)
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}
	s := draw([]string{"delegated-execution", "secret-read"}, true)
	for _, want := range []string{`id="permissions-exposed"`, "design.md section 6", `<code data-exposed="delegated-execution">delegated-execution</code>, <code data-exposed="secret-read">secret-read</code>`} {
		if !strings.Contains(s, want) {
			t.Errorf("the gaps card lacks %q:\n%s", want, s)
		}
	}
	if s := draw(nil, true); !strings.Contains(s, `<p id="permissions-exposed-list">none</p>`) {
		t.Errorf("no gap is not said as none:\n%s", s)
	}
	if s := draw(nil, false); strings.Contains(s, `id="permissions-exposed"`) {
		t.Errorf("a card is drawn with no sandbox service:\n%s", s)
	}
}

// gapSandbox is a sandbox service whose one backend leaves what open.
type gapSandbox struct {
	sandbox.Service
	what []sandbox.Effect
}

func (g gapSandbox) Describe(context.Context) []sandbox.Status {
	return []sandbox.Status{{Backend: sandbox.BackendBwrap, Available: true, Governed: sandbox.Effects, Exposed: g.what}}
}

// Known limit 47.14 through the production wiring: ui.settings mounted as the
// catalogue mounts it, over host.web, host.stream, the permission service and
// the sandbox service of its tree. The permissions page a browser loads names the
// gaps that sandbox reports; with no sandbox service in the tree it draws no card.
func TestSettingsComponentShowsTheSandboxGapsOfItsTree(t *testing.T) {
	e := newPermEnv(t)
	load := func(sb sandbox.Service) string {
		t.Helper()
		root := cordis.New()
		root.Loggers().ClearExporters()
		t.Cleanup(root.Dispose)
		owner := peer{access.OwnerPrincipal()}
		var origin string
		routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: storedSessions{},
			Peer: func(*http.Request) (listen.Peer, bool) { return owner, true }})
		errs := []error{}
		_, err := web.Key.Provide(root, routes)
		errs = append(errs, err)
		_, err = stream.Key.Provide(root, stream.New())
		errs = append(errs, err)
		_, err = permission.Key.Provide(root, e.svc)
		errs = append(errs, err)
		if sb != nil {
			_, err = sandbox.ServiceKey.Provide(root, sb)
			errs = append(errs, err)
		}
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
		code, body := send(t, srv, http.MethodGet, settings.Href(settings.Permissions), nil, nil)
		if code != http.StatusOK || !strings.Contains(body, `id="permissions-sessions"`) {
			t.Fatalf("GET permissions = %d:\n%s", code, body)
		}
		return body
	}
	s := load(gapSandbox{what: []sandbox.Effect{sandbox.EffectDelegatedExecution, sandbox.EffectHarnessHome}})
	for _, want := range []string{`id="permissions-exposed"`, `<code data-exposed="delegated-execution">delegated-execution</code>, <code data-exposed="harness-home">harness-home</code>`} {
		if !strings.Contains(s, want) {
			t.Errorf("the mounted page lacks %q:\n%s", want, s)
		}
	}
	if s := load(gapSandbox{}); !strings.Contains(s, `<p id="permissions-exposed-list">none</p>`) {
		t.Errorf("a sandbox with no gap is not said as none:\n%s", s)
	}
	if s := load(nil); strings.Contains(s, `id="permissions-exposed"`) {
		t.Errorf("a card is drawn with no sandbox service in the tree:\n%s", s)
	}
}

// TestSessionSwitchLeavesTheDefaultAndEndsGrants is DH-D-UISET-8: the owner's
// switch of a running session moves that session alone and ends its grants;
// the default for new sessions is untouched. Then the default card saves two
// different defaults in a row as a browser does, each against the revision
// the previous answer drew, never re-reading the page; that moves the default
// alone. Auto, custom or a preset the table lacks is refused as the default,
// and a save against an old revision is refused and redrawn at the current
// one.
func TestSessionSwitchLeavesTheDefaultAndEndsGrants(t *testing.T) {
	e := newPermEnv(t)
	var audit []string
	e.deps.Audit = func(format string, args ...any) { audit = append(audit, fmt.Sprintf(format, args...)) }
	owner := peer{access.OwnerPrincipal()}
	srv := serveAs(t, owner, settings.PermissionRoutes(e.deps)...)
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

	page, err := settings.PermissionCards(context.Background(), ui.Req{Lang: "en", FormToken: owner.FormToken()}, e.deps)
	if err != nil {
		t.Fatal(err)
	}
	drawn := revisionRE.FindStringSubmatch(page.String())
	if drawn == nil {
		t.Fatalf("the default card carries no revision:\n%s", page)
	}
	rev, first := drawn[1], drawn[1]
	// save answers the default card for value posted against the revision
	// the last answer drew, and takes the revision that answer draws.
	save := func(value, at string) (string, string, string) {
		t.Helper()
		code, body := send(t, srv, http.MethodPut, settings.PermissionsPath,
			url.Values{web.TokenField: {owner.FormToken()}, "revision": {at}, "preset": {value}}, nil)
		m, o := revisionRE.FindStringSubmatch(body), defOutcomeRE.FindStringSubmatch(body)
		if code != http.StatusOK || m == nil || o == nil || strings.Contains(body, `id="permissions-sessions"`) {
			t.Fatalf("default save %q = %d, not the default card alone:\n%s", value, code, body)
		}
		return m[1], o[1], o[2]
	}
	for _, value := range []string{permission.PresetDangerFullAccess, permission.PresetReadOnly} {
		next, shown, outcome := save(value, rev)
		if outcome != "saved" || shown != value || next == rev {
			t.Fatalf("default save %q: outcome %q, card shows %q, revision moved %v", value, outcome, shown, next != rev)
		}
		if def, stored := e.storedDefault(t); def != value || stored != next {
			t.Errorf("the default reads %q at %s after saving %q; the card drew %s", def, stored, value, next)
		}
		rev = next
	}
	if cur := e.current(t); cur != permission.PresetReadOnly {
		t.Errorf("a default edit moved the running session to %q", cur)
	}
	for _, bad := range []string{permission.Auto, permission.Custom, "nope"} {
		next, shown, outcome := save(bad, rev)
		if outcome != "failed" || shown != permission.PresetReadOnly || next != rev {
			t.Errorf("default %q: outcome %q, card shows %q", bad, outcome, shown)
		}
		if def, _ := e.storedDefault(t); def != permission.PresetReadOnly {
			t.Errorf("a refused default %q left %q", bad, def)
		}
	}
	next, _, outcome := save(permission.PresetWorkspaceWrite, first)
	if outcome != "failed" || next != rev {
		t.Errorf("a save against the first revision: outcome %q, redrawn at the current revision %v", outcome, next == rev)
	}
	if def, _ := e.storedDefault(t); def != permission.PresetReadOnly {
		t.Errorf("a stale save wrote %q", def)
	}
	// Every browser save of the default is audited: who, before, after, outcome.
	who := "audit: settings: " + attributedName(owner) + " via ui set "
	want := []string{
		`config.defaultPreset from "workspace-write" to "danger-full-access": applied`,
		`config.defaultPreset from "danger-full-access" to "read-only": applied`,
		`config.defaultPreset from "read-only" to "auto": failed`,
		`config.defaultPreset from "read-only" to "custom": failed`,
		`config.defaultPreset from "read-only" to "nope": failed`,
		`config.defaultPreset from "read-only" to "workspace-write": stale`,
	}
	if len(audit) != len(want) {
		t.Fatalf("audit = %q, want %d records", audit, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(audit[i], who) || !strings.HasSuffix(audit[i], w) {
			t.Errorf("audit[%d] = %q, want %q ... %q", i, audit[i], who, w)
		}
	}
}

func attributedName(p peer) string {
	pr := p.Principal()
	if pr.ID != "" {
		return pr.Kind + ":" + pr.ID
	}
	return pr.Kind
}

// failingCurrent is the permission service with one session's preset unreadable.
type failingCurrent struct{ *permission.Service }

func (failingCurrent) Current(context.Context, session.ID) (string, error) {
	return "", errors.New("session store unreachable")
}

// A session whose preset cannot be read stays listed with the reason, not
// hidden behind "no session is running".
func TestUnreadablePresetIsShownNotHidden(t *testing.T) {
	e := newPermEnv(t)
	e.deps.Permissions = func() (settings.PermissionService, bool) { return failingCurrent{e.svc}, true }
	h, err := settings.PermissionCards(context.Background(), ui.Req{Lang: "en"}, e.deps)
	if err != nil {
		t.Fatal(err)
	}
	s := h.String()
	if strings.Contains(s, `id="permissions-sessions-none"`) || !strings.Contains(s, `id="permission-s-perm"`) ||
		!strings.Contains(s, `id="permission-s-perm-problem" role="alert">The session&#39;s preset could not be read: session store unreachable`) {
		t.Fatalf("the unreadable session is not listed with its reason:\n%s", s)
	}
}

// DH-T-UISET-20: a shipped preset is explained in the page's language, an
// operator's preset (and a shipped name the operator re-described) in the
// operator's own words; the session switch shows them as the default card does
// (whose catalogue text the zh golden holds).
func TestPresetTextIsCatalogueOrOperatorVerbatim(t *testing.T) {
	cfg := permission.DefaultConfig()
	cfg.Presets[0].Description = "Lecture seule, texte de l'opérateur"
	cfg.Presets = append(cfg.Presets, permission.Preset{Name: "review", Mode: sandbox.ReadOnly, Approval: approval.PolicyAsk, Description: "Team review: reads only <b>"})
	svc := presetsOnly{cfg}
	d := settings.Deps{Permissions: func() (settings.PermissionService, bool) { return svc, true },
		Agents: func() []agent.Ref { return []agent.Ref{permRef} }}
	h, err := settings.PermissionCards(context.Background(), ui.Req{Lang: "zh"}, d)
	if err != nil {
		t.Fatal(err)
	}
	s := h.String()
	for _, want := range []string{
		`<code>workspace-write</code> <small>workspace-write · ask</small> 可在写入根目录内写入；超出范围需询问</label>`,
		`<code>read-only</code> <small>read-only · ask</small> Lecture seule, texte de l&#39;opérateur</label>`,
		`<code>review</code> <small>read-only · ask</small> Team review: reads only &lt;b&gt;</label>`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the session switch has no %s:\n%s", want, s)
		}
	}
}

// presetsOnly is a permission table without sessions behind it.
type presetsOnly struct{ cfg permission.Config }

func (p presetsOnly) Presets() []permission.Preset { return p.cfg.Presets }
func (p presetsOnly) Default() permission.Preset {
	for _, pr := range p.cfg.Presets {
		if pr.Name == p.cfg.DefaultPreset {
			return pr
		}
	}
	return permission.Preset{}
}
func (presetsOnly) Current(context.Context, session.ID) (string, error) {
	return permission.PresetWorkspaceWrite, nil
}
func (presetsOnly) Set(context.Context, agent.Ref, string, approval.By) (permission.Preset, error) {
	return permission.Preset{}, errors.New("not here")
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
