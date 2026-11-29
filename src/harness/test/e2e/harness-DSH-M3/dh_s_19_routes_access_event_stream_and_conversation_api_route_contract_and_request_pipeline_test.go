//go:build e2e

package e2e

// Step definitions of
// dh_s_19_routes_access_event_stream_and_conversation_api_route_contract_and_request_pipeline.feature:
// the host.web route contract and request pipeline (DH-T-API-1..3). Proofs:
// in-process tables on httptest recorders (TC-01a, TC-02a), the committed
// host/web/testdata/csp.golden (TC-02g), the host's own listener on 127.0.0.1:0
// with an embedded SQLite home for host.auth (TC-02s, TC-01s), and archtest rule 3
// parsed over the module tree and a seeded t.TempDir tree (TC-10s). Nothing is
// skipped: a refused loopback bind or a missing fixture fails the scenario.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	rcpOrigin = "http://127.0.0.1:8080"
	rcpModule = "github.com/smartpcr/agent-plugin/src/harness"
)

var rcpBG = context.Background()

// rcpOuterT is the test running the suite; scenario temp dirs come from it.
var rcpOuterT *testing.T

// rcpPeer is an owner peer whose form token is "form-<id>".
type rcpPeer string

func (p rcpPeer) ID() string                { return string(p) }
func (rcpPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (rcpPeer) Context() context.Context    { return context.Background() }
func (p rcpPeer) FormToken() string         { return "form-" + string(p) }

// rcpGuest is an admitted peer whose principal is not the owner, so an Owner
// route's access decision denies it.
type rcpGuest string

func (g rcpGuest) ID() string { return string(g) }
func (g rcpGuest) Principal() access.Principal {
	return access.Principal{Kind: "guest", ID: string(g)}
}
func (rcpGuest) Context() context.Context { return context.Background() }
func (g rcpGuest) FormToken() string      { return "form-" + string(g) }

// rcpPeerHeader selects the in-process peer of one request: absent is owner p1,
// rcpAsGuest the non-owner guest g1, rcpAsNobody no peer at all.
const (
	rcpPeerHeader = "X-Rcp-Peer"
	rcpAsGuest    = "guest"
	rcpAsNobody   = "nobody"
)

type rcpAnswer struct {
	status  int
	header  http.Header
	problem web.Problem
	decoded error
}

type rcpState struct {
	cleanups []func()
	root     *cordis.Context

	// in-process table
	routes *web.Routes
	before []web.Info
	decls  []web.Route
	errs   map[string]error
	calls  atomic.Int32

	answers []rcpAnswer
	// forged requests the access rule would also deny, and the guest's own-token
	// control that proves it does
	deniable []rcpAnswer
	control  rcpAnswer

	// loopback host
	origin string
	client *http.Client

	// golden
	page *httptest.ResponseRecorder

	// M2 groups
	authSvc   auth.Service
	asset     *http.Response
	assetBody []byte
	assetETag string
	revalid   int
	hashed    []rcpHashedAsset
	signIn    *http.Response
	cookie    *http.Cookie
	signOut   int
	signOutNo int

	// archtest
	modRoot string
	real    []string
	seeded  []string
	seedErr error
}

func (s *rcpState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

func (s *rcpState) tempDir() (string, error) {
	if rcpOuterT == nil {
		return "", errors.New("no outer test to own a temp dir")
	}
	return rcpOuterT.TempDir(), nil
}

func (s *rcpState) cordisRoot() *cordis.Context {
	if s.root == nil {
		s.root = cordis.New()
		s.root.Loggers().ClearExporters()
	}
	return s.root
}

// apply runs body as a fiber of the root and waits for it; the fiber is disposed
// at scenario end.
func (s *rcpState) apply(name string, body func(ctx *cordis.Context) error, inject ...string) (*cordis.Fiber, error) {
	f, err := s.cordisRoot().Apply(name, body, inject...)
	if err != nil {
		return nil, err
	}
	s.cleanups = append(s.cleanups, f.Dispose)
	return f, f.Wait()
}

func (s *rcpState) use(c *cordis.Component, cfg any) error {
	f, err := s.cordisRoot().Use(c, cfg)
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, f.Dispose)
	return f.Wait()
}

func (s *rcpState) handle(name string, decls ...web.Route) error {
	_, err := s.apply(name, func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx, decls...)
		return err
	})
	return err
}

func rcpOK(*web.Request) web.Response { return web.Bytes("text/plain", strings.NewReader("ok")) }

// inProcess is a table at rcpOrigin whose requests come from owner peer p1 unless
// rcpPeerHeader names the guest g1 or no peer.
func (s *rcpState) inProcess() {
	s.routes = web.New(web.Config{}, web.Options{
		Origin: func() string { return rcpOrigin },
		Peer: func(req *http.Request) (listen.Peer, bool) {
			switch req.Header.Get(rcpPeerHeader) {
			case rcpAsGuest:
				return rcpGuest("g1"), true
			case rcpAsNobody:
				return nil, false
			}
			return rcpPeer("p1"), true
		},
	})
}

func rcpRecord(routes *web.Routes, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

func rcpDecode(status int, h http.Header, body []byte) rcpAnswer {
	a := rcpAnswer{status: status, header: h}
	if ct := h.Get("Content-Type"); ct != web.MediaProblem {
		a.decoded = fmt.Errorf("content type %q, want %s (body %q)", ct, web.MediaProblem, body)
		return a
	}
	a.decoded = json.Unmarshal(body, &a.problem)
	return a
}

func (a rcpAnswer) check(status int, code string) error {
	if a.decoded != nil {
		return a.decoded
	}
	if a.status != status || a.problem.Status != status || a.problem.Code != code {
		return fmt.Errorf("answer %d %+v, want %d %s", a.status, a.problem, status, code)
	}
	if a.problem.RequestID == "" || a.problem.RequestID != a.header.Get(web.HeaderRequestID) {
		return fmt.Errorf("problem request id %q, %s header %q", a.problem.RequestID, web.HeaderRequestID, a.header.Get(web.HeaderRequestID))
	}
	return nil
}

// ---------------------------------------------------------------- TC-01a

func (s *rcpState) givenTableWith(name string) error {
	s.inProcess()
	if err := s.handle("routes "+name, web.Route{Name: name, Method: http.MethodGet, Pattern: "/ok",
		Access: access.Owner(), Kind: web.Page, Handle: rcpOK}); err != nil {
		return err
	}
	s.before = s.routes.List()
	if len(s.before) != 1 || s.before[0].Name != name {
		return fmt.Errorf("table %+v, want only %s", s.before, name)
	}
	return nil
}

func (s *rcpState) givenNoAccess(name string) error {
	s.decls = append(s.decls, web.Route{Name: name, Method: http.MethodGet, Pattern: "/noaccess", Kind: web.Page, Handle: rcpOK})
	return nil
}

func (s *rcpState) givenBadMethod(name string) error {
	s.decls = append(s.decls, web.Route{Name: name, Method: http.MethodGet, Pattern: "/badmethod", Kind: web.Action,
		Access: access.Owner(), Handle: rcpOK})
	return nil
}

func (s *rcpState) whenHandleEach() error {
	s.errs = map[string]error{}
	for _, d := range s.decls {
		s.errs[d.Name] = s.handle(d.Name, d)
		if got := s.routes.List(); !reflect.DeepEqual(got, s.before) {
			return fmt.Errorf("%s changed the table to %+v", d.Name, got)
		}
	}
	return nil
}

func (s *rcpState) thenRejectedNaming() error {
	want := map[string]herr.Reason{"test.noaccess": web.ReasonUndeclared, "test.badmethod": web.ReasonInvalid}
	for _, d := range s.decls {
		err := s.errs[d.Name]
		if err == nil {
			return fmt.Errorf("%s registered", d.Name)
		}
		if !strings.Contains(err.Error(), d.Name) {
			return fmt.Errorf("%s: error %q does not name the route", d.Name, err)
		}
		if r, ok := want[d.Name]; ok && !herr.Has(err, r) {
			return fmt.Errorf("%s: %v, want reason %s", d.Name, err, r)
		}
	}
	return nil
}

func (s *rcpState) thenTableUnchanged() error {
	if got := s.routes.List(); !reflect.DeepEqual(got, s.before) {
		return fmt.Errorf("table %+v, want %+v", got, s.before)
	}
	return nil
}

// ---------------------------------------------------------------- TC-02a

func rcpPost(token *string) *http.Request {
	v := url.Values{}
	if token != nil {
		v.Set(web.TokenField, *token)
	}
	req := httptest.NewRequest(http.MethodPost, "/act", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", rcpOrigin)
	req.Header.Set("Accept", "application/json")
	return req
}

func (s *rcpState) actRoute() web.Route {
	return web.Route{Name: "test.act", Method: http.MethodPost, Pattern: "/act", Access: access.Owner(), Kind: web.Action,
		Handle: func(*web.Request) web.Response { s.calls.Add(1); return web.NoContent() }}
}

func (s *rcpState) givenCountingAction() error {
	s.inProcess()
	return s.handle("act routes", s.actRoute())
}

func (s *rcpState) whenForgedPosts() error {
	other := rcpPeer("p2").FormToken()
	for _, req := range []*http.Request{rcpPost(nil), rcpPost(&other)} {
		rec := rcpRecord(s.routes, req)
		s.answers = append(s.answers, rcpDecode(rec.Code, rec.Header(), rec.Body.Bytes()))
	}
	// The same forgeries from principals the Owner rule denies: a pipeline that
	// decided access first would answer access/denied, not web/forgery.
	as := func(who string, req *http.Request) *http.Request { req.Header.Set(rcpPeerHeader, who); return req }
	guestOwn := rcpGuest("g1").FormToken()
	for _, req := range []*http.Request{
		as(rcpAsGuest, rcpPost(nil)), as(rcpAsGuest, rcpPost(&other)),
		as(rcpAsNobody, rcpPost(nil)), as(rcpAsNobody, rcpPost(&other)),
	} {
		rec := rcpRecord(s.routes, req)
		s.deniable = append(s.deniable, rcpDecode(rec.Code, rec.Header(), rec.Body.Bytes()))
	}
	rec := rcpRecord(s.routes, as(rcpAsGuest, rcpPost(&guestOwn)))
	s.control = rcpDecode(rec.Code, rec.Header(), rec.Body.Bytes())
	return nil
}

func (s *rcpState) thenBothForgery(code string) error {
	if len(s.answers) != 2 {
		return fmt.Errorf("%d answers, want 2", len(s.answers))
	}
	for i, a := range s.answers {
		if err := a.check(http.StatusForbidden, code); err != nil {
			return fmt.Errorf("request %d: %w", i+1, err)
		}
	}
	// The guest's well-formed POST proves the Owner rule denies it ...
	if err := s.control.check(http.StatusForbidden, web.CodeDenied); err != nil {
		return fmt.Errorf("guest with its own token: %w", err)
	}
	// ... so a forgery from the guest or from no peer answering code shows the
	// forgery check ran before the access decision (DH-T-API-2).
	who := []string{"guest without _token", "guest with another peer's token", "no peer without _token", "no peer with a token"}
	if len(s.deniable) != len(who) {
		return fmt.Errorf("%d deniable answers, want %d", len(s.deniable), len(who))
	}
	for i, a := range s.deniable {
		if err := a.check(http.StatusForbidden, code); err != nil {
			return fmt.Errorf("%s: %w", who[i], err)
		}
	}
	return nil
}

func (s *rcpState) thenHandlerCount(n int) error {
	if got := int(s.calls.Load()); got != n {
		return fmt.Errorf("handler ran %d times, want %d", got, n)
	}
	return nil
}

func (s *rcpState) thenOwnTokenReaches() error {
	own := rcpPeer("p1").FormToken()
	rec := rcpRecord(s.routes, rcpPost(&own))
	if rec.Code != http.StatusNoContent {
		return fmt.Errorf("own token: %d %s, want 204", rec.Code, rec.Body)
	}
	return s.thenHandlerCount(1)
}

// ---------------------------------------------------------------- loopback host

func rcpClient() *http.Client {
	return &http.Client{Transport: &http.Transport{}, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// listenWeb loads host.listen on 127.0.0.1:0 and host.web over it; authn, when
// non-nil, is loaded between them.
func (s *rcpState) listenWeb(authn func() error) error {
	if err := s.use(listen.Component, listen.Config{Port: new(uint16(0))}); err != nil {
		return fmt.Errorf("loopback listener: %w", err)
	}
	if err := s.use(access.Component, cordis.None{}); err != nil {
		return err
	}
	if err := s.use(web.Component, web.Config{UnloadGrace: 3 * time.Second}); err != nil {
		return err
	}
	if authn != nil {
		if err := authn(); err != nil {
			return err
		}
	}
	if _, err := s.apply("get", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		s.origin = l.Origin()
		s.routes, err = web.Key.Get(ctx)
		return err
	}, listen.Key.Name(), web.Key.Name()); err != nil {
		return err
	}
	if !strings.HasPrefix(s.origin, "http://127.0.0.1:") {
		return fmt.Errorf("origin %q is not on the IPv4 loopback", s.origin)
	}
	c := rcpClient()
	s.client = c
	s.cleanups = append(s.cleanups, c.CloseIdleConnections)
	return nil
}

// ---------------------------------------------------------------- TC-02s

func (s *rcpState) givenSocketHost() error {
	if err := s.listenWeb(func() error {
		_, err := s.apply("fake auth", func(ctx *cordis.Context) error {
			_, err := listen.Authenticate.On(ctx, func(*cordis.Context, *listen.Credentials) (listen.Peer, bool, error) {
				return rcpPeer("p1"), true, nil
			})
			return err
		})
		return err
	}); err != nil {
		return err
	}
	return s.handle("act routes", s.actRoute())
}

func (s *rcpState) sendForm(from, body string) (rcpAnswer, error) {
	req, err := http.NewRequest(http.MethodPost, s.origin+"/act", strings.NewReader(body))
	if err != nil {
		return rcpAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", from)
	resp, err := s.client.Do(req)
	if err != nil {
		return rcpAnswer{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return rcpAnswer{}, err
	}
	a := rcpDecode(resp.StatusCode, resp.Header, b)
	if resp.Header.Get(web.HeaderCSP) == "" {
		a.decoded = errors.Join(a.decoded, fmt.Errorf("%d refusal carries no %s", resp.StatusCode, web.HeaderCSP))
	}
	return a, nil
}

func (s *rcpState) whenCrossOriginThenOversize(evil string) error {
	token := web.TokenField + "=" + url.QueryEscape(rcpPeer("p1").FormToken())
	first, err := s.sendForm(evil, token)
	if err != nil {
		return err
	}
	second, err := s.sendForm(s.origin, token+"&title="+strings.Repeat("a", 2<<20))
	if err != nil {
		return err
	}
	s.answers = []rcpAnswer{first, second}
	return nil
}

func (s *rcpState) thenForgeryThen413(code string) error {
	if len(s.answers) != 2 {
		return fmt.Errorf("%d answers, want 2", len(s.answers))
	}
	if err := s.answers[0].check(http.StatusForbidden, code); err != nil {
		return fmt.Errorf("cross-origin form: %w", err)
	}
	if err := s.answers[1].check(http.StatusRequestEntityTooLarge, web.CodeBadRequest); err != nil {
		return fmt.Errorf("2 MiB body: %w", err)
	}
	return nil
}

func (s *rcpState) thenEachRequestID() error {
	seen := map[string]bool{}
	for i, a := range s.answers {
		id := a.problem.RequestID
		if id == "" || id != a.header.Get(web.HeaderRequestID) {
			return fmt.Errorf("answer %d: request id %q, header %q", i+1, id, a.header.Get(web.HeaderRequestID))
		}
		if seen[id] {
			return fmt.Errorf("request id %q repeated", id)
		}
		seen[id] = true
	}
	return nil
}

// ---------------------------------------------------------------- TC-02g

func (s *rcpState) openAuth() (*auth.Auth, error) {
	dir, err := s.tempDir()
	if err != nil {
		return nil, err
	}
	db, err := sqlite.Open(rcpBG, filepath.Join(dir, "dsh.db"))
	if err != nil {
		return nil, fmt.Errorf("embedded sqlite: %w", err)
	}
	s.cleanups = append(s.cleanups, func() { _ = db.Close(rcpBG) })
	a, err := auth.New(rcpBG, kv.DB(db), auth.Options{Audience: rcpOrigin})
	if err != nil {
		return nil, err
	}
	s.cleanups = append(s.cleanups, func() { _ = a.Close() })
	return a, nil
}

func (s *rcpState) givenSwappedWithM2() error {
	s.inProcess()
	a, err := s.openAuth()
	if err != nil {
		return err
	}
	files := assets.Files()
	build, err := assets.BuildHash(files)
	if err != nil {
		return err
	}
	if err := s.handle("assets", assets.Route(files, build)); err != nil {
		return err
	}
	if err := s.handle("auth", a.Routes()...); err != nil {
		return err
	}
	page := web.Route{Name: "test.page", Method: http.MethodGet, Pattern: "/page", Access: access.Owner(), Kind: web.Page,
		Handle: func(*web.Request) web.Response { return web.NoContent() }}
	if err := s.handle("page", page); err != nil {
		return err
	}
	// The scripts csp.golden pins since Stage 3.4 (TC-02g): htmx, the stream
	// script and the modules of two islands dsh-alpha and dsh-beta, built as
	// host/web's TestHeaderSetGolden builds them.
	scripts := shell.PageScripts()
	for _, name := range []string{"alpha", "beta"} {
		scripts = append(scripts, web.Script{Specifier: "dsh-" + name, URL: "/assets/0123456789abcdef-" + name + ".js",
			Integrity: ui.Integrity([]byte("export default class extends HTMLElement {} // " + name))})
	}
	if _, err := s.apply("scripts", func(ctx *cordis.Context) error {
		_, err := s.routes.Scripts(ctx, scripts...)
		return err
	}); err != nil {
		return err
	}
	var names []string
	for _, i := range s.routes.List() {
		names = append(names, i.Name)
	}
	for _, want := range []string{assets.RouteName, "auth.sign-out", "auth.revoke-all", "test.page"} {
		if !slices.Contains(names, want) {
			return fmt.Errorf("table %v lacks %s after the swaps", names, want)
		}
	}
	return nil
}

func (s *rcpState) whenPageRecorded() error {
	s.page = rcpRecord(s.routes, httptest.NewRequest(http.MethodGet, "/page", nil))
	if s.page.Code != http.StatusNoContent {
		return fmt.Errorf("GET /page = %d %s, want 204", s.page.Code, s.page.Body)
	}
	return nil
}

func (s *rcpState) thenHeadersGolden(rel string) error {
	root, err := rcpModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("golden fixture: %w", err)
	}
	want := strings.ReplaceAll(string(b), "\r\n", "\n")
	var lines []string
	for name, values := range s.page.Header() {
		if name == web.HeaderRequestID {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s", name, strings.Join(values, ", ")))
	}
	slices.Sort(lines)
	if got := strings.Join(lines, "\n") + "\n"; got != want {
		return fmt.Errorf("page headers differ from %s:\n--- want\n%s+++ got\n%s", rel, want, got)
	}
	if s.page.Header().Get(web.HeaderRequestID) == "" {
		return errors.New("page response carries no request id")
	}
	return nil
}

func (s *rcpState) thenCSPClean(unsafe string) error {
	csp := s.page.Header().Get(web.HeaderCSP)
	if csp == "" || strings.Contains(csp, unsafe) || strings.Contains(csp, "nonce-") {
		return fmt.Errorf("page CSP %q", csp)
	}
	if csp != s.routes.Policy() {
		return fmt.Errorf("page CSP %q is not the table's policy %q", csp, s.routes.Policy())
	}
	return nil
}

// ---------------------------------------------------------------- TC-01s

func (s *rcpState) givenM2OnLoopback() error {
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	db, err := sqlite.Open(rcpBG, filepath.Join(dir, "dsh.db"))
	if err != nil {
		return fmt.Errorf("embedded sqlite: %w", err)
	}
	s.cleanups = append(s.cleanups, func() { _ = db.Close(rcpBG) })
	if _, err := kv.DBKey.Provide(s.cordisRoot(), kv.DB(db)); err != nil {
		return err
	}
	if err := s.listenWeb(func() error {
		if err := s.use(assets.Component, cordis.None{}); err != nil {
			return err
		}
		return s.use(auth.Component, auth.Config{})
	}); err != nil {
		return err
	}
	if _, err := s.apply("auth service", func(ctx *cordis.Context) (err error) {
		s.authSvc, err = auth.Key.Get(ctx)
		return err
	}, auth.Key.Name()); err != nil {
		return err
	}
	var names []string
	for _, i := range s.routes.List() {
		names = append(names, i.Name)
	}
	for _, want := range []string{assets.RouteName, "auth.sign-out", "auth.revoke-all"} {
		if !slices.Contains(names, want) {
			return fmt.Errorf("table %v lacks %s", names, want)
		}
	}
	return nil
}

func (s *rcpState) get(path string, cookies []*http.Cookie, header ...string) (*http.Response, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, s.origin+path, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, b, err
}

func (s *rcpState) postAuth(path string, cookie *http.Cookie, token string) (int, error) {
	req, err := http.NewRequest(http.MethodPost, s.origin+path, nil)
	if err != nil {
		return 0, err
	}
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	req.Header.Set("Origin", s.origin)
	if token != "" {
		req.Header.Set(web.HeaderToken, token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// rcpHashedAsset is one content-hashed favicon name fetched over a socket.
type rcpHashedAsset struct {
	path, cache, etag string
	status            int
	ctype, csp, sniff string
	body              []byte
	revalid           int
}

// rcpFaviconHash is the first 8 hex digits of the favicon's SHA-256, forced to
// carry a letter so the bundler convention ("name.<hash>.ext") treats it as a hash.
func rcpFaviconHash(b []byte) string {
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:])[:8]
	if !strings.ContainsAny(h, "abcdef") {
		h = "a" + h[1:]
	}
	return h
}

// hashedAssets stands up a second host -- host.listen on 127.0.0.1:0 and host.web,
// in a root of its own -- whose migrated /assets/ route (assets.Route, the route
// host.assets registers) serves the embedded files plus the embedded favicon
// under the two hashed names a build emits: "<hash>-favicon.svg" and the bundler's
// "favicon.<hash>.svg". Each is fetched over the socket, then revalidated.
func (s *rcpState) hashedAssets() error {
	fav, err := fs.ReadFile(assets.Files(), "favicon.svg")
	if err != nil {
		return err
	}
	h := rcpFaviconHash(fav)
	fsys := fstest.MapFS{}
	if err := fs.WalkDir(assets.Files(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(assets.Files(), p)
		fsys[p] = &fstest.MapFile{Data: b}
		return err
	}); err != nil {
		return err
	}
	names := []string{h + "-favicon.svg", "favicon." + h + ".svg"}
	for _, n := range names {
		fsys[n] = &fstest.MapFile{Data: fav}
	}
	build, err := assets.BuildHash(fsys)
	if err != nil {
		return err
	}

	root := cordis.New()
	root.Loggers().ClearExporters()
	use := func(c *cordis.Component, cfg any) error {
		f, err := root.Use(c, cfg)
		if err != nil {
			return err
		}
		s.cleanups = append(s.cleanups, f.Dispose)
		return f.Wait()
	}
	if err := use(listen.Component, listen.Config{Port: new(uint16(0))}); err != nil {
		return fmt.Errorf("second loopback listener: %w", err)
	}
	if err := use(access.Component, cordis.None{}); err != nil {
		return err
	}
	if err := use(web.Component, web.Config{}); err != nil {
		return err
	}
	var origin string
	f, err := root.Apply("hashed assets", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		origin = l.Origin()
		routes, err := web.Key.Get(ctx)
		if err != nil {
			return err
		}
		_, err = routes.Handle(ctx, assets.Route(fsys, build))
		return err
	}, listen.Key.Name(), web.Key.Name())
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, f.Dispose)
	if err := f.Wait(); err != nil {
		return err
	}
	if !strings.HasPrefix(origin, "http://127.0.0.1:") {
		return fmt.Errorf("second origin %q is not on the IPv4 loopback", origin)
	}

	fetch := func(path string, header ...string) (*http.Response, []byte, error) {
		req, err := http.NewRequest(http.MethodGet, origin+path, nil)
		if err != nil {
			return nil, nil, err
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := s.client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp, b, err
	}
	s.hashed = nil
	for _, n := range names {
		resp, b, err := fetch(assets.Prefix + n)
		if err != nil {
			return err
		}
		a := rcpHashedAsset{path: assets.Prefix + n, status: resp.StatusCode, body: b,
			ctype: resp.Header.Get("Content-Type"), cache: resp.Header.Get("Cache-Control"), etag: resp.Header.Get("ETag"),
			csp: resp.Header.Get(web.HeaderCSP), sniff: resp.Header.Get("X-Content-Type-Options")}
		if a.etag != "" {
			again, _, err := fetch(a.path, "If-None-Match", a.etag)
			if err != nil {
				return err
			}
			a.revalid = again.StatusCode
		}
		s.hashed = append(s.hashed, a)
	}
	return nil
}

// thenHashedAsInM2: both hashed names answer the favicon's bytes as image/svg+xml
// with the download headers; "<hash>-favicon.svg" is not in the bundler's
// "name.<hash>.ext" form, so it is no-cache with the build ETag and revalidates
// to 304, while "favicon.<hash>.svg" is immutable with no ETag.
func (s *rcpState) thenHashedAsInM2(fav []byte) error {
	if len(s.hashed) != 2 {
		return fmt.Errorf("%d hashed assets fetched, want 2", len(s.hashed))
	}
	for _, a := range s.hashed {
		if a.status != http.StatusOK || a.ctype != "image/svg+xml" || !bytes.Equal(a.body, fav) {
			return fmt.Errorf("GET %s = %d %q (%d bytes), want 200 image/svg+xml with the favicon", a.path, a.status, a.ctype, len(a.body))
		}
		if a.sniff != "nosniff" || a.csp != "sandbox; default-src 'none'" {
			return fmt.Errorf("GET %s security headers nosniff=%q csp=%q", a.path, a.sniff, a.csp)
		}
	}
	dash, dotted := s.hashed[0], s.hashed[1]
	if dash.cache != "no-cache" || dash.etag == "" || dash.revalid != http.StatusNotModified {
		return fmt.Errorf("GET %s cache %q etag %q revalidation %d, want no-cache, an ETag and 304", dash.path, dash.cache, dash.etag, dash.revalid)
	}
	if dotted.cache != assets.Immutable || dotted.etag != "" {
		return fmt.Errorf("GET %s cache %q etag %q, want %q and no ETag", dotted.path, dotted.cache, dotted.etag, assets.Immutable)
	}
	return nil
}

func (s *rcpState) whenAssetAndSignIn() error {
	if err := s.hashedAssets(); err != nil {
		return err
	}
	resp, b, err := s.get("/assets/favicon.svg", nil)
	if err != nil {
		return err
	}
	s.asset, s.assetBody = resp, b
	build, err := assets.BuildHash(assets.Files())
	if err != nil {
		return err
	}
	s.assetETag = `"` + build + `"`
	again, _, err := s.get("/assets/favicon.svg", nil, "If-None-Match", s.assetETag)
	if err != nil {
		return err
	}
	s.revalid = again.StatusCode

	link, err := s.authSvc.Mint()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(link, s.origin+"/?token=") {
		return fmt.Errorf("Mint = %q, want the origin with a token", link)
	}
	u, err := url.Parse(link)
	if err != nil {
		return err
	}
	s.signIn, _, err = s.get(u.RequestURI(), nil)
	if err != nil {
		return err
	}
	for _, c := range s.signIn.Cookies() {
		if c.Name == auth.CookieName(s.origin) {
			s.cookie = c
		}
	}
	if s.cookie == nil {
		return fmt.Errorf("sign-in callback set no session cookie: %v", s.signIn.Header.Values("Set-Cookie"))
	}
	// The /auth/ actions run the host.web pipeline: no form token is forgery; the
	// peer's own token signs out.
	if s.signOutNo, err = s.postAuth(auth.SignOutPath, s.cookie, ""); err != nil {
		return err
	}
	token, err := s.formToken()
	if err != nil {
		return err
	}
	s.signOut, err = s.postAuth(auth.SignOutPath, s.cookie, token)
	return err
}

// formToken reads the signed-in peer's form token through a probe route of the
// same table.
func (s *rcpState) formToken() (string, error) {
	probe := web.Route{Name: "test.whoami", Method: http.MethodGet, Pattern: "/whoami", Access: access.Admitted(), Kind: web.Fragment,
		Handle: func(rq *web.Request) web.Response {
			return web.Bytes("text/plain", strings.NewReader(rq.Peer().FormToken()))
		}}
	if err := s.handle("whoami", probe); err != nil {
		return "", err
	}
	resp, b, err := s.get("/whoami", []*http.Cookie{s.cookie})
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK || len(b) == 0 {
		return "", fmt.Errorf("GET /whoami = %d %q", resp.StatusCode, b)
	}
	return string(b), nil
}

func (s *rcpState) thenAsInM2() error {
	h := s.asset.Header
	if s.asset.StatusCode != http.StatusOK || h.Get("Content-Type") != "image/svg+xml" || !bytes.Contains(s.assetBody, []byte("<svg")) {
		return fmt.Errorf("GET /assets/favicon.svg = %d %q %q", s.asset.StatusCode, h.Get("Content-Type"), s.assetBody)
	}
	want, err := fs.ReadFile(assets.Files(), "favicon.svg")
	if err != nil {
		return err
	}
	if !bytes.Equal(s.assetBody, want) {
		return errors.New("favicon bytes differ from the embedded file")
	}
	if err := s.thenHashedAsInM2(want); err != nil {
		return err
	}
	if h.Get("ETag") != s.assetETag || h.Get("Cache-Control") != "no-cache" {
		return fmt.Errorf("favicon ETag %q Cache-Control %q, want %s no-cache", h.Get("ETag"), h.Get("Cache-Control"), s.assetETag)
	}
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get(web.HeaderCSP) != "sandbox; default-src 'none'" {
		return fmt.Errorf("favicon security headers %v", h)
	}
	if s.revalid != http.StatusNotModified {
		return fmt.Errorf("If-None-Match revalidation = %d, want 304", s.revalid)
	}
	if s.signIn.StatusCode != http.StatusSeeOther || s.signIn.Header.Get("Location") != "./" {
		return fmt.Errorf("sign-in callback = %d to %q, want 303 to ./", s.signIn.StatusCode, s.signIn.Header.Get("Location"))
	}
	if !s.cookie.HttpOnly || s.cookie.SameSite != http.SameSiteStrictMode || s.cookie.Path != "/" {
		return fmt.Errorf("session cookie %+v", s.cookie)
	}
	if s.signOutNo != http.StatusForbidden {
		return fmt.Errorf("sign-out without a form token = %d, want 403", s.signOutNo)
	}
	if s.signOut != http.StatusNoContent {
		return fmt.Errorf("sign-out = %d, want 204", s.signOut)
	}
	if resp, _, err := s.get("/whoami", []*http.Cookie{s.cookie}); err != nil {
		return err
	} else if resp.StatusCode == http.StatusOK {
		return errors.New("the signed-out cookie still admits")
	}
	return nil
}

// thenInFlightCancelled loads a group holding a slow Stream route, holds one
// request open in it with a fresh owner cookie, disposes the group and asserts the
// handler's context ends with web.ErrUnloaded before the dispose returns, and the
// route then answers 404 while the M2 groups still answer.
func (s *rcpState) thenInFlightCancelled() error {
	started, cause := make(chan struct{}), make(chan error, 1)
	slow := web.Route{Name: "slow.show", Method: http.MethodGet, Pattern: "/slow/{id}", Kind: web.Stream,
		Access: access.On(access.Opaque("id")),
		Handle: func(rq *web.Request) web.Response {
			return web.Hijack(func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				close(started)
				select {
				case <-rq.Context().Done():
					cause <- context.Cause(rq.Context())
				case <-time.After(10 * time.Second):
					cause <- errors.New("not cancelled")
				}
			})
		}}
	f, err := s.apply("slow routes", func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx, slow)
		return err
	})
	if err != nil {
		return err
	}
	link, err := s.authSvc.Mint()
	if err != nil {
		return err
	}
	u, err := url.Parse(link)
	if err != nil {
		return err
	}
	signIn, _, err := s.get(u.RequestURI(), nil)
	if err != nil {
		return err
	}
	var cookie *http.Cookie
	for _, c := range signIn.Cookies() {
		if c.Name == auth.CookieName(s.origin) {
			cookie = c
		}
	}
	if cookie == nil {
		return errors.New("second sign-in set no session cookie")
	}

	req, err := http.NewRequest(http.MethodGet, s.origin+"/slow/7", nil)
	if err != nil {
		return err
	}
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("GET /slow/7 = %d %q, want 200", resp.StatusCode, b)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		return errors.New("the slow handler never started")
	}

	f.Dispose()
	select {
	case err := <-cause:
		if !errors.Is(err, web.ErrUnloaded) {
			return fmt.Errorf("handler context cause %v, want %v", err, web.ErrUnloaded)
		}
	default:
		return errors.New("dispose returned before the in-flight handler did")
	}
	_, _ = io.Copy(io.Discard, resp.Body)

	after, _, err := s.get("/slow/7", []*http.Cookie{cookie})
	if err != nil {
		return err
	}
	if after.StatusCode != http.StatusNotFound {
		return fmt.Errorf("GET /slow/7 after unload = %d, want 404", after.StatusCode)
	}
	still, _, err := s.get("/assets/favicon.svg", nil)
	if err != nil {
		return err
	}
	if still.StatusCode != http.StatusOK {
		return fmt.Errorf("GET /assets/favicon.svg after the other group unloaded = %d", still.StatusCode)
	}
	return nil
}

// ---------------------------------------------------------------- TC-10s

// rcpModuleRoot walks up from the working directory to the harness go.mod.
func rcpModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && strings.Contains(string(b), "module "+rcpModule+"\n") || err == nil && strings.Contains(string(b), "module "+rcpModule+"\r\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod of %s above the working directory", rcpModule)
		}
		dir = parent
	}
}

func (s *rcpState) givenRepoTree() error {
	root, err := rcpModuleRoot()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(archtest.WebOwner), "headers.go")); err != nil {
		return fmt.Errorf("the module tree lacks host/web's header writer: %w", err)
	}
	s.modRoot = root
	return nil
}

// rcpSeeded is the fixture tree: host/web's own writer (allowed), and an
// internal/ui file that sets CSP and, in another case, nosniff (refused).
var rcpSeeded = map[string]string{
	"go.mod": "module " + rcpModule + "\n\ngo 1.27\n",
	"internal/host/web/headers.go": `package web

import "net/http"

func set(h http.Header) { h.Set("Content-Security-Policy", "default-src 'none'") }
`,
	"internal/ui/policy.go": `package ui

import "net/http"

// SetPolicy is a second CSP writer.
func SetPolicy(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'")
	w.Header().Set("x-content-type-options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
}
`,
	"internal/ui/policy_test.go": `package ui

const testOnly = "Content-Security-Policy"
`,
}

func (s *rcpState) whenRule3Runs() error {
	var err error
	if s.real, err = archtest.SecurityHeaderWrites(os.DirFS(s.modRoot)); err != nil {
		return fmt.Errorf("rule 3 over the module: %w", err)
	}
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	for name, body := range rcpSeeded {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return err
		}
	}
	s.seeded, s.seedErr = archtest.SecurityHeaderWrites(os.DirFS(dir))
	return nil
}

func (s *rcpState) thenOnlyWebWrites() error {
	if len(s.real) != 0 {
		return fmt.Errorf("rule 3 found security header writers outside %s:\n%s", archtest.WebOwner, strings.Join(s.real, "\n"))
	}
	return nil
}

func (s *rcpState) thenSeededFails() error {
	if s.seedErr != nil {
		return fmt.Errorf("rule 3 over the seeded tree: %w", s.seedErr)
	}
	var csp, nosniff bool
	for _, f := range s.seeded {
		if !strings.HasPrefix(f, "internal/ui/policy.go:") {
			return fmt.Errorf("rule 3 reported %q, outside the seeded internal/ui writer", f)
		}
		csp = csp || strings.Contains(f, "Content-Security-Policy")
		nosniff = nosniff || strings.Contains(f, "X-Content-Type-Options")
	}
	if !csp || !nosniff {
		return fmt.Errorf("rule 3 over the seeded tree reported %q; want the internal/ui CSP and nosniff writes", s.seeded)
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_route_contract_and_request_pipeline(ctx *godog.ScenarioContext) {
	s := &rcpState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^a table holding the route "([^"]*)"$`, s.givenTableWith)
	ctx.Step(`^a route "([^"]*)" with a zero Access$`, s.givenNoAccess)
	ctx.Step(`^a route "([^"]*)" of Kind Action on GET$`, s.givenBadMethod)
	ctx.Step(`^Routes\.Handle is called with each$`, s.whenHandleEach)
	ctx.Step(`^each is rejected with an error naming the route$`, s.thenRejectedNaming)
	ctx.Step(`^the table is unchanged$`, s.thenTableUnchanged)

	ctx.Step(`^an Action route whose handler counts calls$`, s.givenCountingAction)
	ctx.Step(`^a POST with no _token and then one with a token for another peer are driven through the pipeline$`, s.whenForgedPosts)
	ctx.Step(`^both answer 403 "([^"]*)" as a Problem$`, s.thenBothForgery)
	ctx.Step(`^the handler count stays (\d+)$`, s.thenHandlerCount)
	ctx.Step(`^a POST with the peer's own token reaches the handler once$`, s.thenOwnTokenReaches)

	ctx.Step(`^the host on 127\.0\.0\.1:0 with an Action route$`, s.givenSocketHost)
	ctx.Step(`^a form POST carries Origin "([^"]*)" and then a 2 MiB body with a valid token$`, s.whenCrossOriginThenOversize)
	ctx.Step(`^the first answers 403 "([^"]*)" and the second 413$`, s.thenForgeryThen413)
	ctx.Step(`^each Problem carries a request id equal to its X-Request-Id header$`, s.thenEachRequestID)
	ctx.Step(`^the handler never ran$`, func() error { return s.thenHandlerCount(0) })

	ctx.Step(`^the route table after a swap with the M2 groups, the page scripts and two island modules$`, s.givenSwappedWithM2)
	ctx.Step(`^a page response is recorded$`, s.whenPageRecorded)
	ctx.Step(`^its headers equal "([^"]*)"$`, s.thenHeadersGolden)
	ctx.Step(`^the CSP has no "([^"]*)" and no nonce$`, s.thenCSPClean)

	ctx.Step(`^the migrated /assets/ and /auth/ routes on a loopback listener$`, s.givenM2OnLoopback)
	ctx.Step(`^GET /assets/<hash>-favicon\.svg, the embedded /assets/favicon\.svg and the sign-in callback are requested$`, s.whenAssetAndSignIn)
	ctx.Step(`^they answer as in M2$`, s.thenAsInM2)
	ctx.Step(`^an in-flight handler is cancelled when its group unloads$`, s.thenInFlightCancelled)

	ctx.Step(`^the repository tree$`, s.givenRepoTree)
	ctx.Step(`^archtest rule 3 runs$`, s.whenRule3Runs)
	ctx.Step(`^no package other than internal/host/web sets Content-Security-Policy or the five other header names$`, s.thenOnlyWebWrites)
	ctx.Step(`^a seeded fixture that sets CSP from internal/ui fails$`, s.thenSeededFails)
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_route_contract_and_request_pipeline(t *testing.T) {
	rcpOuterT = t
	t.Cleanup(func() { rcpOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_route_contract_and_request_pipeline,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_route_contract_and_request_pipeline.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
