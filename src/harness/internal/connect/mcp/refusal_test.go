package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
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

// P-214 (5): which server a missed name is of. A name the bridge published stays
// its server's after the withdrawal, cut names included. After a restart nothing
// was published, and a name is only a configured server's whose whole prefix lies
// in the part of the name that was not cut: a server of 45 characters is not told
// from another, and one of 44 is.
func TestMissedNameIsNeverAnotherServers(t *testing.T) {
	a, tool := strings.Repeat("a", 45), strings.Repeat("t", 60)
	b, c, l := a+"_b", strings.Repeat("c", 44), strings.Repeat("l", 64)
	ctx := context.Background()
	root, svc := newService(t)
	f := fleet.New(fleet.Options{Version: "test"})
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	unlinked := map[string]bool{}
	mount := func(servers ...string) *mcp.Bridge {
		t.Helper()
		b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, DeferAbove: -1, Servers: servers,
			NeedsLink: func(_ context.Context, s string) bool { return unlinked[s] }})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	expect := func(when, server, raw, want string) {
		t.Helper()
		name := mcp.ToolName(server, raw)
		res := callIn(t, svc, stepAt(t, svc, scope.Key{}), &log{}, name)
		code, text := tools.CodeNotStarted, "is not a registered tool"
		if want != "" {
			code, text = "mcp/authorization-required", `MCP server "`+want+`" needs`
		}
		if res.Code != code || !strings.Contains(res.Text, text) {
			t.Errorf("%s: %s of %s reads %q; want server %q", when, name, server, res.Text, want)
		}
	}

	live := mount(a, b, l)
	for _, s := range []string{a, b, l} {
		hs := httptest.NewServer(stubmcp.New(stubmcp.Options{Named: []string{tool}}).HTTPHandler())
		t.Cleanup(hs.Close)
		if err := f.Add(ctx, fleet.Entry{Name: s, HTTP: &conn.HTTP{URL: hs.URL, Client: hs.Client()}}); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the three servers' tools", func() bool { full, _ := declared(t, svc); return len(full) == 6 })
	unlinked[a] = true
	for _, s := range []string{b, l} {
		if res := callIn(t, svc, stepAt(t, svc, scope.Key{}), &log{}, mcp.ToolName(s, tool)); res.IsError {
			t.Errorf("a call of %s while %s is signed out: %+v", s, a, res)
		}
	}
	expect("held", a, tool, a)
	for _, s := range []string{a, b, l} {
		if err := f.Remove(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the withdrawal", func() bool { full, _ := declared(t, svc); return len(full) == 0 })
	expect("withdrawn", a, tool, a)
	expect("withdrawn, another server's account", b, tool, "")
	unlinked[b], unlinked[c], unlinked[l] = true, true, true
	expect("withdrawn", b, tool, b)
	expect("withdrawn", l, tool, l)
	expect("withdrawn, never published", l, "other", "")

	// After a restart the names are not on record.
	live.Close()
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
