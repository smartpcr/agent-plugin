package sessionshare_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

// sessions resolves s1 and s2, each in no workspace; any other session is unknown.
type sessions struct{}

func (sessions) Resolve(_ context.Context, f access.From, v string) ([]access.Resource, error) {
	if f.Kind() == access.FromSession && (v == "s1" || v == "s2") {
		return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
	}
	return nil, access.ErrUnknown
}

// rig is the composed web host (listener, access, route table, cookie sign-in)
// over a home database, with x.session-share loaded and a stand-in follow
// stream: a Stream route whose action is session.follow and which, like
// host/stream's (its lifetime), stays open until its request or its peer ends.
type rig struct {
	root   *cordis.Context
	fiber  *cordis.Fiber
	db     kv.DB
	origin string
	signIn auth.Service
	client *http.Client
	owner  *http.Cookie
	token  string
}

// must is v, or a panic that fails the test on err.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigOn(t, listen.Config{})
}

// newRigOn is newRig with the listener of cfg, on a free port.
func newRigOn(t *testing.T, cfg listen.Config) *rig {
	t.Helper()
	cfg.Port = new(uint16(0))
	h := &rig{root: cordis.New(), db: openDB(t)}
	r := h.root
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	must(kv.DBKey.Provide(r, h.db))
	for _, c := range []struct {
		c   *cordis.Component
		cfg any
	}{
		{listen.Component, cfg},
		{access.Component, cordis.None{}},
		{web.Component, web.Config{}},
		{auth.Component, auth.Config{}},
	} {
		if err := must(r.Use(c.c, c.cfg)).Wait(); err != nil {
			t.Fatal(err)
		}
	}
	probe := must(r.Apply("probe", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		routes, err := web.Key.Get(ctx)
		if err != nil {
			return err
		}
		if h.signIn, err = auth.Key.Get(ctx); err != nil {
			return err
		}
		h.origin = l.Origin()
		routes.SetResolver(sessions{})
		if err := l.Mount(ctx, listen.Mount{Prefix: "/probe", Serve: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := listen.PeerFrom(r.Context())
			_, _ = io.WriteString(w, p.FormToken())
		})}); err != nil {
			return err
		}
		_, err = routes.Handle(ctx, web.Route{Name: sessionshare.OpSessionFollow, Method: http.MethodGet, Pattern: "/test/sessions/{sid}/follow",
			Kind: web.Stream, Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
				return web.Hijack(func(w http.ResponseWriter) {
					_, _ = io.WriteString(w, "open\n")
					w.(http.Flusher).Flush()
					select {
					case <-rq.Context().Done():
					case <-rq.Peer().Context().Done():
					}
				})
			}})
		return err
	}, listen.Key.Name(), web.Key.Name(), auth.Key.Name()))
	if err := probe.Wait(); err != nil {
		t.Fatal(err)
	}
	h.load(t)
	h.client = &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(h.client.CloseIdleConnections)
	resp := h.do(t, http.MethodGet, must(h.signIn.Mint()), nil, nil)
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.CookieName(h.origin) {
			h.owner = &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	if h.owner == nil {
		t.Fatalf("owner sign-in: %d set no cookie", resp.StatusCode)
	}
	h.token = string(h.read(t, h.do(t, http.MethodGet, h.origin+"/probe", h.owner, nil)))
	return h
}

// load mounts x.session-share.
func (h *rig) load(t *testing.T) {
	t.Helper()
	h.fiber = must(h.root.Use(sessionshare.Component, sessionshare.Config{}))
	if err := h.fiber.Wait(); err != nil {
		t.Fatal(err)
	}
}

// do sends one request with cookie (nil for none); a non-nil form is a
// same-origin url-encoded body.
func (h *rig) do(t *testing.T, method, u string, cookie *http.Cookie, form url.Values) *http.Response {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := must(http.NewRequest(method, u, body))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", h.origin)
	}
	req.Header.Set("Accept", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return must(h.client.Do(req))
}

func (h *rig) read(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	return must(io.ReadAll(resp.Body))
}

func (h *rig) status(t *testing.T, method, path string, cookie *http.Cookie, form url.Values) int {
	t.Helper()
	resp := h.do(t, method, h.origin+path, cookie, form)
	resp.Body.Close()
	return resp.StatusCode
}

// share creates a share of sid as the owner and answers it and its link.
func (h *rig) share(t *testing.T, sid, requestID string) (sessionshare.Share, string) {
	t.Helper()
	resp := h.do(t, http.MethodPost, h.origin+"/sessions/"+sid+"/shares", h.owner,
		url.Values{web.TokenField: {h.token}, "label": {"colleague"}, "lifetime": {"60"}, "acknowledged": {"true"}, "requestId": {requestID}})
	b := h.read(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("share.create: %d %s", resp.StatusCode, b)
	}
	var c sessionshare.Created
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c.Share, c.Invite
}

// join redeems link as a browser with no cookie and answers the viewer cookie.
func (h *rig) join(t *testing.T, link string) *http.Cookie {
	t.Helper()
	resp := h.do(t, http.MethodGet, link, nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("join: %d, want 303", resp.StatusCode)
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("join headers: %v, want no-store and no-referrer", resp.Header)
	}
	want := auth.CookieName(h.origin) + "-" + sessionshare.PrincipalKind
	for _, ck := range resp.Cookies() {
		if ck.Name == want && ck.HttpOnly && ck.SameSite == http.SameSiteStrictMode {
			return &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	t.Fatalf("join set no HttpOnly, SameSite=Strict %s cookie: %v", want, resp.Header.Values("Set-Cookie"))
	return nil
}

// follow opens the stand-in follow stream as cookie and answers its body once
// the stream is open.
func (h *rig) follow(t *testing.T, sid string, cookie *http.Cookie) io.ReadCloser {
	t.Helper()
	resp := h.do(t, http.MethodGet, h.origin+"/test/sessions/"+sid+"/follow", cookie, nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("follow %s: %d", sid, resp.StatusCode)
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "open\n" {
		t.Fatalf("follow %s: %q, %v", sid, line, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp.Body
}

// closes waits for an open stream to end. The reader goroutine is released by
// closing the body and joined in cleanup, whether or not the stream ended.
func closes(t *testing.T, body io.ReadCloser) {
	t.Helper()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, body); close(done) }()
	t.Cleanup(func() {
		body.Close()
		<-done
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the viewer's open stream did not close when its share ended")
	}
}

// DH-T-XSHARE-1/-2/-3 over the composed host: the invitation admits one browser
// as the share-viewer of one session; it may follow that session and read the
// share's status, and nothing of the owner's; stopping the share closes its open
// stream and deletes its browser session.
func TestShareJoinViewAndStopOverTheHost(t *testing.T) {
	h := newRig(t)
	if got := h.status(t, http.MethodPost, "/sessions/s1/shares", h.owner,
		url.Values{web.TokenField: {h.token}, "lifetime": {"60"}, "requestId": {"r0"}}); got != http.StatusUnprocessableEntity {
		t.Fatalf("share.create without the acknowledgement: %d, want 422", got)
	}
	sh, link := h.share(t, "s1", "r1")
	viewer := h.join(t, link)

	for _, link := range []string{link, h.origin + sessionshare.JoinPath + "?invite=forged", h.origin + sessionshare.JoinPath} {
		resp := h.do(t, http.MethodGet, link, nil, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || len(resp.Cookies()) != 0 {
			t.Fatalf("join %q again: %d with cookies %v, want 404 and none", link, resp.StatusCode, resp.Cookies())
		}
	}

	if got := h.status(t, http.MethodGet, "/sessions/s1/share/status", viewer, nil); got != http.StatusOK {
		t.Fatalf("viewer share.status on its session: %d", got)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/sessions/s2/share/status"},
		{http.MethodGet, "/sessions/s1/share"},
		{http.MethodGet, "/shares"},
		{http.MethodPost, "/sessions/s1/shares"},
		{http.MethodDelete, "/sessions/s1/shares/" + string(sh.ID)},
		{http.MethodDelete, "/shares"},
		{http.MethodGet, "/test/sessions/s2/follow"},
	} {
		if got := h.status(t, c.method, c.path, viewer, url.Values{"lifetime": {"60"}, "requestId": {"v"}, "acknowledged": {"true"}}); got != http.StatusForbidden {
			t.Errorf("viewer %s %s: %d, want 403", c.method, c.path, got)
		}
	}
	stream := h.follow(t, "s1", viewer)

	if got := h.status(t, http.MethodDelete, "/sessions/s1/shares/"+string(sh.ID), h.owner, url.Values{web.TokenField: {h.token}}); got != http.StatusNoContent {
		t.Fatalf("share.stop: %d", got)
	}
	closes(t, stream)
	if got := h.status(t, http.MethodGet, "/sessions/s1/share/status", viewer, nil); got != http.StatusUnauthorized {
		t.Fatalf("viewer after the stop: %d, want 401 (its browser session deleted)", got)
	}
	if n := must(h.signIn.SignOutPrincipals(bg, sessionshare.PrincipalKind, "")); n != 0 {
		t.Fatalf("%d share-viewer browser sessions remain after the stop", n)
	}
	if got := h.status(t, http.MethodGet, "/sessions/s1/share/status", h.owner, nil); got != http.StatusOK {
		t.Fatalf("owner share.status: %d", got)
	}
}

// In local mode the create form says that the link works on this machine only, or
// through a forward the operator set up; on a listener other machines reach it
// does not (x-liveshare-webworker.md sec. 6.2, "Transport").
func TestPanelSaysWhenTheLinkIsLocal(t *testing.T) {
	form := regexp.MustCompile(`(?s)<form class="share-create".*?</form>`)
	for name, c := range map[string]struct {
		cfg   listen.Config
		local bool
	}{
		"local":  {listen.Config{}, true},
		"remote": {listen.Config{TrustedHosts: []string{"dsh.example"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRigOn(t, c.cfg)
			var p map[string]any
			if err := json.Unmarshal(h.read(t, h.do(t, http.MethodGet, h.origin+"/sessions/s1/share", h.owner, nil)), &p); err != nil {
				t.Fatal(err)
			}
			if p["local"] != c.local {
				t.Errorf("the panel's JSON says local %v, want %v", p["local"], c.local)
			}
			for lang, text := range map[string]string{"en": "or through a forward you set up", "zh": "或通过你设置的转发使用"} {
				req := must(http.NewRequest(http.MethodGet, h.origin+"/sessions/s1/share", nil))
				req.Header.Set("Accept", "text/html")
				req.Header.Set("Accept-Language", lang)
				req.AddCookie(h.owner)
				got := form.FindString(string(h.read(t, must(h.client.Do(req)))))
				if got == "" {
					t.Fatalf("%s: the panel has no create form", lang)
				}
				if strings.Contains(got, `id="share-local"`) != c.local || strings.Contains(got, text) != c.local {
					t.Errorf("%s: the form carries the local notice: want %v\n%s", lang, c.local, got)
				}
			}
		})
	}
}

// Unloading x.session-share ends every share as unloaded, closing its stream
// and browser session; loading it again signs out a viewer session a previous
// run left behind.
func TestUnloadEndsSharesAndLoadSignsOutLeftoverViewers(t *testing.T) {
	h := newRig(t)
	sh, link := h.share(t, "s1", "r1")
	viewer := h.join(t, link)
	stream := h.follow(t, "s1", viewer)

	h.fiber.Dispose()
	closes(t, stream)
	if got := h.status(t, http.MethodGet, "/test/sessions/s1/follow", viewer, nil); got != http.StatusUnauthorized {
		t.Fatalf("viewer after unload: %d, want 401", got)
	}

	left, err := h.signIn.Issue(bg, sh.Principal(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h.load(t)
	if got := h.status(t, http.MethodGet, "/sessions/s1/share/status", &http.Cookie{Name: left.Name, Value: left.Value}, nil); got != http.StatusUnauthorized {
		t.Fatalf("a viewer session left by a previous run: %d after load, want 401", got)
	}
	reg := must(sessionshare.New(bg, h.db, sessionshare.Options{Origin: h.origin}))
	rows := must(reg.Audit(bg))
	if len(rows) != 1 || rows[0].Share != sh.ID || rows[0].Reason != sessionshare.Unloaded {
		t.Fatalf("audit after unload: %+v, want share %s ended %q", rows, sh.ID, sessionshare.Unloaded)
	}
}

// The header wiring follows ui.shell, whenever it loads: a shell provided after
// x.session-share gets the owner's Share action and, on a create, a refresh;
// once the shell goes, nothing is left contributed to it.
func TestHeaderFollowsAShellThatLoadsAfterSharing(t *testing.T) {
	h := newRig(t)
	sh := shell.New()
	if err := sh.Declare(h.root, shell.Region{Name: shell.RegionHeader, Kind: shell.List}); err != nil {
		t.Fatal(err)
	}
	handle := must(shell.Key.Provide(h.root, sh))
	owner := ui.Req{Lang: "en", Principal: ui.Principal{Kind: access.OwnerPrincipal().Kind, ID: access.OwnerPrincipal().ID}}
	header := func() string {
		return sh.RenderRegion(bg, owner, shell.RegionHeader, shell.Scope{Session: "s1"}, ui.SafeHTML{}).String()
	}
	// A contribution joining or leaving bumps the shell: wait on that signal.
	await := func(cond func(string) bool, what string) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			changed := sh.Changed()
			got := header()
			if cond(got) {
				return
			}
			select {
			case <-changed:
			case <-timeout:
				t.Fatalf("%s: %q", what, got)
			}
		}
	}
	await(func(s string) bool { return strings.Contains(s, `id="share-action"`) }, "a shell loaded after sharing has no Share action in its header")
	epoch := sh.Epoch()
	sharedSh, _ := h.share(t, "s1", "late-shell")
	if sh.Epoch() == epoch {
		t.Errorf("a create did not refresh the late shell's open pages")
	}
	if got := header(); !strings.Contains(got, `data-share="`+string(sharedSh.ID)+`"`) {
		t.Fatalf("the late shell's header does not draw share %s: %q", sharedSh.ID, got)
	}
	handle.Dispose()
	await(func(s string) bool { return !strings.Contains(s, "share-") }, "the share header stays contributed to a shell that unloaded")
}

// twoSessions lists s1 and s2 in one workspace.
type twoSessions struct{}

func (twoSessions) ListByProject(context.Context, query.ListOptions) (query.Listing, error) {
	g := query.Group{Workspace: workspace.Workspace{ID: "w1", Path: "/src/alpha", Title: "alpha"}}
	for _, id := range []string{"s1", "s2"} {
		g.Sessions = append(g.Sessions, query.Entry{ID: session.ID(id), Workspace: "w1", Events: 1, Summary: views.ListSummary{Preview: "work on " + id}})
	}
	return query.Listing{Groups: []query.Group{g}}, nil
}

// P-42 (1): the owner's session list marks the shared session's row and no
// other, for a share of this host or of another process on the home, whether
// the list loads before or after sharing; nothing else in the list changes, and
// a list with no live share, or after x.session-share unloads, is as before.
func TestSharedSessionIsMarkedInTheSessionList(t *testing.T) {
	h := newRig(t)
	sh := shell.New()
	if err := sh.Declare(h.root, shell.Region{Name: shell.RegionHeader, Kind: shell.List}); err != nil {
		t.Fatal(err)
	}
	must(shell.Key.Provide(h.root, sh))
	marks := must(nav.DeclareMarks(h.root, sh))
	n := nav.New(nav.Deps{
		Sessions:  func() (nav.Lister, bool) { return twoSessions{}, true },
		Access:    func() (access.Service, bool) { return access.NewService(nil), true },
		RequestID: func() string { return "req" },
		Marks:     marks,
	})
	must(nav.Key.Provide(h.root, n))
	list := func(p access.Principal) string {
		t.Helper()
		return must(n.Render(bg, ui.Req{Lang: "en", Principal: ui.Principal{Kind: p.Kind, ID: p.ID}, FormToken: "form"}, shell.Scope{}, ui.SafeHTML{})).String()
	}
	owner := access.OwnerPrincipal()
	contributed := func() bool {
		for _, c := range sh.Contributions() {
			if c.Region == nav.RegionMark {
				return true
			}
		}
		return false
	}
	await := func(want bool) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			changed := sh.Changed()
			if contributed() == want {
				return
			}
			select {
			case <-changed:
			case <-timeout:
				t.Fatalf("the mark's contribution: want %v", want)
			}
		}
	}
	await(true)
	bare := list(owner)
	if strings.Contains(bare, "nav-marks") || strings.Contains(bare, "share-mark") {
		t.Fatalf("the list is marked with no share: %s", bare)
	}

	share, _ := h.share(t, "s1", "mark")
	marked := list(owner)
	golden.Assert(t, "nav_share_mark", marked+"\n")
	const mark = ` <span class="nav-marks"><span class="share-mark" data-share-mark="s1">Shared read-only</span></span>`
	if strings.Count(marked, mark) != 1 || strings.Replace(marked, mark, "", 1) != bare {
		t.Errorf("sharing s1 changed more than its row's mark:\n%s", marked)
	}
	// A viewer gets no list row to mark; were it drawn one, it carries no mark.
	v := share.Principal()
	if got := sh.RenderRegion(bg, ui.Req{Lang: "en", Principal: ui.Principal{Kind: v.Kind, ID: v.ID}}, nav.RegionMark, shell.Scope{Session: "s1"}, ui.SafeHTML{}); !got.IsZero() {
		t.Errorf("a viewer's row is marked: %s", got)
	}

	// Another host process on this home shares s2.
	other := must(sessionshare.New(bg, h.db, sessionshare.Options{Origin: "http://127.0.0.1:1"}))
	if _, _, err := other.Create(bg, ownerPeer, sessionshare.CreateRequest{Session: "s2", Lifetime: time.Hour, Acknowledged: true}); err != nil {
		t.Fatal(err)
	}
	if got := h.status(t, http.MethodDelete, "/sessions/s1/shares/"+string(share.ID), h.owner, url.Values{web.TokenField: {h.token}}); got >= 300 {
		t.Fatalf("share.stop: %d", got)
	}
	if got := list(owner); strings.Contains(got, `data-share-mark="s1"`) || !strings.Contains(got, `data-share-mark="s2"`) {
		t.Errorf("after s1's share stopped and another process shared s2, the marks are wrong:\n%s", got)
	}
	h.fiber.Dispose()
	await(false)
	if got := list(owner); got != bare {
		t.Errorf("the list keeps a mark after x.session-share unloaded:\n%s", got)
	}
	_ = other.Close(bg)
}
