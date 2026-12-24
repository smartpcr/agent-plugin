package mcp_test

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

const unlinkedText = `mcp/authorization-required: MCP server "web" needs its account linked; nothing was sent`

// callIn runs one call of name in step v.
func callIn(t *testing.T, svc tools.Service, v tools.StepView, l *log, name string) tools.Result {
	t.Helper()
	res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: l,
		Calls: []tools.CallRequest{{ID: "c1", Name: name, Arguments: `{"text":"hi"}`}}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Results[0]
}

func stepAt(t *testing.T, svc tools.Service, k scope.Key) tools.StepView {
	t.Helper()
	v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag, Scope: k})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Release)
	return v
}

// linkedEcho is linkWeb with the server's echo tool offered and answering.
func linkedEcho(t *testing.T) linkedWeb {
	t.Helper()
	w := linkWeb(t, fakeoauth.Options{})
	w.answers(t)
	return w
}

// answers waits until a call reaches the linked server.
func (w linkedWeb) answers(t *testing.T) {
	t.Helper()
	eventually(t, "the linked server's answer", func() bool { return !call(t, w.svc, &log{}, "mcp__web__echo", `{"text":"hi"}`).IsError })
}

// approve is the person's approval at authURL and the browser's return.
func (w linkedWeb) approve(t *testing.T, authURL string) {
	t.Helper()
	back, err := w.iss.Approve(authURL)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := browser.Get(back.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("the callback answered %d; want 303", resp.StatusCode)
	}
}

func scopes(t *testing.T, root *cordis.Context) (tab scope.Table) {
	t.Helper()
	g, err := root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

// P-214 (3) to (5): after sign-out a call of the server's tool is refused with
// mcp/authorization-required at resolve, in a step that still holds the tool, in
// the next step and once the tool is withdrawn. Each leaves one tool/result, asks
// for no approval and sends nothing; the server's row says the same; a link makes
// the tool work again.
func TestCallAfterSignOutSaysTheAccountNeedsLinking(t *testing.T) {
	w := linkedEcho(t)
	held := stepAt(t, w.svc, scope.Key{})
	if rev, err := w.accts.SignOut(context.Background(), "web"); err != nil || rev.Outcome != oauth.RevocationAccepted {
		t.Fatalf("sign-out = %+v, %v", rev, err)
	}
	asks, reached := w.reg.asks.Load(), w.reached.Load()
	refused := func(what string, v tools.StepView) {
		t.Helper()
		l := &log{}
		res := callIn(t, w.svc, v, l, "mcp__web__echo")
		if res.Text != unlinkedText || res.Stage != tools.StageResolve {
			t.Fatalf("%s: %+v; want %q at resolve", what, res, unlinkedText)
		}
		if l.count(event.ToolCall.Name()) != 0 || l.count(event.ToolResult.Name()) != 1 {
			t.Fatalf("%s: logged %d tool/call and %d tool/result", what, l.count(event.ToolCall.Name()), l.count(event.ToolResult.Name()))
		}
	}
	refused("the step that holds the tool", held)
	refused("the next step", stepAt(t, w.svc, scope.Key{}))
	eventually(t, "the withdrawal and the row's reason", func() bool {
		full, _ := declared(t, w.svc)
		s := health(t, w.root).Servers()
		return !slices.Contains(full, "mcp__web__echo") && len(s) == 1 && s[0].Err != nil && conn.KindOf(s[0].Err) == conn.AuthorizationRequired
	})
	if got := health(t, w.root).Servers()[0].Err.Error(); !strings.HasSuffix(got, ": mcp/authorization-required: MCP server web needs its account linked") || strings.Contains(got, "http") {
		t.Fatalf("the row reads %q", got)
	}
	refused("a step after the withdrawal", stepAt(t, w.svc, scope.Key{}))
	refused("the held step after the withdrawal", held)
	if a, r := w.reg.asks.Load(), w.reached.Load(); a != asks || r != reached {
		t.Fatalf("the refused calls asked %d times and reached the server %d times", a-asks, r-reached)
	}

	authURL, err := w.accts.Link(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	// A link that has only started gives no grant.
	refused("while the account is being linked", held)
	w.approve(t, authURL)
	w.answers(t)
}

// P-214 (5): an account that is linked here but whose token the server refuses is
// read from the server's row: it is not connected, and authorization is why.
func TestCallOfAServerThatRefusesItsToken(t *testing.T) {
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	out := egress.New(egress.Config{})
	t.Cleanup(out.CloseIdleConnections)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: {Enabled: true, Endpoint: "127.0.0.1"}}}, nil)
	if _, err := sharing.Key.Provide(root, gate); err != nil {
		t.Fatal(err)
	}
	if _, err := egress.Key.Provide(root, out); err != nil {
		t.Fatal(err)
	}
	srv := stubmcp.HTTPOAuth(t, stubmcp.Options{}, "http://127.0.0.1/", func(string) bool { return false }).HTTP.URL
	mount(t, root, mcp.Config{Servers: map[string]mcp.ServerConfig{"web": {URL: srv}}})
	eventually(t, "the refused start", func() bool { return health(t, root).Servers()[0].Status.State == fleet.Failed })
	if res := callIn(t, svc, stepAt(t, svc, scope.Key{}), &log{}, "mcp__web__echo"); res.Text != unlinkedText || res.Stage != tools.StageResolve {
		t.Fatalf("%+v; want %q at resolve", res, unlinkedText)
	}
}

// P-214 (5), the one race: a sign-out while the approval waits is refused by the
// body, before it sends, with the same code. Only then are the tool/call and the
// approval on record.
func TestSignOutWhileTheApprovalWaits(t *testing.T) {
	w := linkedEcho(t)
	v := stepAt(t, w.svc, scope.Key{})
	asks := w.reg.asks.Load()
	var reached int32
	w.reg.during = func() {
		if _, err := w.accts.SignOut(context.Background(), "web"); err != nil {
			t.Error(err)
		}
		// The withdrawal may or may not have run: either way the code is the same.
		reached = w.reached.Load()
	}
	l := &log{}
	res := callIn(t, w.svc, v, l, "mcp__web__echo")
	if res.Text != unlinkedText || res.Stage != tools.StageBody {
		t.Fatalf("%+v; want %q at body", res, unlinkedText)
	}
	for typ, want := range map[string]int{event.ToolCall.Name(): 1, approval.AskedType.Name(): 1, approval.DecidedType.Name(): 1, event.ToolResult.Name(): 1} {
		if n := l.count(typ); n != want {
			t.Errorf("logged %d %s, want %d", n, typ, want)
		}
	}
	if n := w.reg.asks.Load() - asks; n != 1 || w.reached.Load() != reached {
		t.Fatalf("asked %d times and reached the server %d times after sign-out", n, w.reached.Load()-reached)
	}
}

// P-214 (6): an agent whose restriction does not admit the tool, and a call of a
// name that is no server's, read today's answer and learn nothing of the account.
func TestSignOutIsNotToldToAnAgentThatMayNotUseTheServer(t *testing.T) {
	w := linkedEcho(t)
	tab := scopes(t, w.root)
	agent, err := tab.New(w.root, "restricted")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Restrict(agent.Ctx(), tools.Filter{Deny: []string{"mcp__web__echo"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.accts.SignOut(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the withdrawal", func() bool { full, _ := declared(t, w.svc); return !slices.Contains(full, "mcp__web__echo") })
	for _, tc := range []struct {
		k    scope.Key
		name string
		want string
	}{
		{agent.Key(), "mcp__web__echo", `tools/not-started: "mcp__web__echo" is not a registered tool`},
		{scope.Key{}, "mcp__webb__echo", `tools/not-started: "mcp__webb__echo" is not a registered tool`},
		{scope.Key{}, "web", `tools/not-started: "web" is not a registered tool`},
		{scope.Key{}, "mcp__web__echo", unlinkedText},
	} {
		if res := callIn(t, w.svc, stepAt(t, w.svc, tc.k), &log{}, tc.name); res.Text != tc.want || res.Stage != tools.StageResolve {
			t.Errorf("%s for %v: %+v; want %q", tc.name, tc.k, res, tc.want)
		}
	}
}

// P-214 (5), while the restarts go on: the last start was refused for want of
// authorization, so the server's held tool is refused at resolve although the
// account is linked here and a restart is still to come; once a start is
// admitted the tool answers.
func TestCallWhileRestartsAreRefused(t *testing.T) {
	reg := &approver{}
	root, svc := newService(t, core.Config{Approval: approval.New(approval.Config{Registry: reg})})
	bin := stubmcp.Build(t) // before the fleet, so the program is removed after its last process
	f := fleet.New(fleet.Options{Version: "test"})
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	var refuse atomic.Bool
	crash := stubmcp.Options{CrashOnce: "echo", CountFile: filepath.Join(t.TempDir(), "calls")}
	if err := f.Add(context.Background(), fleet.Entry{Name: "web", Argv: append([]string{bin}, crash.Flags()...),
		// Only a child's end restarts an entry, so a start is refused here; the
		// fleet's own test has the refusal of an HTTP server's 401.
		Prepare: func(context.Context) (sandbox.Launch, error) {
			if refuse.Load() {
				return sandbox.Launch{}, &conn.Error{Kind: conn.AuthorizationRequired, Message: "the server refused the token"}
			}
			return sandbox.Trusted("bridge test: the stub MCP server built by the test"), nil
		},
		Restart: fleet.Budget{MaxRestarts: 4, InitialDelay: time.Second},
	}); err != nil {
		t.Fatal(err)
	}
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, DeferAbove: -1, Servers: []string{"web"},
		NeedsLink: func(context.Context, string) bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	eventually(t, "the server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__web__echo") })
	refuse.Store(true)
	if res := call(t, svc, &log{}, "mcp__web__echo", `{"text":"hi"}`); res.Code != tools.Code(conn.ServerRestarted) {
		t.Fatalf("the call that ends the server: %+v", res)
	}
	eventually(t, "a refused restart", func() bool { st, _ := f.Status("web"); return st.Attempt >= 2 })
	asks, l := reg.asks.Load(), &log{}
	res := callIn(t, svc, stepAt(t, svc, scope.Key{}), l, "mcp__web__echo")
	if st, _ := f.Status("web"); st.State != fleet.Reconnecting {
		t.Fatalf("status %+v: the call was not made between two restarts", st)
	}
	if res.Text != unlinkedText || res.Stage != tools.StageResolve || l.count(event.ToolCall.Name()) != 0 || reg.asks.Load() != asks {
		t.Fatalf("%+v; want %q at resolve with no tool/call and no approval", res, unlinkedText)
	}
	refuse.Store(false)
	eventually(t, "the admitted restart's answer", func() bool { return !call(t, svc, &log{}, "mcp__web__echo", `{"text":"hi"}`).IsError })
}

// linkedFleet is a fleet of oauth servers, each with its own account linked at
// one issuer.
type linkedFleet struct {
	*fleet.Fleet
	m       *oauth.Manager
	entries map[string]fleet.Entry
	reached atomic.Int32 // requests that reached a server with a live token
}

func linkFleet(t *testing.T, o stubmcp.Options, servers ...string) *linkedFleet {
	t.Helper()
	ctx := context.Background()
	iss := fakeoauth.New(t, fakeoauth.Options{ClientID: "dsh"})
	lf := &linkedFleet{Fleet: fleet.New(fleet.Options{Version: "test"}), entries: map[string]fleet.Entry{}}
	t.Cleanup(func() { _ = lf.Close(context.Background()) })
	at := map[string]*conn.HTTP{}
	var accounts []oauth.Server
	for _, s := range servers {
		at[s] = stubmcp.HTTPOAuth(t, o, iss.URL, func(tok string) bool { lf.reached.Add(1); return iss.Valid(tok) }).HTTP
		accounts = append(accounts, oauth.Server{Name: s, Issuer: iss.URL, Resource: at[s].URL, ClientID: "dsh"})
	}
	dir := filepath.Join(t.TempDir(), "secrets")
	var err error
	if lf.m, err = oauth.New(oauth.Options{Secrets: secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})),
		Client: iss.Client(), Origin: func() string { return "http://127.0.0.1:7777" }}, accounts...); err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		authURL, err := lf.m.Link(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		back, err := iss.Approve(authURL)
		if err == nil {
			err = lf.m.Callback(ctx, s, back.Query())
		}
		if err != nil {
			t.Fatal(err)
		}
		lf.entries[s] = fleet.Entry{Name: s, HTTP: &conn.HTTP{URL: at[s].URL, Client: &http.Client{Transport: lf.m.Transport(s, at[s].Client.Transport)}}}
		if err := lf.Add(ctx, lf.entries[s]); err != nil {
			t.Fatal(err)
		}
	}
	return lf
}

// signOut signs server's account out and starts the server again without it, as
// the component does: the start is refused and the tools are withdrawn.
func (lf *linkedFleet) signOut(t *testing.T, server string) {
	t.Helper()
	ctx := context.Background()
	if rev, err := lf.m.SignOut(ctx, server); err != nil || rev.Outcome != oauth.RevocationAccepted {
		t.Fatalf("sign-out of %s: %+v, %v", server, rev, err)
	}
	if err := lf.Remove(ctx, server); err != nil {
		t.Fatal(err)
	}
	if err := lf.Add(ctx, lf.entries[server]); conn.KindOf(err) != conn.AuthorizationRequired {
		t.Fatalf("%s started without its account: %v", server, err)
	}
}

// P-214 (5): which server a missed name is of. A name the bridge published stays
// its server's after the withdrawal, cut names included, whichever other accounts
// are linked. After a restart nothing was published, and a name is only a
// configured server's whose whole prefix lies in the part of the name that was not
// cut: a server of 45 characters is not told from another, and one of 44 is.
// Every answer comes at resolve, with no tool/call, no approval and no request.
func TestMissedNameIsNeverAnotherServers(t *testing.T) {
	a, tool := strings.Repeat("a", 45), strings.Repeat("t", 60)
	b, c, l := a+"_b", strings.Repeat("c", 44), strings.Repeat("l", 64)
	reg := &approver{}
	root, svc := newService(t, core.Config{Approval: approval.New(approval.Config{Registry: reg})})
	lf := linkFleet(t, stubmcp.Options{Named: []string{tool}}, a, b, c, l)
	mount := func(servers ...string) *mcp.Bridge {
		t.Helper()
		b, err := mcp.New(mcp.Options{Fleet: lf.Fleet, Tools: svc, Scope: root, DeferAbove: -1, Servers: servers, NeedsLink: lf.m.NeedsLink})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	expect := func(when, server, raw, want string) {
		t.Helper()
		name, lg := mcp.ToolName(server, raw), &log{}
		asks, reached := reg.asks.Load(), lf.reached.Load()
		res := callIn(t, svc, stepAt(t, svc, scope.Key{}), lg, name)
		code, text := tools.CodeNotStarted, "is not a registered tool"
		if want != "" {
			code, text = "mcp/authorization-required", `MCP server "`+want+`" needs`
		}
		if res.Code != code || !strings.Contains(res.Text, text) || res.Stage != tools.StageResolve {
			t.Errorf("%s: %s of %s reads %q at %s; want server %q at resolve", when, name, server, res.Text, res.Stage, want)
		}
		if n, r := lg.count(event.ToolCall.Name()), lg.count(event.ToolResult.Name()); n != 0 || r != 1 {
			t.Errorf("%s: %s logged %d tool/call and %d tool/result; want 0 and 1", when, name, n, r)
		}
		if n, r := reg.asks.Load()-asks, lf.reached.Load()-reached; n != 0 || r != 0 {
			t.Errorf("%s: %s asked %d times and made %d requests", when, name, n, r)
		}
	}
	offered := func(n int) func() bool {
		return func() bool { full, _ := declared(t, svc); return len(full) == n }
	}

	live := mount(a, b, c, l)
	eventually(t, "the four servers' tools", offered(8))
	lf.signOut(t, b)
	lf.signOut(t, l)
	eventually(t, "the withdrawal of B and L", offered(4))
	expect("A linked", b, tool, b)
	expect("A linked", l, tool, l)
	if res := callIn(t, svc, stepAt(t, svc, scope.Key{}), &log{}, mcp.ToolName(a, tool)); res.IsError {
		t.Errorf("a call of A, still linked: %+v", res)
	}
	expect("A linked, never published", l, "other", "")
	lf.signOut(t, a)
	eventually(t, "the withdrawal of A", offered(2))
	for _, s := range []string{a, b, l} {
		expect("all signed out", s, tool, s)
	}

	// After a restart the names are not on record.
	live.Close()
	lf.signOut(t, c)
	again := mount(a, b, c, l)
	expect("restarted", a, tool, "")
	expect("restarted", b, tool, "")
	expect("restarted", l, tool, "")
	expect("restarted", c, tool, c)
	expect("restarted, not cut", a, "echo", a)
	expect("restarted, not cut", b, "echo", b)
	expect("restarted, a replaced character", c, "e.o", c)
	again.Close()

	// B and L left the configuration: their names are not given to A.
	t.Cleanup(mount(a, c).Close)
	expect("reconfigured", b, tool, "")
	expect("reconfigured", b, "echo", "")
	expect("reconfigured", l, tool, "")
	expect("reconfigured", c, tool, c)
}
