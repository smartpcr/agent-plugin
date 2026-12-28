package main

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	forgeui "github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/ui"
)

// forgeProbeName is the item TestForgeUIRouteTable inserts to sign in and to
// bind a session, beside bootLive's own probe.
const forgeProbeName = "host.archcheck.forge"

const forgeSession = "ses_0000000000000000000000000000f0e6"

// TestForgeUIRouteTable is M5-TC-28 (M5-C-6): on the live experimental
// composition, with stub gh and glab first on PATH, the forge panel registers
// exactly the routes of testdata/forge-ui-routes.golden, GET but for the
// worktree controls, and reading each GET route as the owner runs no gh or glab
// command outside x/forge's read list. It never requests a worktree control.
func TestForgeUIRouteTable(t *testing.T) {
	stub := stubforge.Install(t)
	stub.Script("gh", stubforge.Reply{Verb: "auth status"}, stubforge.Reply{Verb: "pr view",
		Stdout: `{"title":"Add x","state":"OPEN","isDraft":false,"reviewDecision":"","mergeable":"MERGEABLE","additions":1,"deletions":1,"statusCheckRollup":[],"closingIssuesReferences":[]}`})
	stub.UsePath(t)

	var owner auth.Service
	var sessions session.Service
	var binding *bind.Service
	probe := catalog.Item{Name: forgeProbeName, Component: cordis.Define(forgeProbeName, func(ctx *cordis.Context, _ cordis.None) (err error) {
		if owner, err = auth.Key.Get(ctx); err != nil {
			return err
		}
		if sessions, err = session.Key.Get(ctx); err != nil {
			return err
		}
		binding, err = bind.Key.Get(ctx)
		return err
	}, cordis.WithInject(auth.Key.Name(), session.Key.Name(), bind.Key.Name()))}

	composed := map[string]bool{}
	for _, s := range shipped {
		for _, n := range composedNames(t, s.name, s.bundles) {
			composed[n] = true
		}
	}
	xs := experimentalItems(builtin.Sets(), composed)
	state, _, got := bootLive(t, []catalog.Item{probe}, []string{writeLayer(t, "experimental.yml", insertLayer(append(xs, forgeProbeName)...))})
	if binding == nil {
		t.Fatal("ready, but the forge probe kept no binding service")
	}

	var lines []string
	for _, info := range got.routes.List() {
		name, err := routeOwner(state.Service, info)
		if err != nil {
			t.Fatal(err)
		}
		if name == forgeui.Name {
			lines = append(lines, info.Method+" "+info.Pattern)
		}
	}
	slices.Sort(lines)
	golden.Assert(t, "forge-ui-routes", strings.Join(lines, "\n")+"\n")
	var gets []string
	for _, l := range lines {
		method, pattern, _ := strings.Cut(l, " ")
		switch {
		case method == http.MethodGet:
			gets = append(gets, pattern)
		case method != http.MethodPost || !slices.Contains(archtest.WorktreeControls, pattern):
			t.Errorf("%s is neither a GET route nor a worktree control", l)
		}
	}
	if len(gets) == 0 {
		t.Fatal("the panel registers no GET route")
	}

	// Each provider has a change request to read, so a route that reads runs both CLIs.
	h, err := sessions.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: forgeSession, Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close(t.Context()) }()
	for _, u := range []string{"https://github.com/o/r/pull/7", "https://gitlab.com/g/p/-/merge_requests/4"} {
		if err := binding.Track(t.Context(), forgeSession, u); err != nil {
			t.Fatalf("bind %s: %v", u, err)
		}
	}

	get := signedIn(t, owner)
	for _, p := range gets {
		path := strings.ReplaceAll(p, "{sid}", forgeSession)
		if strings.Contains(path, "{") {
			t.Fatalf("GET %s: no value for its wildcard", p)
		}
		if code, body := get(got.listener.Origin() + path); code >= 400 {
			t.Errorf("GET %s answered %d: %s", path, code, body)
		}
	}
	// A refresh runs its CLIs after it answered: the log is complete once both
	// programs' reads are in it.
	ran := func(program, verb string) bool {
		return slices.ContainsFunc(stub.Calls(), func(c stubforge.Call) bool {
			return c.Program == program && strings.HasPrefix(strings.Join(c.Args, " "), verb)
		})
	}
	for end := time.Now().Add(30 * time.Second); !ran("gh", "pr view") || !ran("glab", "mr view"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no route had gh and glab read the bound change requests: %+v", stub.Calls())
		}
	}
	for _, c := range stub.Calls() {
		line := strings.Join(c.Args, " ")
		if c.Refused || !slices.ContainsFunc(archtest.CodeHostReads[c.Program], func(read string) bool {
			return line == read || strings.HasPrefix(line, read+" ")
		}) {
			t.Errorf("a GET route ran %s %s: not on x/forge's read list", c.Program, line)
		}
	}
}

// signedIn signs in as the session owner through a minted launch link and
// returns a GET with that session's cookies.
func signedIn(t *testing.T, owner auth.Service) func(url string) (int, string) {
	t.Helper()
	link, err := owner.Mint()
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(c.CloseIdleConnections)
	resp, err := c.Get(link)
	if err != nil {
		t.Fatalf("sign in: %v", err)
	}
	_ = resp.Body.Close()
	// The cookie is Secure: Go's jar would not send it to a loopback http origin.
	cookies := resp.Cookies()
	if len(cookies) == 0 {
		t.Fatalf("sign in (%d) set no cookie", resp.StatusCode)
	}
	return func(url string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range cookies {
			req.AddCookie(k)
		}
		req.Header.Set("HX-Request", "true")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", url, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
}
