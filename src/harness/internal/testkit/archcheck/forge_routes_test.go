package main

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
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
// exactly the routes of testdata/forge-ui-routes.golden: GET lines and rule 5's
// closed list. Reading each GET route as the owner and pressing refresh once runs
// no gh or glab command outside x/forge's read list. It requests no other line.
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
		if method == http.MethodGet {
			gets = append(gets, pattern)
		} else if !slices.Contains(archtest.PanelControls, archtest.Control{Method: method, Path: pattern}) {
			t.Errorf("%s is neither a GET route nor on rule 5's list", l)
		}
		if strings.HasPrefix(pattern, "/x/forge/") {
			t.Errorf("%s is a working name of the plan, not a path of the panel", l)
		}
	}
	for _, c := range archtest.PanelControls {
		if !slices.Contains(lines, c.Method+" "+c.Path) {
			t.Errorf("rule 5 lists %s %s, which the panel does not register", c.Method, c.Path)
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

	send := signedIn(t, owner, got.listener.Origin())
	var panel string
	for _, p := range gets {
		path := strings.ReplaceAll(p, "{sid}", forgeSession)
		if strings.Contains(path, "{") {
			t.Fatalf("GET %s: no value for its wildcard", p)
		}
		code, body := send(http.MethodGet, path, nil)
		if code >= 400 {
			t.Errorf("GET %s answered %d: %s", path, code, body)
		}
		if p == "/sessions/{sid}/forge" {
			panel = body
		}
	}
	refresh := "/sessions/" + forgeSession + "/forge/refresh"
	form := regexp.MustCompile(`<form[^>]* action="` + regexp.QuoteMeta(refresh) + `"[^>]*><input type="hidden" name="_token" value="([^"]+)">`).FindStringSubmatch(panel)
	if form == nil {
		t.Fatalf("the panel holds no refresh form with a token:\n%s", panel)
	}
	if code, body := send(http.MethodPost, refresh, url.Values{"_token": {html.UnescapeString(form[1])}}); code != http.StatusNoContent {
		t.Fatalf("POST %s answered %d: %s", refresh, code, body)
	}
	// The press runs its CLIs after it answered: the log is complete once both
	// programs' reads are in it.
	bound := map[string]string{"gh": "pr view https://github.com/o/r/pull/7 --json ", "glab": "mr view 4 -R https://gitlab.com/g/p -F json"}
	viewed := func(c stubforge.Call) bool {
		return strings.HasPrefix(strings.Join(c.Args, " "), bound[c.Program])
	}
	ran := func(program string) bool {
		return slices.ContainsFunc(stub.Calls(), func(c stubforge.Call) bool { return c.Program == program && viewed(c) })
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool { return ran("gh") && ran("glab") }); err != nil {
		t.Fatalf("the press had gh and glab not read the bound change requests: %v: %+v", err, stub.Calls())
	}
	for _, c := range stub.Calls() {
		line := strings.Join(c.Args, " ")
		if c.Refused || !slices.ContainsFunc(archtest.CodeHostReads[c.Program], func(read string) bool {
			return line == read || strings.HasPrefix(line, read+" ")
		}) {
			t.Errorf("the panel ran %s %s: not on x/forge's read list", c.Program, line)
		}
		if len(c.Args) > 1 && c.Args[1] == "view" && !viewed(c) {
			t.Errorf("the panel ran %s %s: not a view of a bound change request", c.Program, line)
		}
	}
}

// signedIn signs in as the session owner through a minted launch link and
// returns a request of a path on origin with that session's cookies; form is the
// body of a method other than GET.
func signedIn(t *testing.T, owner auth.Service, origin string) func(method, path string, form url.Values) (int, string) {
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
	return func(method, path string, form url.Values) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, origin+path, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
		}
		for _, k := range cookies {
			req.AddCookie(k)
		}
		req.Header.Set("HX-Request", "true")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
}
