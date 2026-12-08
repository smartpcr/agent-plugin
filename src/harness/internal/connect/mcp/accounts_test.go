package mcp_test

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// The production path of a linked account: mcp.fleet with an oauth server is
// refused mcp/authorization-required until a person links it; Link's redirect
// names the listener's origin, the browser's return goes through the host
// listener to the /connect/ callback route, and the server is then reached
// with the linked token. A replayed callback is refused; Unlink revokes.
func TestLinkedAccountThroughTheHostListener(t *testing.T) {
	iss := fakeoauth.New(t, fakeoauth.Options{ClientID: "dsh"})
	srv := stubmcp.HTTPOAuth(t, stubmcp.Options{}, iss.URL, iss.Valid).HTTP.URL
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	use := func(c *cordis.Component, cfg any) *cordis.Fiber {
		t.Helper()
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatalf("%s: %v", c.Name(), err)
		}
		t.Cleanup(f.Dispose)
		return f
	}
	dir := filepath.Join(t.TempDir(), "secrets")
	store := secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)}))
	// Both loopback servers sit on 127.0.0.1: a bare-host endpoint names them.
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: {Enabled: true, Endpoint: "127.0.0.1"}}}, nil)
	out := egress.New(egress.Config{})
	t.Cleanup(out.CloseIdleConnections)
	for _, p := range []func() error{
		func() error { _, err := secret.Key.Provide(root, store); return err },
		func() error { _, err := sharing.Key.Provide(root, gate); return err },
		func() error { _, err := egress.Key.Provide(root, out); return err },
	} {
		if err := p(); err != nil {
			t.Fatal(err)
		}
	}
	use(listen.Component, listen.Config{Port: new(uint16(0))})
	use(access.Component, cordis.None{})
	use(web.Component, web.Config{})
	use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{
		"web": {URL: srv, OAuth: &mcp.OAuthConfig{Issuer: iss.URL, ClientID: "dsh"}}}})

	eventually(t, "the refusal before link", func() bool {
		full, _ := declared(t, svc)
		s := health(t, root).Servers()
		return len(s) == 1 && s[0].Err != nil && !slices.Contains(full, "mcp__web__echo")
	})
	var origin string
	var accts *mcp.Accounts
	fb, err := root.Inject([]string{listen.Key.Name(), mcp.AccountsKey.Name()}, func(c *cordis.Context) error {
		l, err := listen.Key.Get(c)
		if err != nil {
			return err
		}
		origin = l.Origin()
		accts, err = mcp.AccountsKey.Get(c)
		return err
	})
	if err == nil {
		err = fb.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var authURL string
	eventually(t, "a link attempt", func() bool { authURL, err = accts.Link(ctx, "web"); return err == nil })
	back, err := iss.Approve(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if want := origin + oauth.CallbackPath("web"); !strings.HasPrefix(back.String(), want+"?") {
		t.Fatalf("callback %s; want it under %s", back.Redacted(), want)
	}
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func() int {
		t.Helper()
		resp, err := browser.Get(back.String())
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := get(); code != http.StatusSeeOther {
		t.Fatalf("callback through the listener answered %d; want 303", code)
	}
	if a := accts.Accounts(ctx); len(a) != 1 || a[0].Phase != oauth.Linked {
		t.Fatalf("accounts %+v; want web linked", a)
	}
	eventually(t, "the linked server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__web__echo") })
	if res := call(t, svc, &log{}, "mcp__web__echo", `{"text":"linked"}`); res.IsError || !strings.Contains(res.Text, "linked") {
		t.Fatalf("echo %+v; want the linked server to answer", res)
	}
	if code := get(); code != http.StatusBadRequest {
		t.Fatalf("replayed callback answered %d; want 400", code)
	}

	if err := accts.Unlink(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if c := iss.Counts(); c.Exchanges != 1 || c.Revocations != 1 {
		t.Fatalf("issuer counts %+v; want one exchange and one revocation", c)
	}
	eventually(t, "the refusal after unlink", func() bool {
		full, _ := declared(t, svc)
		s := health(t, root).Servers()
		return !slices.Contains(full, "mcp__web__echo") && len(s) == 1 && s[0].Err != nil
	})
}
