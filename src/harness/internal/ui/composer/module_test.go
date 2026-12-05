package composer_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
)

type modulePeer struct{ p access.Principal }

func (m modulePeer) ID() string                  { return m.p.Kind + ":" + m.p.ID }
func (m modulePeer) Principal() access.Principal { return m.p }
func (modulePeer) Context() context.Context      { return context.Background() }
func (modulePeer) FormToken() string             { return "" }

// operatorPolicy is the owner-only service plus a policy granting the
// "operator" principal kind composer.module on the global resource.
type operatorPolicy struct{ access.Service }

func (o operatorPolicy) Decide(ctx context.Context, p access.Principal, action string, rs []access.Resource) access.Decision {
	if p.Kind == "operator" && action == composer.RouteModule && len(rs) == 1 && rs[0].Kind == access.ResourceGlobal {
		return access.Decision{Allowed: true, Reason: "test/operator"}
	}
	return o.Service.Decide(ctx, p, action, rs)
}

// The island's module is the owner's and an operator's to load; another
// admitted principal is refused 403 without the module's bytes, with or
// without a policy installed.
func TestModuleRouteOwnerOrOperator(t *testing.T) {
	peers := map[string]access.Principal{
		"owner":    access.OwnerPrincipal(),
		"operator": {Kind: "operator", ID: "op1"},
		"guest":    guest,
	}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return "http://dsh.test" },
		Peer: func(req *http.Request) (listen.Peer, bool) {
			p, ok := peers[req.Header.Get("X-Peer")]
			return modulePeer{p}, ok
		}})
	root := testkit.Tree(t)
	f, err := root.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, composer.Routes(composer.NewMemory(), nil, nil, nil, t.Logf)...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	get := func(who string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://dsh.test"+composer.ModulePath, nil)
		req.Header.Set("X-Peer", who)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	allowed := func(who string) {
		t.Helper()
		if rec := get(who); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "extends HTMLElement") {
			t.Fatalf("%s: GET module = %d %q, want 200 with the module", who, rec.Code, rec.Body.String())
		}
	}
	denied := func(who string) {
		t.Helper()
		if rec := get(who); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "extends HTMLElement") {
			t.Fatalf("%s: GET module = %d %q, want 403 without the module", who, rec.Code, rec.Body.String())
		}
	}

	allowed("owner")
	denied("operator")
	denied("guest")

	routes.SetAccess(operatorPolicy{access.NewService(nil)})
	allowed("owner")
	allowed("operator")
	denied("guest")
}

// The composer's libraries register with host.web under their package names:
// the page's import map then resolves every specifier a vendored module imports
// to its served URL, with the same sha384 the policy admits (DH-T-UICHAT-2).
//
//dsh:test DH-T-UICHAT-2
func TestLibrariesJoinTheImportMap(t *testing.T) {
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return "http://dsh.test" }})
	root := testkit.Tree(t)
	f, err := root.Apply("libraries", func(ctx *cordis.Context) error {
		_, err := routes.Scripts(ctx, composer.Libraries()...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	m, policy := routes.ImportMap(), routes.Policy()
	for _, spec := range []string{"lexical", "@lexical/plain-text", "@lexical/history", "@lexical/text", "@lexical/utils"} {
		url := m.Imports()[spec]
		sri := m.Integrity()[url]
		if !strings.HasPrefix(url, "/assets/") || sri == "" || !strings.Contains(policy, "'"+sri+"'") {
			t.Errorf("%s: map %q / %q, policy %s", spec, url, sri, policy)
		}
	}
	if !strings.Contains(policy, "'"+m.Hash()+"'") {
		t.Errorf("policy does not admit the import map: %s", policy)
	}
}
