package mcp_test

import (
	"context"
	"maps"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/hosted"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// linkedWeb is mcp.fleet with the oauth server "web" behind the host listener,
// its account linked through the /connect/ callback.
type linkedWeb struct {
	root  *cordis.Context
	svc   tools.Service
	iss   *fakeoauth.Issuer
	store *secret.Store
	pause *pausing
	gate  *sharing.Gate
	accts *mcp.Accounts
	reg   *approver
	// reached counts the requests that reached the server with a live token.
	reached *atomic.Int32
	// callback replays the browser's return and answers its status.
	callback func() int
	// logs holds the host log's messages.
	logs *cordis.MemoryExporter
}

func linkWeb(t *testing.T, o fakeoauth.Options) linkedWeb {
	t.Helper()
	o.ClientID = "dsh"
	iss := fakeoauth.New(t, o)
	reached, reg := &atomic.Int32{}, &approver{}
	srv := stubmcp.HTTPOAuth(t, stubmcp.Options{}, iss.URL, func(tok string) bool { reached.Add(1); return iss.Valid(tok) }).HTTP.URL
	root, svc, _ := promptEnv(t)
	logs := &cordis.MemoryExporter{}
	root.Loggers().AddExporter(logs)
	confine(t, root, reg, nil)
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
	pause := &pausing{Store: file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})}
	store := secret.NewStore(pause)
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
	return linkedWeb{root: root, svc: svc, iss: iss, store: store, pause: pause, gate: gate, accts: accts, callback: get, logs: logs, reg: reg, reached: reached}
}

// pausing is the file store whose next write of an access token, once armed,
// waits until it is released: a link or refresh paused after its token
// response and before it saves.
type pausing struct {
	*file.Store
	mu      sync.Mutex
	reached chan struct{}
	release chan struct{}
	unset   error // what each Unset answers, when set
}

func (p *pausing) Unset(ctx context.Context, r secret.Ref) error {
	p.mu.Lock()
	err := p.unset
	p.mu.Unlock()
	if err != nil {
		return err
	}
	return p.Store.Unset(ctx, r)
}

// arm pauses the next access-token write; reached closes when it waits, and
// release lets it go on.
func (p *pausing) arm() (reached <-chan struct{}, release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reached, p.release = make(chan struct{}), make(chan struct{})
	return p.reached, sync.OnceFunc(func() { close(p.release) })
}

func (p *pausing) Set(ctx context.Context, r secret.Ref, v secret.Value, ifRevision string) (string, error) {
	p.mu.Lock()
	reached, release := p.reached, p.release
	if reached != nil && strings.HasSuffix(r.String(), "/access") {
		p.reached = nil
	} else {
		reached = nil
	}
	p.mu.Unlock()
	if reached != nil {
		close(reached)
		<-release
	}
	return p.Store.Set(ctx, r, v, ifRevision)
}

// saved lists the references stored under secret://mcp/web/.
func (w linkedWeb) saved(t *testing.T) []string {
	t.Helper()
	stored, err := w.store.Stored(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range stored {
		if strings.HasPrefix(r.String(), "secret://mcp/web/") {
			out = append(out, r.String())
		}
	}
	return out
}

// sharingOff turns MCP sharing off and waits until the account service has
// lost its issuer client.
func (w linkedWeb) sharingOff(t *testing.T) {
	t.Helper()
	w.gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: {Enabled: false, Endpoint: "127.0.0.1"}}})
	eventually(t, "the account service without its issuer client", func() bool {
		a := w.accts.Accounts(context.Background())
		return len(a) == 1 && a[0].Phase == oauth.Unavailable
	})
}

// The production path of a linked account: mcp.fleet with an oauth server is
// refused mcp/authorization-required until a person links it; Link's redirect
// names the listener's origin, the browser's return goes through the host
// listener to the /connect/ callback route, and the server is then reached
// with the linked token. A replayed callback is refused; Unlink revokes.
func TestLinkedAccountThroughTheHostListener(t *testing.T) {
	w := linkWeb(t, fakeoauth.Options{})
	root, svc, iss, accts, get := w.root, w.svc, w.iss, w.accts, w.callback
	ctx := context.Background()
	eventually(t, "the linked server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__web__echo") })
	// The link reconnects the server; a call during that reconnect answers
	// mcp/server-unavailable, so the answer is awaited.
	eventually(t, "the linked server's answer", func() bool {
		res := call(t, svc, &log{}, "mcp__web__echo", `{"text":"linked"}`)
		return !res.IsError && strings.Contains(res.Text, "linked")
	})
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

// P-37 (4): a linked account is forgotten while MCP sharing is off. The gate
// withdraws the issuer client, so the revocation is not sent, and the grant
// and every token are deleted anyway.
func TestUnlinkWhileSharingIsOff(t *testing.T) {
	w := linkWeb(t, fakeoauth.Options{})
	ctx := context.Background()
	if len(w.saved(t)) == 0 {
		t.Fatal("the linked account saved nothing under secret://mcp/web")
	}
	w.sharingOff(t)
	rev, err := w.accts.SignOut(ctx, "web")
	if err != nil {
		t.Fatalf("sign-out while sharing is off = %v; want the grant deleted", err)
	}
	if want := (oauth.Revocation{Outcome: oauth.RevocationFailed, Reason: string(oauth.ReasonAuthorizationRequired)}); rev != want {
		t.Fatalf("revocation = %+v; want %+v", rev, want)
	}
	if left := w.saved(t); len(left) != 0 {
		t.Fatalf("unlink left %v", left)
	}
	if c := w.iss.Counts(); c.Revocations != 0 {
		t.Fatalf("issuer counts %+v; want no revocation while sharing is off", c)
	}
	w.revokeWarning(t, string(oauth.ReasonAuthorizationRequired))
}

// P-37 (4) and P-214 (1) on the production path: the issuer refuses the
// revocation, or the saved token or grant record cannot be read, so nothing is
// sent. The failure is returned and reaches the host log as one warning that
// names the server and the reason only, no token is in any log message, and the
// grant and every token are deleted anyway.
func TestFailedRevokeIsLoggedByReason(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		breaks func(linkedWeb) error
		asked  int
		reason string
	}{
		{"refused", nil, 1, string(oauth.ReasonIssuer)},
		{"token unreadable", func(w linkedWeb) error {
			return w.store.Unset(ctx, secret.MustParse("secret://mcp/web/g1/refresh"))
		}, 0, string(secret.ReasonNotConfigured)},
		{"grant unreadable", func(w linkedWeb) error {
			_, err := w.store.Set(ctx, secret.MustParse("secret://mcp/web/grant"), secret.NewValue("not json"), secret.AnyRevision)
			return err
		}, 0, string(oauth.ReasonAuthorizationRequired)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := linkWeb(t, fakeoauth.Options{AccessTokens: []string{"tok-XYZ"}, RevokeStatus: http.StatusServiceUnavailable})
			if tc.breaks != nil {
				if err := tc.breaks(w); err != nil {
					t.Fatal(err)
				}
			}
			rev, err := w.accts.SignOut(ctx, "web")
			if want := (oauth.Revocation{Outcome: oauth.RevocationFailed, Reason: tc.reason}); err != nil || rev != want {
				t.Fatalf("sign-out = %+v, %v; want %+v and the grant deleted", rev, err, want)
			}
			if c := w.iss.Counts(); c.Revocations != tc.asked {
				t.Fatalf("issuer counts %+v; want %d revocations", c, tc.asked)
			}
			if left := w.saved(t); len(left) != 0 {
				t.Fatalf("sign-out left %v", left)
			}
			w.revokeWarning(t, tc.reason)
		})
	}
}

// The host log says a server is unlinked only when its grant is deleted, and
// otherwise gives the reason code. Either way the issuer is asked once to revoke
// it, also when the request that asked for the sign-out has ended (P-214 (8)).
func TestSignOutLogsWhatTheDeletionDid(t *testing.T) {
	const done, not = "mcp account unlinked", "mcp account not unlinked"
	for _, tc := range []struct {
		name  string
		unset error
		ended bool
		says  string
	}{
		{"store refuses", herr.New(secret.ReasonBusy, "tok-XYZ is in the store's text"), false, not},
		{"request ended", nil, true, done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := linkWeb(t, fakeoauth.Options{AccessTokens: []string{"tok-XYZ"}})
			w.pause.mu.Lock()
			w.pause.unset = tc.unset
			w.pause.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.ended {
				cancel()
			}
			rev, err := w.accts.SignOut(ctx, "web")
			if (err != nil) != (tc.says == not) || (len(w.saved(t)) != 0) != (tc.says == not) {
				t.Fatalf("sign-out = %v, and the store holds %v", err, w.saved(t))
			}
			if c := w.iss.Counts(); c.Revocations != 1 || rev != (oauth.Revocation{Outcome: oauth.RevocationAccepted}) {
				t.Fatalf("revocation = %+v and issuer counts %+v; want one revocation, accepted", rev, c)
			}
			var said []string
			for _, m := range w.logs.Messages() {
				if strings.Contains(m.Text, "tok-XYZ") {
					t.Errorf("the host log holds the store's text: %s", m.Text)
				}
				if strings.Contains(m.Text, done) || strings.Contains(m.Text, not) {
					said = append(said, m.Text)
				}
			}
			if len(said) != 1 || !strings.Contains(said[0], tc.says) || !strings.Contains(said[0], "server=web") ||
				tc.unset != nil && !strings.Contains(said[0], "reason="+string(secret.ReasonBusy)) {
				t.Fatalf("the host log says %q; want one line with %q", said, tc.says)
			}
		})
	}
}

// revokeWarning checks the host log: exactly one revocation warning, naming
// server web and one of reasons, and no issued token in any message.
func (w linkedWeb) revokeWarning(t *testing.T, reasons ...string) {
	t.Helper()
	var warned []string
	for _, m := range w.logs.Messages() {
		for _, tok := range []string{"tok-XYZ", "access-", "refresh-"} {
			if strings.Contains(m.Text, tok) {
				t.Fatalf("the host log holds a token (%q): %s", tok, m.Text)
			}
		}
		if strings.Contains(m.Text, "revocation failed") {
			warned = append(warned, m.Text)
			if m.Level != cordis.LevelWarn {
				t.Fatalf("revocation failure logged at %v; want a warning: %s", m.Level, m.Text)
			}
		}
	}
	if len(warned) != 1 {
		t.Fatalf("revocation warnings %q; want one in the host log", warned)
	}
	if !strings.Contains(warned[0], "server=web") || !slices.ContainsFunc(reasons, func(r string) bool {
		return strings.Contains(warned[0], "reason="+r)
	}) {
		t.Fatalf("revocation warning %q; want server=web and a reason of %q", warned[0], reasons)
	}
}

// P-37 (4): a link the sharing gate withdrew cannot outlive an Unlink. A
// re-link's callback has its token response and is paused before it saves;
// MCP sharing is turned off, which withdraws that callback's manager, and the
// account is unlinked; then the callback goes on. The Unlink serializes on the
// same account as the withdrawn manager, so it waits for the save and deletes
// it: nothing is left, and nothing more is sent to the issuer.
func TestUnlinkWaitsForAWithdrawnLink(t *testing.T) {
	w := linkWeb(t, fakeoauth.Options{})
	ctx := context.Background()
	eventually(t, "the linked server's tools", func() bool { full, _ := declared(t, w.svc); return slices.Contains(full, "mcp__web__echo") })
	authURL, err := w.accts.Link(ctx, "web")
	if err != nil {
		t.Fatal(err)
	}
	back, err := w.iss.Approve(authURL)
	if err != nil {
		t.Fatal(err)
	}
	reached, release := w.pause.arm()
	t.Cleanup(release)
	answered := make(chan error, 1)
	go func() {
		browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := browser.Get(back.String())
		if err == nil {
			_ = resp.Body.Close()
		}
		answered <- err
	}()
	<-reached
	before := w.iss.Counts()
	// Accounts would wait for the paused save; the server's refusal follows
	// the manager's withdrawal instead.
	w.gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: {Enabled: false, Endpoint: "127.0.0.1"}}})
	eventually(t, "the server's refusal without the issuer client", func() bool {
		s := health(t, w.root).Servers()
		return len(s) == 1 && s[0].Err != nil
	})

	unlinked := make(chan error, 1)
	go func() { unlinked <- w.accts.Unlink(ctx, "web") }()
	// The Unlink either ended, overtaking the paused save, or waits for the
	// account the paused save holds.
	eventually(t, "the unlink ended or waiting on the account", func() bool {
		if len(unlinked) > 0 {
			return true
		}
		for _, g := range goroutines() {
			if strings.Contains(g, "[sync.Mutex.Lock") && strings.Contains(g, "oauth.(*Manager).SignOut") {
				return true
			}
		}
		return false
	})
	release()
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	if err := <-unlinked; err != nil {
		t.Fatalf("unlink = %v; want the grant deleted", err)
	}
	if left := w.saved(t); len(left) != 0 {
		t.Fatalf("the withdrawn link saved %v after the unlink", left)
	}
	if after := w.iss.Counts(); after != before {
		t.Fatalf("issuer counts %+v after the pause; want %+v: nothing sent while sharing is off", after, before)
	}
}

// goroutines is the stack of every live goroutine.
func goroutines() []string {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Split(string(buf[:n]), "\n\n")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// A server without oauth never waits for the secret store: in a mixed fleet it
// answers while the store is absent, provided and withdrawn, and only the
// oauth server's account follows the store.
func TestPlainServerIgnoresTheSecretStore(t *testing.T) {
	iss := fakeoauth.New(t, fakeoauth.Options{ClientID: "dsh"})
	locked := stubmcp.HTTPOAuth(t, stubmcp.Options{}, iss.URL, iss.Valid).HTTP.URL
	plain := stubmcp.HTTP(t, stubmcp.Options{}).HTTP.URL
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: {Enabled: true, Endpoint: "127.0.0.1"}}}, nil)
	out := egress.New(egress.Config{})
	t.Cleanup(out.CloseIdleConnections)
	if _, err := sharing.Key.Provide(root, gate); err != nil {
		t.Fatal(err)
	}
	if _, err := egress.Key.Provide(root, out); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{
		"plain": {URL: plain},
		"web":   {URL: locked, OAuth: &mcp.OAuthConfig{Issuer: iss.URL, ClientID: "dsh"}}}})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	var accts *mcp.Accounts
	fb, err := root.Inject([]string{mcp.AccountsKey.Name()}, func(c *cordis.Context) error {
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
	phase := func() oauth.Phase {
		a := accts.Accounts(ctx)
		if len(a) != 1 {
			t.Fatalf("accounts %+v; want web only", a)
		}
		return a[0].Phase
	}
	answers := func(when string, want oauth.Phase) {
		t.Helper()
		eventually(t, when, func() bool {
			full, _ := declared(t, svc)
			return slices.Contains(full, "mcp__plain__echo") && phase() == want
		})
		if res := call(t, svc, &log{}, "mcp__plain__echo", `{"text":"plain"}`); res.IsError || !strings.Contains(res.Text, "plain") {
			t.Fatalf("%s: echo %+v; want the plain server to answer", when, res)
		}
	}
	answers("the store absent", oauth.Unavailable)

	dir := filepath.Join(t.TempDir(), "secrets")
	h, err := secret.Key.Provide(root, secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})))
	if err != nil {
		t.Fatal(err)
	}
	answers("the store provided", oauth.Unlinked)

	h.Dispose()
	answers("the store withdrawn", oauth.Unavailable)
}

// DH-D-CONNECT-9: a hosted connector registers an oauth server of the fleet
// from its preset, with its account in the account service, and one sentence
// naming it in the prompt; a connector named like a configured server is
// refused.
func TestHostedConnectorRegistersServerAndSentence(t *testing.T) {
	root, svc, ps := promptEnv(t)
	f, err := root.Use(mcp.Component, mcp.Config{Connectors: map[string]hosted.Config{
		"linear": {Preset: "linear"}, "notion": {Preset: "notion", Disabled: new(true)}}})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	var accts *mcp.Accounts
	fb, err := root.Inject([]string{mcp.AccountsKey.Name()}, func(c *cordis.Context) error {
		accts, err = mcp.AccountsKey.Get(c)
		return err
	})
	if err == nil {
		err = fb.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if a := accts.Accounts(context.Background()); len(a) != 1 || a[0].Server != "linear" {
		t.Fatalf("accounts %+v; want the enabled connector linear only", a)
	}
	if v := accts.Connectors(accts.Accounts(context.Background())); len(v) != 1 || v[0].Connector != "linear" || v[0].Kind != connector.Hosted {
		t.Fatalf("connector accounts %+v; want linear, hosted", v)
	}
	if s := health(t, root).Servers(); len(s) != 1 || s[0].Name != "linear" {
		t.Fatalf("servers %+v; want linear", s)
	}
	text, ok := section(t, svc, ps, mcp.SectionConnectors)
	if !ok || !strings.Contains(text, `Linear is connected as the MCP server "linear"`) || strings.Contains(text, "Notion") {
		t.Fatalf("connectors section %q, %v; want the sentence of linear only", text, ok)
	}

	f, err = root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{"linear": {URL: "https://example.com/mcp"}},
		Connectors: map[string]hosted.Config{"linear": {Preset: "linear"}}})
	if err == nil {
		err = f.Wait()
	}
	if err == nil || !strings.Contains(err.Error(), "name of a configured server") {
		t.Fatalf("a connector named like a server loaded: %v", err)
	}

	// A connector's disclosure, summary unless it says full, reaches the bridge
	// as its server's; one that is neither refuses the load.
	cfg := mcp.Config{Connectors: map[string]hosted.Config{"linear": {Preset: "linear"}, "notion": {Preset: "notion", Disclosure: "full"}}}
	if d := mcp.Disclosures(cfg); !maps.Equal(d, map[string]tools.Disclosure{"linear": tools.Deferred, "notion": tools.Full}) {
		t.Fatalf("disclosures %v; want linear deferred, notion full", d)
	}
	f, err = root.Use(mcp.Component, mcp.Config{Connectors: map[string]hosted.Config{"linear": {Preset: "linear", Disclosure: "eager"}}})
	if err == nil {
		err = f.Wait()
	}
	if !herr.Has(err, hosted.ReasonBadConfig) {
		t.Fatalf("an unknown connector disclosure = %v, want %s", err, hosted.ReasonBadConfig)
	}
}
