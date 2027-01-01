package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const testOrigin = "http://127.0.0.1:8080"

// table is an in-process table whose requests come from the peer the returned
// pointer names (nil: no peer), with the listener origin testOrigin.
func table(t *testing.T, cfg web.Config) (*web.Routes, *cordis.Context, *atomic.Pointer[listen.Peer]) {
	t.Helper()
	var who atomic.Pointer[listen.Peer]
	p1 := listen.Peer(peer("p1"))
	who.Store(&p1)
	routes := web.New(cfg, web.Options{
		Origin: func() string { return testOrigin },
		Peer: func(*http.Request) (listen.Peer, bool) {
			if p := who.Load(); p != nil {
				return *p, true
			}
			return nil, false
		},
	})
	return routes, root(t), &who
}

func register(t *testing.T, r *cordis.Context, routes *web.Routes, decls ...web.Route) {
	t.Helper()
	if _, err := load(t, r, "routes "+decls[0].Name, func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, decls...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// post is a same-origin form POST of fields to path.
func post(path string, fields url.Values) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fields.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", testOrigin)
	return req
}

func serve(routes *web.Routes, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

// problem decodes a problem+json answer.
func problem(t *testing.T, rec *httptest.ResponseRecorder) web.Problem {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != web.MediaProblem {
		t.Fatalf("content type %q, want %s (body %q)", ct, web.MediaProblem, rec.Body)
	}
	var p web.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.RequestID == "" || p.RequestID != rec.Header().Get(web.HeaderRequestID) {
		t.Errorf("problem request id %q, header %q", p.RequestID, rec.Header().Get(web.HeaderRequestID))
	}
	return p
}

func jsonReq(req *http.Request) *http.Request {
	req.Header.Set("Accept", "application/json")
	return req
}

// A route with a zero Access, and an Action on GET, are refused with an error
// naming the route, and the table is unchanged (TC-01a).
//
//dsh:test DH-T-API-1
//dsh:test DH-T-API-2
func TestRouteWithoutRuleCannotRegister(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	register(t, r, routes, route("test.ok", http.MethodGet, "/ok", web.Page))
	before := routes.List()
	noAccess := web.Route{Name: "test.noaccess", Method: http.MethodGet, Pattern: "/noaccess", Kind: web.Page, Handle: ok}
	badMethod := web.Route{Name: "test.badmethod", Method: http.MethodGet, Pattern: "/badmethod", Kind: web.Action,
		Access: access.Owner(), Handle: ok}
	for _, c := range []struct {
		decl   web.Route
		reason herr.Reason
	}{{noAccess, web.ReasonUndeclared}, {badMethod, web.ReasonInvalid}} {
		_, err := load(t, r, c.decl.Name, func(ctx *cordis.Context) error {
			_, err := routes.Handle(ctx, c.decl)
			return err
		})
		if !herr.Has(err, c.reason) || !strings.Contains(err.Error(), c.decl.Name) {
			t.Errorf("%s: %v, want %s naming the route", c.decl.Name, err, c.reason)
		}
		if got := routes.List(); !reflect.DeepEqual(got, before) {
			t.Errorf("%s: table changed: %v", c.decl.Name, got)
		}
	}
}

// An Action without a token, with another peer's token, or from another origin is
// 403 web/forgery before the access decision and the handler (TC-02a).
//
//dsh:test DH-T-API-2
func TestForgeryRefusedBeforeAccessAndHandler(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	var calls atomic.Int32
	act := route("test.act", http.MethodPost, "/act", web.Action)
	act.Handle = func(*web.Request) web.Response { calls.Add(1); return web.NoContent() }
	register(t, r, routes, act)

	crossSite := post("/act", url.Values{web.TokenField: {"form-p1"}})
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	noOrigin := post("/act", url.Values{web.TokenField: {"form-p1"}})
	noOrigin.Header.Del("Origin")
	for name, req := range map[string]*http.Request{
		"no token":         post("/act", nil),
		"other peer token": post("/act", url.Values{web.TokenField: {"form-p2"}}),
		"cross origin": func() *http.Request {
			q := post("/act", url.Values{web.TokenField: {"form-p1"}})
			q.Header.Set("Origin", "http://evil.example")
			return q
		}(),
		"cross site":        crossSite,
		"no origin at all":  noOrigin,
		"empty token field": post("/act", url.Values{web.TokenField: {""}}),
	} {
		rec := serve(routes, jsonReq(req))
		if p := problem(t, rec); rec.Code != http.StatusForbidden || p.Code != web.CodeForgery || p.Status != http.StatusForbidden {
			t.Errorf("%s: %d %+v, want 403 %s", name, rec.Code, p, web.CodeForgery)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("handler ran %d times", n)
	}
	if rec := serve(routes, post("/act", url.Values{web.TokenField: {"form-p1"}})); rec.Code != http.StatusNoContent || calls.Load() != 1 {
		t.Fatalf("valid action: %d, calls %d", rec.Code, calls.Load())
	}
	header := httptest.NewRequest(http.MethodPost, "/act", nil)
	header.Header.Set("Origin", testOrigin)
	header.Header.Set(web.HeaderToken, "form-p1")
	if rec := serve(routes, header); rec.Code != http.StatusNoContent {
		t.Fatalf("token header: %d %s", rec.Code, rec.Body)
	}
}

// Owner and Public rules: no peer is access/denied; a non-owner on an owner rule
// is access/denied; a public route needs no peer.
func TestAccessStub(t *testing.T) {
	routes, r, who := table(t, web.Config{})
	anon, err := access.Public(access.ClassAnonymous, "test")
	if err != nil {
		t.Fatal(err)
	}
	pub := route("test.public", http.MethodGet, "/public", web.Page)
	pub.Access = anon
	adm := route("test.admitted", http.MethodGet, "/admitted", web.Page)
	adm.Access = access.Admitted()
	register(t, r, routes, route("test.owner", http.MethodGet, "/owner", web.Page), pub, adm)

	who.Store(nil)
	if rec := serve(routes, jsonReq(httptest.NewRequest(http.MethodGet, "/owner", nil))); rec.Code != http.StatusForbidden || problem(t, rec).Code != web.CodeDenied {
		t.Fatalf("no peer: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(routes, httptest.NewRequest(http.MethodGet, "/public", nil)); rec.Code != http.StatusOK {
		t.Fatalf("public without a peer: %d", rec.Code)
	}
	guest := listen.Peer(guestPeer{})
	who.Store(&guest)
	if rec := serve(routes, jsonReq(httptest.NewRequest(http.MethodGet, "/owner", nil))); rec.Code != http.StatusForbidden || problem(t, rec).Code != web.CodeDenied {
		t.Fatalf("guest on an owner rule: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(routes, httptest.NewRequest(http.MethodGet, "/admitted", nil)); rec.Code != http.StatusOK {
		t.Fatalf("guest on an admitted rule: %d", rec.Code)
	}
	viewer := listen.Peer(viewerPeer{})
	who.Store(&viewer)
	if rec := serve(routes, jsonReq(httptest.NewRequest(http.MethodGet, "/admitted", nil))); rec.Code != http.StatusForbidden || problem(t, rec).Code != web.CodeDenied {
		t.Fatalf("share viewer on an admitted rule: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(routes, httptest.NewRequest(http.MethodGet, "/public", nil)); rec.Code != http.StatusOK {
		t.Fatalf("share viewer on a public rule: %d", rec.Code)
	}
}

// viewerPeer is a share viewer: its role names all it may do.
type viewerPeer struct{ guestPeer }

func (viewerPeer) Principal() access.Principal {
	return access.Principal{Kind: access.KindShareViewer, ID: "v1"}
}

type guestPeer struct{}

func (guestPeer) ID() string                  { return "g1" }
func (guestPeer) Principal() access.Principal { return access.Principal{Kind: "guest", ID: "g1"} }
func (guestPeer) Context() context.Context    { return context.Background() }
func (guestPeer) FormToken() string           { return "form-g1" }

type renameForm struct {
	Title string `json:"title"`
	Pin   bool   `json:"pin,omitempty"`
}

// The form decodes strictly into the route's Form: an unknown or missing field is
// 422 web/bad-request; a body over MaxFormBytes is 413; a route with no Form
// refuses fields.
func TestStrictFormAndLimits(t *testing.T) {
	routes, r, _ := table(t, web.Config{MaxFormBytes: 1024})
	var got atomic.Pointer[renameForm]
	rename := route("test.rename", http.MethodPost, "/rename", web.Action)
	rename.Form = &renameForm{}
	rename.Handle = func(rq *web.Request) web.Response {
		got.Store(rq.Form().(*renameForm))
		return web.Go("/done")
	}
	register(t, r, routes, rename, route("test.bare", http.MethodPost, "/bare", web.Action))

	tok := url.Values{web.TokenField: {"form-p1"}}
	with := func(extra url.Values) url.Values {
		v := url.Values{}
		for k, x := range tok {
			v[k] = x
		}
		for k, x := range extra {
			v[k] = x
		}
		return v
	}
	rec := serve(routes, post("/rename", with(url.Values{"title": {"new"}, "pin": {"true"}})))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/done" {
		t.Fatalf("valid form: %d %v", rec.Code, rec.Header())
	}
	if f := got.Load(); f == nil || *f != (renameForm{Title: "new", Pin: true}) {
		t.Fatalf("decoded %+v", f)
	}
	for name, v := range map[string]url.Values{
		"unknown field": with(url.Values{"title": {"x"}, "admin": {"1"}}),
		"missing field": with(nil),
		"bad type":      with(url.Values{"title": {"x"}, "pin": {"maybe"}}),
	} {
		rec := serve(routes, jsonReq(post("/rename", v)))
		if p := problem(t, rec); rec.Code != http.StatusUnprocessableEntity || p.Code != web.CodeBadRequest {
			t.Errorf("%s: %d %+v, want 422 %s", name, rec.Code, p, web.CodeBadRequest)
		}
	}
	// Each issue is explained in the request's language with its field's path; no
	// schema text in English reaches a Chinese answer.
	for _, c := range []struct {
		name    string
		v       url.Values
		key     msg.Key
		path    string
		english string
	}{
		{"unknown field", with(url.Values{"title": {"x"}, "admin": {"1"}}), msg.WebFormIssueUnknown, "/admin", "is not a known field"},
		{"missing field", with(nil), msg.WebFormIssueRequired, "/title", "is required"},
		{"bad type", with(url.Values{"title": {"x"}, "pin": {"maybe"}}), msg.WebFormIssueType, "/pin", "must be"},
	} {
		for _, lang := range []string{"en", "zh"} {
			req := jsonReq(post("/rename", c.v))
			req.Header.Set("Accept-Language", lang)
			rec := serve(routes, req)
			p := problem(t, rec)
			r := ui.Req{Lang: lang}
			want := msg.T(r, msg.WebFormInvalid, msg.T(r, c.key, c.path))
			if rec.Code != http.StatusUnprocessableEntity || p.Detail != want {
				t.Errorf("%s in %s: %d %q, want %q", c.name, lang, rec.Code, p.Detail, want)
			}
			if lang == "zh" && (strings.Contains(p.Detail, c.english) || strings.Contains(p.Detail, "not valid")) {
				t.Errorf("%s in zh carries English: %q", c.name, p.Detail)
			}
		}
	}
	if rec := serve(routes, jsonReq(post("/bare", with(url.Values{"x": {"1"}})))); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("fields on a formless route: %d", rec.Code)
	}
	big := with(url.Values{"title": {strings.Repeat("a", 2048)}})
	if rec := serve(routes, jsonReq(post("/rename", big))); rec.Code != http.StatusRequestEntityTooLarge || problem(t, rec).Code != web.CodeBadRequest {
		t.Errorf("oversize body: %d %s", rec.Code, rec.Body)
	}
	hx := post("/rename", with(url.Values{"title": {"y"}}))
	hx.Header.Set("HX-Request", "true")
	if rec := serve(routes, hx); rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != "/done" {
		t.Errorf("htmx Go: %d %v", rec.Code, rec.Header())
	}
}

// An Upload takes its token from the first multipart part and hands the rest of
// the body to the handler.
func TestUploadToken(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	var name atomic.Value
	up := route("test.upload", http.MethodPost, "/upload", web.Upload)
	up.Handle = func(rq *web.Request) web.Response {
		part, err := rq.Multipart().NextPart()
		if err != nil {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
		}
		name.Store(part.FileName())
		return web.NoContent()
	}
	register(t, r, routes, up)
	body := func(token string) *http.Request {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		mw.WriteField(web.TokenField, token)
		fw, _ := mw.CreateFormFile("file", "a.txt")
		fw.Write([]byte("hello"))
		mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/upload", &b)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Origin", testOrigin)
		return req
	}
	if rec := serve(routes, body("form-p2")); rec.Code != http.StatusForbidden {
		t.Fatalf("upload with another token: %d", rec.Code)
	}
	if rec := serve(routes, body("form-p1")); rec.Code != http.StatusNoContent || name.Load() != "a.txt" {
		t.Fatalf("upload: %d %v", rec.Code, name.Load())
	}
}

type activator struct {
	live    bool
	resumed atomic.Int32
	err     error
	defers  string
}

func (a *activator) Live(context.Context, string) bool { return a.live }
func (a *activator) Resume(_ context.Context, sid string) error {
	a.resumed.Add(1)
	return a.err
}
func (a *activator) Defers(rq *web.Request) bool { return rq.Route() == a.defers }

type refusal struct{ status int }

func (r refusal) Error() string { return "refused" }
func (r refusal) Problem(*web.Request) *web.Problem {
	return &web.Problem{Status: r.status, Code: web.CodeWriterHeld}
}

// LiveOnly is 409 without a live agent; MayResume resumes once, and is 503 with no
// activator installed. A Resume error that is a Refusal answers its Problem, any
// other 503; a request the activator defers reaches its handler unresumed.
func TestActivation(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	routes.SetResolver(knownSessions{"s1"})
	liveOnly := web.Route{Name: "test.live", Method: http.MethodGet, Pattern: "/s/{sid}/live", Kind: web.Fragment,
		Access: access.On(access.Session("sid")), Activation: web.LiveOnly, Handle: ok}
	mayResume := web.Route{Name: "test.resume", Method: http.MethodGet, Pattern: "/s/{sid}/resume", Kind: web.Fragment,
		Access: access.On(access.Session("sid")), Activation: web.MayResume, Handle: func(rq *web.Request) web.Response {
			if rq.Session("sid") != "s1" {
				return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
			}
			return web.NoContent()
		}}
	register(t, r, routes, liveOnly, mayResume)
	get := func(path string) int { return serve(routes, httptest.NewRequest(http.MethodGet, path, nil)).Code }
	if c := get("/s/s1/live"); c != http.StatusConflict {
		t.Errorf("LiveOnly with no activator: %d", c)
	}
	if rec := serve(routes, httptest.NewRequest(http.MethodGet, "/s/s1/resume", nil)); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("MayResume with no activator: %d %v", rec.Code, rec.Header())
	}
	a := &activator{}
	routes.SetActivator(a)
	if c := get("/s/s1/resume"); c != http.StatusNoContent || a.resumed.Load() != 1 {
		t.Errorf("MayResume: %d, resumed %d", c, a.resumed.Load())
	}
	a.err = fmt.Errorf("resume: %w", refusal{http.StatusConflict})
	if rec := serve(routes, jsonReq(httptest.NewRequest(http.MethodGet, "/s/s1/resume", nil))); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), web.CodeWriterHeld) {
		t.Errorf("MayResume refused: %d %s", rec.Code, rec.Body)
	}
	a.err = errors.New("disk on fire")
	if c := get("/s/s1/resume"); c != http.StatusServiceUnavailable {
		t.Errorf("MayResume failed: %d", c)
	}
	a.defers = "test.resume"
	before := a.resumed.Load()
	if c := get("/s/s1/resume"); c != http.StatusNoContent || a.resumed.Load() != before {
		t.Errorf("MayResume deferred: %d, resumed %d more", c, a.resumed.Load()-before)
	}
	a.defers = "test.live"
	if c := get("/s/s1/live"); c != http.StatusConflict {
		t.Errorf("LiveOnly is never deferred: %d", c)
	}
	a.live = true
	if c := get("/s/s1/live"); c != http.StatusOK {
		t.Errorf("LiveOnly with a live agent: %d", c)
	}
}

// A handler past HandlerTimeout is 503; a panic is 500 web/internal; Hijack off a
// Stream route and a Go off the origin are 500.
func TestHandlerFailures(t *testing.T) {
	routes, r, _ := table(t, web.Config{HandlerTimeout: 20 * time.Millisecond})
	slow := route("test.slow", http.MethodGet, "/slow", web.Page)
	slow.Handle = func(rq *web.Request) web.Response { <-rq.Context().Done(); return web.NoContent() }
	boom := route("test.boom", http.MethodGet, "/boom", web.Page)
	boom.Handle = func(*web.Request) web.Response { panic("boom") }
	hijack := route("test.hijack", http.MethodGet, "/hijack", web.Page)
	hijack.Handle = func(*web.Request) web.Response { return web.Hijack(func(http.ResponseWriter) {}) }
	away := route("test.away", http.MethodGet, "/away", web.Page)
	away.Handle = func(*web.Request) web.Response { return web.Go("//evil.example/") }
	badCode := route("test.code", http.MethodGet, "/code", web.Page)
	badCode.Handle = func(*web.Request) web.Response { return &web.Problem{Status: http.StatusConflict, Code: "made/up"} }
	register(t, r, routes, slow, boom, hijack, away, badCode)
	for path, want := range map[string]int{"/slow": 503, "/boom": 500, "/hijack": 500, "/away": 500, "/code": 500} {
		if rec := serve(routes, httptest.NewRequest(http.MethodGet, path, nil)); rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
}

// GoSetting is a page, not a redirect, that sets its cookies, moves on by a
// refresh and a link and sends no referrer; for htmx it is HX-Redirect; off the
// origin it is 500 and sets nothing.
func TestGoSetting(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	ck := &http.Cookie{Name: "c", Value: "v", HttpOnly: true}
	in := route("test.in", http.MethodGet, "/in", web.Page)
	in.Handle = func(*web.Request) web.Response { return web.GoSetting("/home?a=1&b=2", ck) }
	away := route("test.away", http.MethodGet, "/away", web.Page)
	away.Handle = func(*web.Request) web.Response { return web.GoSetting("//evil.example/", ck) }
	register(t, r, routes, in, away)
	rec := serve(routes, httptest.NewRequest(http.MethodGet, "/in", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Referrer-Policy") != "no-referrer" || rec.Header().Get("Set-Cookie") != ck.String() {
		t.Errorf("in: %d %v", rec.Code, rec.Header())
	}
	for _, want := range []string{`<meta http-equiv="refresh" content="0;url=/home?a=1&amp;b=2">`, `<a href="/home?a=1&amp;b=2">`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("in: the page has no %s:\n%s", want, rec.Body)
		}
	}
	hx := httptest.NewRequest(http.MethodGet, "/in", nil)
	hx.Header.Set("HX-Request", "true")
	if rec := serve(routes, hx); rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != "/home?a=1&b=2" || rec.Header().Get("Set-Cookie") != ck.String() {
		t.Errorf("htmx: %d %v", rec.Code, rec.Header())
	}
	if rec := serve(routes, httptest.NewRequest(http.MethodGet, "/away", nil)); rec.Code != 500 || rec.Header().Get("Set-Cookie") != "" {
		t.Errorf("away: %d %v", rec.Code, rec.Header())
	}
}

// A Problem is problem+json for a JSON client, a fragment retargeted into
// #notices for htmx, and an escaped page for a navigation.
func TestProblemRendering(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	deny := route("test.deny", http.MethodGet, "/deny", web.Page)
	deny.Handle = func(*web.Request) web.Response {
		return &web.Problem{Status: http.StatusConflict, Code: web.CodeWriterHeld, Detail: "<b>held</b>"}
	}
	register(t, r, routes, deny)

	rec := serve(routes, jsonReq(httptest.NewRequest(http.MethodGet, "/deny", nil)))
	if p := problem(t, rec); p.Status != 409 || p.Code != web.CodeWriterHeld || p.Detail != "<b>held</b>" {
		t.Errorf("json: %+v", p)
	}
	hx := httptest.NewRequest(http.MethodGet, "/deny", nil)
	hx.Header.Set("HX-Request", "true")
	rec = serve(routes, hx)
	if rec.Header().Get("HX-Retarget") != web.Notices || strings.Contains(rec.Body.String(), "<html") ||
		!strings.Contains(rec.Body.String(), `data-code="session/writer-held"`) {
		t.Errorf("htmx: %v %q", rec.Header(), rec.Body)
	}
	rec = serve(routes, httptest.NewRequest(http.MethodGet, "/deny", nil))
	if body := rec.Body.String(); rec.Code != 409 || !strings.Contains(body, "<!doctype html>") ||
		strings.Contains(body, "<b>held") || !strings.Contains(body, rec.Header().Get(web.HeaderRequestID)) {
		t.Errorf("page: %d %q", rec.Code, body)
	}
}

// The headers of a page response, after a swap with the page scripts and two
// islands registered, equal testdata/csp.golden; the import map lists both
// modules with their sha384 integrity, and script-src holds exactly their hashes,
// htmx's, the stream script's and the import map's; the policy has no
// unsafe-inline and no nonce; a 404 carries the same security headers; a Download
// has the sandbox policy (TC-02g, M3-C-3, F-5).
//
//dsh:test DH-T-API-2
func TestHeaderSetGolden(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	dl := route("test.download", http.MethodGet, "/download", web.Download)
	page := route("test.page", http.MethodGet, "/page", web.Page)
	page.Handle = func(*web.Request) web.Response { return web.NoContent() }
	register(t, r, routes, page, dl)
	s := shell.New(shell.WithRoutes(routes))
	islands := []shell.Island{testIsland("dsh-alpha", "alpha"), testIsland("dsh-beta", "beta")}
	if _, err := load(t, r, "islands", func(ctx *cordis.Context) error {
		if _, err := routes.Scripts(ctx, shell.PageScripts()...); err != nil {
			return err
		}
		for _, is := range islands {
			if err := s.AddIsland(ctx, is); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec := serve(routes, httptest.NewRequest(http.MethodGet, "/page", nil))
	var lines []string
	for name, values := range rec.Header() {
		if name == web.HeaderRequestID {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s", name, strings.Join(values, ", ")))
	}
	slices.Sort(lines)
	golden.Assert(t, "csp", strings.Join(lines, "\n")+"\n")

	csp := rec.Header().Get(web.HeaderCSP)
	if csp == "" || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "nonce-") || csp != routes.Policy() {
		t.Errorf("page CSP %q", csp)
	}
	m := routes.ImportMap()
	want := []string{"'" + m.Hash() + "'"}
	for _, is := range islands {
		if m.Imports()[is.Tag] != is.Module.URL || m.Integrity()[is.Module.URL] != is.Module.Integrity ||
			!strings.HasPrefix(is.Module.Integrity, "sha384-") {
			t.Errorf("import map %s lacks %s at %s with %s", m.Text(), is.Tag, is.Module.URL, is.Module.Integrity)
		}
		want = append(want, "'"+is.Module.Integrity+"'")
	}
	if len(m.Imports()) != len(islands) {
		t.Errorf("import map %s lists %d modules, want %d", m.Text(), len(m.Imports()), len(islands))
	}
	for _, p := range shell.PageScripts() {
		want = append(want, "'"+p.Integrity+"'")
	}
	slices.Sort(want)
	if got := scriptHashes(csp); !slices.Equal(got, want) {
		t.Errorf("script-src hashes %q, want %q", got, want)
	}
	missing := serve(routes, httptest.NewRequest(http.MethodGet, "/nowhere", nil))
	for _, h := range web.SecurityHeaders {
		if missing.Header().Get(h) != rec.Header().Get(h) {
			t.Errorf("404 %s = %q, want %q", h, missing.Header().Get(h), rec.Header().Get(h))
		}
	}
	if got := serve(routes, httptest.NewRequest(http.MethodGet, "/download", nil)).Header().Get(web.HeaderCSP); !strings.HasPrefix(got, "sandbox") {
		t.Errorf("download CSP %q", got)
	}
}

// Every Action method reads its form body: DELETE and PUT accept a body token,
// refuse unknown fields with 422, and refuse an oversize body with 413.
func TestActionBodyOnEveryMethod(t *testing.T) {
	routes, r, _ := table(t, web.Config{MaxFormBytes: 1024})
	var got atomic.Pointer[renameForm]
	var decls []web.Route
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		d := route("test."+strings.ToLower(m), m, "/"+strings.ToLower(m), web.Action)
		d.Form = &renameForm{}
		d.Handle = func(rq *web.Request) web.Response { got.Store(rq.Form().(*renameForm)); return web.NoContent() }
		decls = append(decls, d)
	}
	register(t, r, routes, decls...)
	send := func(m string, v url.Values) *httptest.ResponseRecorder {
		req := post("/"+strings.ToLower(m), v)
		req.Method = m
		return serve(routes, jsonReq(req))
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		got.Store(nil)
		rec := send(m, url.Values{web.TokenField: {"form-p1"}, "title": {m}})
		if f := got.Load(); rec.Code != http.StatusNoContent || f == nil || f.Title != m {
			t.Errorf("%s: %d %+v %s", m, rec.Code, f, rec.Body)
		}
		rec = send(m, url.Values{web.TokenField: {"form-p1"}, "title": {m}, "admin": {"1"}})
		if rec.Code != http.StatusUnprocessableEntity || problem(t, rec).Code != web.CodeBadRequest {
			t.Errorf("%s unknown field: %d", m, rec.Code)
		}
		rec = send(m, url.Values{web.TokenField: {"form-p1"}, "title": {strings.Repeat("a", 2048)}})
		if rec.Code != http.StatusRequestEntityTooLarge || problem(t, rec).Code != web.CodeBadRequest {
			t.Errorf("%s oversize: %d", m, rec.Code)
		}
		// A header token does not let a streamed oversize body skip the limit.
		req := httptest.NewRequest(m, "/"+strings.ToLower(m), io.MultiReader(strings.NewReader("title="), strings.NewReader(strings.Repeat("a", 2048))))
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", testOrigin)
		req.Header.Set(web.HeaderToken, "form-p1")
		if rec := serve(routes, jsonReq(req)); rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s streamed oversize with header token: %d", m, rec.Code)
		}
	}
}

// An Action takes a multipart/form-data body of fields as it takes a
// url-encoded one, token included: the forgery check still refuses another
// peer's token, a file part is 400 (files go to an Upload), and the size limit
// holds.
func TestActionMultipartForm(t *testing.T) {
	routes, r, _ := table(t, web.Config{MaxFormBytes: 1024})
	var got atomic.Pointer[renameForm]
	d := route("test.multipart", http.MethodPost, "/multipart", web.Action)
	d.Form = &renameForm{}
	d.Handle = func(rq *web.Request) web.Response { got.Store(rq.Form().(*renameForm)); return web.NoContent() }
	register(t, r, routes, d)
	send := func(token, title string, file bool) *httptest.ResponseRecorder {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		mw.WriteField(web.TokenField, token)
		mw.WriteField("title", title)
		if file {
			fw, _ := mw.CreateFormFile("file", "a.txt")
			fw.Write([]byte("x"))
		}
		mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/multipart", &b)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Origin", testOrigin)
		return serve(routes, jsonReq(req))
	}
	if rec := send("form-p1", "hello", false); rec.Code != http.StatusNoContent || got.Load() == nil || got.Load().Title != "hello" {
		t.Fatalf("multipart action: %d %s", rec.Code, rec.Body)
	}
	got.Store(nil)
	if rec := send("form-p2", "hello", false); rec.Code != http.StatusForbidden || problem(t, rec).Code != web.CodeForgery || got.Load() != nil {
		t.Errorf("another peer's token: %d %s", rec.Code, rec.Body)
	}
	if rec := send("form-p1", "hello", true); rec.Code != http.StatusBadRequest || got.Load() != nil {
		t.Errorf("file part: %d %s", rec.Code, rec.Body)
	}
	if rec := send("form-p1", strings.Repeat("a", 2048), false); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize: %d", rec.Code)
	}
}

// An Upload past MaxFormBytes is a 413 Problem with a request id, whether its
// length is declared or streamed, even when the handler stops reading early.
func TestUploadOversize(t *testing.T) {
	routes, r, _ := table(t, web.Config{MaxFormBytes: 1024})
	up := route("test.upload", http.MethodPost, "/upload", web.Upload)
	up.Handle = func(rq *web.Request) web.Response {
		part, err := rq.Multipart().NextPart()
		if err != nil {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
		}
		io.CopyN(io.Discard, part, 10)
		return web.NoContent()
	}
	register(t, r, routes, up)
	build := func(streamed bool) *http.Request {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		mw.WriteField(web.TokenField, "form-p1")
		fw, _ := mw.CreateFormFile("file", "big.bin")
		fw.Write(bytes.Repeat([]byte("x"), 4096))
		mw.Close()
		var body io.Reader = &b
		if streamed {
			body = io.MultiReader(&b)
		}
		req := httptest.NewRequest(http.MethodPost, "/upload", body)
		if streamed {
			req.ContentLength = -1
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Origin", testOrigin)
		return jsonReq(req)
	}
	for _, streamed := range []bool{false, true} {
		rec := serve(routes, build(streamed))
		if rec.Code != http.StatusRequestEntityTooLarge || problem(t, rec).Code != web.CodeBadRequest {
			t.Errorf("streamed=%v: %d %s", streamed, rec.Code, rec.Body)
		}
	}
}

// A Problem whose code does not belong to its status, or a 503 without a retry
// hint, is replaced by 500 web/internal.
func TestProblemCodeMatchesStatus(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	answer := func(name string, p *web.Problem) web.Route {
		d := route("test."+name, http.MethodGet, "/"+name, web.Page)
		d.Handle = func(*web.Request) web.Response { return p }
		return d
	}
	register(t, r, routes,
		answer("mismatch", &web.Problem{Status: http.StatusNotFound, Code: web.CodeForgery}),
		answer("noretry", &web.Problem{Status: http.StatusServiceUnavailable}),
		answer("retry", &web.Problem{Status: http.StatusServiceUnavailable, RetryAfter: 2}),
		answer("held", &web.Problem{Status: http.StatusConflict, Code: web.CodeWriterHeld}))
	for path, want := range map[string]int{"/mismatch": 500, "/noretry": 500, "/retry": 503, "/held": 409} {
		rec := serve(routes, jsonReq(httptest.NewRequest(http.MethodGet, path, nil)))
		p := problem(t, rec)
		if rec.Code != want || (want == 500 && p.Code != web.CodeInternal) {
			t.Errorf("%s: %d %+v, want %d", path, rec.Code, p, want)
		}
	}
}

// The owner of ended sessions may say why a browser is signed out: the words of the
// 401 change, its status and reason do not, no other refusal asks, and an unknown
// browser and a removed explanation get the listener's own words.
func TestRefuseSaysWhyASessionEnded(t *testing.T) {
	routes, _, _ := table(t, web.Config{})
	routes.SetSignedOut(func(req *http.Request) (ui.MsgKey, bool) { return msg.ShareEnded, req.URL.Path == "/known" })
	detail := func(path string, status int, reason herr.Reason) string {
		t.Helper()
		rec := httptest.NewRecorder()
		routes.Refuse(rec, jsonReq(httptest.NewRequest(http.MethodGet, path, nil)), status, reason)
		p := problem(t, rec)
		if rec.Code != status || p.Reason != string(reason) {
			t.Errorf("%s: %d %q, want %d %q", path, rec.Code, p.Reason, status, reason)
		}
		return p.Detail
	}
	ended := msg.T(ui.Req{Lang: "en"}, msg.ShareEnded)
	plain := msg.T(ui.Req{Lang: "en"}, msg.WebRefuseUnauthorized, string(listen.ReasonUnauthorized))
	if got := detail("/known", http.StatusUnauthorized, listen.ReasonUnauthorized); got != ended {
		t.Errorf("a known ended session: %q, want %q", got, ended)
	}
	if got := detail("/other", http.StatusUnauthorized, listen.ReasonUnauthorized); got != plain {
		t.Errorf("an unknown browser: %q, want %q", got, plain)
	}
	if got := detail("/known", http.StatusForbidden, listen.ReasonDenied); got == ended {
		t.Errorf("a denied request says %q", got)
	}
	routes.SetSignedOut(nil)
	if got := detail("/known", http.StatusUnauthorized, listen.ReasonUnauthorized); got != plain {
		t.Errorf("after the explanation is removed: %q, want %q", got, plain)
	}
}

// Every refusal the listener decides is a Problem with a request id and the
// security headers, its reason in a Detail in the request's language: problem+json for a JSON client, a
// #notices fragment for htmx, a page for a navigation; a 503 carries Retry-After.
func TestRefuseRepresentation(t *testing.T) {
	routes, _, _ := table(t, web.Config{})
	for _, c := range []struct {
		status int
		reason herr.Reason
		code   string
		key    msg.Key
	}{
		{http.StatusForbidden, listen.ReasonOrigin, web.CodeForgery, msg.WebRefuseOrigin},
		{http.StatusForbidden, listen.ReasonSource, "", msg.WebRefuseSource},
		{http.StatusForbidden, listen.ReasonHost, "", msg.WebRefuseHost},
		{http.StatusForbidden, listen.ReasonUntrustedPeer, "", msg.WebRefuseUntrustedPeer},
		{http.StatusForbidden, listen.ReasonDenied, web.CodeDenied, msg.WebRefuseDenied},
		{http.StatusBadRequest, listen.ReasonTokenParameter, "", msg.WebRefuseTokenParameter},
		{http.StatusUnauthorized, listen.ReasonUnauthorized, "", msg.WebRefuseUnauthorized},
		{http.StatusInternalServerError, listen.ReasonInternal, web.CodeInternal, msg.WebRefuseInternal},
		{http.StatusServiceUnavailable, listen.ReasonStarting, "", msg.WebRefuseStarting},
		{http.StatusForbidden, "auth/elsewhere", "", msg.WebRefuseOther},
	} {
		for _, lang := range []string{"en", "zh"} {
			req := jsonReq(httptest.NewRequest(http.MethodGet, "/x", nil))
			req.Header.Set("Accept-Language", lang)
			rec := httptest.NewRecorder()
			routes.Refuse(rec, req, c.status, c.reason)
			p := problem(t, rec)
			want := msg.T(ui.Req{Lang: lang}, c.key, string(c.reason))
			if rec.Code != c.status || p.Code != c.code || p.Detail != want || p.Reason != string(c.reason) || !strings.Contains(p.Detail, string(c.reason)) ||
				rec.Header().Get(web.HeaderCSP) == "" {
				t.Errorf("%s json in %s: %d %+v, want detail %q", c.reason, lang, rec.Code, p, want)
			}
		}
		rec := httptest.NewRecorder()
		routes.Refuse(rec, jsonReq(httptest.NewRequest(http.MethodGet, "/x", nil)), c.status, c.reason)
		if retry := rec.Header().Get("Retry-After"); (c.status == http.StatusServiceUnavailable) != (retry != "") {
			t.Errorf("%s: Retry-After %q", c.reason, retry)
		}
		hx := httptest.NewRequest(http.MethodGet, "/x", nil)
		hx.Header.Set("HX-Request", "true")
		rec = httptest.NewRecorder()
		routes.Refuse(rec, hx, c.status, c.reason)
		if rec.Code != c.status || rec.Header().Get("HX-Retarget") != web.Notices || !strings.Contains(rec.Body.String(), string(c.reason)) ||
			!strings.Contains(rec.Body.String(), rec.Header().Get(web.HeaderRequestID)) {
			t.Errorf("%s htmx: %d %v %q", c.reason, rec.Code, rec.Header(), rec.Body)
		}
		rec = httptest.NewRecorder()
		routes.Refuse(rec, httptest.NewRequest(http.MethodGet, "/x", nil), c.status, c.reason)
		if body := rec.Body.String(); rec.Code != c.status || !strings.Contains(body, "<!doctype html>") || !strings.Contains(body, string(c.reason)) ||
			!strings.Contains(body, rec.Header().Get(web.HeaderRequestID)) {
			t.Errorf("%s page: %d %q", c.reason, rec.Code, body)
		}
	}
}

// A request no route takes is a 404 Problem, and a known path on another method a
// 405 Problem with Allow; each has a request id and the security headers.
func TestUnmatchedIsAProblem(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	register(t, r, routes, route("test.page", http.MethodGet, "/page", web.Page))
	for _, c := range []struct {
		method, path string
		status       int
	}{{http.MethodGet, "/nowhere", 404}, {http.MethodPost, "/page", 405}, {http.MethodGet, "/a/../page", 404}} {
		rec := serve(routes, jsonReq(httptest.NewRequest(c.method, c.path, nil)))
		if p := problem(t, rec); rec.Code != c.status || p.Status != c.status || rec.Header().Get(web.HeaderCSP) == "" {
			t.Errorf("%s %s: %d %+v", c.method, c.path, rec.Code, p)
		}
		if c.status == 405 && !strings.Contains(rec.Header().Get("Allow"), http.MethodGet) {
			t.Errorf("405 without Allow: %v", rec.Header())
		}
		page := serve(routes, httptest.NewRequest(c.method, c.path, nil))
		if page.Code != c.status || !strings.Contains(page.Body.String(), "<!doctype html>") {
			t.Errorf("%s %s page: %d %q", c.method, c.path, page.Code, page.Body)
		}
	}
}

// failing is a body that fails after its prefix.
type failing struct{ r io.Reader }

func (f *failing) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, errors.New("connection reset")
	}
	return n, err
}

// An Upload whose unread rest stalls is answered by the handler deadline, not
// held by the client; one whose rest fails to read is 400, not the handler's
// success.
func TestUploadBodyStallsOrFails(t *testing.T) {
	routes, r, _ := table(t, web.Config{HandlerTimeout: 100 * time.Millisecond})
	up := route("test.upload", http.MethodPost, "/upload", web.Upload)
	up.Handle = func(rq *web.Request) web.Response {
		part, err := rq.Multipart().NextPart()
		if err != nil {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
		}
		io.CopyN(io.Discard, part, 4)
		return web.NoContent()
	}
	register(t, r, routes, up)
	prefix := func() (*bytes.Buffer, string) {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		mw.WriteField(web.TokenField, "form-p1")
		fw, _ := mw.CreateFormFile("file", "a.bin")
		fw.Write(bytes.Repeat([]byte("x"), 64))
		return &b, mw.FormDataContentType()
	}
	request := func(body io.Reader, ct string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/upload", body)
		req.ContentLength = -1
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Origin", testOrigin)
		return jsonReq(req)
	}

	b, ct := prefix()
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	go func() { pw.Write(b.Bytes()) }() // and then never more, never closed
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- serve(routes, request(pr, ct)) }()
	select {
	case rec := <-done:
		if rec.Code != http.StatusBadRequest || problem(t, rec).Code != web.CodeBadRequest {
			t.Errorf("stalled body: %d %s", rec.Code, rec.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled body held the answer past the handler deadline")
	}

	b, ct = prefix()
	rec := serve(routes, request(&failing{r: b}, ct))
	if rec.Code != http.StatusBadRequest || problem(t, rec).Code != web.CodeBadRequest {
		t.Errorf("failing body: %d %s", rec.Code, rec.Body)
	}
}

// readBodyServer serves routes on a loopback port, so that a body arrives over a
// real connection.
func readBodyServer(t *testing.T, routes *web.Routes) string {
	t.Helper()
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	return srv.URL
}

// uploadTo sends a form of p1 with a file of n bytes, and tail after the form's
// closing boundary, with no declared length unless declared.
func uploadTo(t *testing.T, target string, n int, tail string, declared bool) (int, web.Problem) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	mw.WriteField(web.TokenField, "form-p1")
	fw, _ := mw.CreateFormFile("file", "a.bin")
	fw.Write(bytes.Repeat([]byte("x"), n))
	mw.Close()
	b.WriteString(tail)
	var body io.Reader = &b
	if !declared {
		body = io.MultiReader(&b)
	}
	return sendUpload(t, target, mw.FormDataContentType(), body)
}

func sendUpload(t *testing.T, target, contentType string, body io.Reader) (int, web.Problem) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Origin", testOrigin)
	resp, err := http.DefaultClient.Do(jsonReq(req))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var p web.Problem
	if resp.StatusCode >= http.StatusBadRequest {
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, p
}

// readParts reads every part of rq's form to its end.
func readParts(rq *web.Request) error {
	for {
		part, err := rq.Multipart().NextPart()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, part); err != nil {
			return err
		}
	}
}

// A handler that reads its form through ReadBody learns there that the body is
// refused, and its answer after an accepted body is sent even past its deadline;
// a route that does not call it is answered as before in both cases.
func TestReadBodyVerdictReachesTheHandler(t *testing.T) {
	routes, r, _ := table(t, web.Config{MaxFormBytes: 1024})
	type seen struct{ first, second *web.Problem }
	got := make(chan seen, 1)
	reading := route("test.reading", http.MethodPost, "/reading", web.Upload)
	reading.Handle = func(rq *web.Request) web.Response {
		first := rq.ReadBody(func() error { return readParts(rq) })
		again := rq.ReadBody(func() error { t.Error("the form was read twice"); return nil })
		got <- seen{first, again}
		if first != nil {
			return first
		}
		return web.NoContent()
	}
	late := route("test.late", http.MethodPost, "/late", web.Upload)
	// The form must be read before the deadline on a busy machine too.
	late.Limits.HandlerTimeout = 5 * time.Second
	late.Handle = func(rq *web.Request) web.Response {
		if p := rq.ReadBody(func() error { return readParts(rq) }); p != nil {
			return p
		}
		<-rq.Context().Done()
		return web.NoContent()
	}
	plain := route("test.plain", http.MethodPost, "/plain", web.Upload)
	plain.Handle = func(rq *web.Request) web.Response {
		if err := readParts(rq); err != nil {
			t.Errorf("the plain route's form: %v", err)
		}
		return web.NoContent()
	}
	plainLate := route("test.plainlate", http.MethodPost, "/plainlate", web.Upload)
	plainLate.Limits.HandlerTimeout = 5 * time.Second
	plainLate.Handle = func(rq *web.Request) web.Response {
		if err := readParts(rq); err != nil {
			t.Errorf("the plain late route's form: %v", err)
		}
		<-rq.Context().Done()
		return web.NoContent()
	}
	register(t, r, routes, reading, late, plain, plainLate)
	base := readBodyServer(t, routes)

	over := strings.Repeat("z", 2048)
	if code, _ := uploadTo(t, base+"/reading", 64, over, false); code != http.StatusRequestEntityTooLarge {
		t.Errorf("bytes past the limit after the form: %d, want 413", code)
	}
	if s := <-got; s.first == nil || s.first.Status != http.StatusRequestEntityTooLarge || s.second != s.first {
		t.Errorf("ReadBody gave the handler %+v, then %+v; want one 413", s.first, s.second)
	}
	if code, p := uploadTo(t, base+"/reading", 64, "within the limit", false); code != http.StatusNoContent {
		t.Errorf("bytes within the limit after the form: %d %+v, want 204", code, p)
	}
	if s := <-got; s.first != nil || s.second != nil {
		t.Errorf("ReadBody of a good body = %+v, then %+v; want nil", s.first, s.second)
	}
	if code, p := uploadTo(t, base+"/late", 64, "", true); code != http.StatusNoContent {
		t.Errorf("an accepted body answered past the deadline: %d %+v, want the handler's 204", code, p)
	}
	if code, _ := uploadTo(t, base+"/plain", 64, over, false); code != http.StatusRequestEntityTooLarge {
		t.Errorf("the plain route past the limit: %d, want 413", code)
	}
	if code, _ := uploadTo(t, base+"/plainlate", 64, "", true); code != http.StatusServiceUnavailable {
		t.Errorf("the plain route past its deadline: %d, want 503", code)
	}
}

// ReadBody refuses a body that is cut off, one that stalls past the handler's
// time and one whose route is removed meanwhile, and returns only after the
// form's reading has; a success the handler answers all the same is replaced.
func TestReadBodyRefusesAnUnfinishedBody(t *testing.T) {
	routes, r, _ := table(t, web.Config{MaxFormBytes: 1024})
	entered := make(chan struct{}, 3)
	verdicts := make(chan *web.Problem, 3)
	up := func(name string, timeout time.Duration) web.Route {
		d := route("test."+name, http.MethodPost, "/"+name, web.Upload)
		d.Limits.HandlerTimeout = timeout
		d.Handle = func(rq *web.Request) web.Response {
			returned := false
			p := rq.ReadBody(func() error {
				defer func() { returned = true }()
				entered <- struct{}{}
				return readParts(rq)
			})
			if !returned {
				t.Errorf("%s: ReadBody returned before the form's reading", name)
			}
			verdicts <- p
			return web.NoContent()
		}
		return d
	}
	register(t, r, routes, up("cut", time.Minute), up("stall", 200*time.Millisecond))
	fiber, err := load(t, r, "removed route", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, up("removed", time.Minute))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	base := readBodyServer(t, routes)
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	mw.WriteField(web.TokenField, "form-p1")
	fw, _ := mw.CreateFormFile("file", "a.bin")
	fw.Write(bytes.Repeat([]byte("x"), 64))

	for _, c := range []struct {
		name   string
		status int
	}{{"cut", http.StatusBadRequest}, {"stall", http.StatusServiceUnavailable}, {"removed", http.StatusServiceUnavailable}} {
		pr, pw := io.Pipe()
		t.Cleanup(func() { pw.Close() })
		go func() {
			pw.Write(b.Bytes())
			if c.name == "cut" {
				pw.Close()
			}
		}()
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			<-entered
			if c.name == "removed" {
				fiber.Dispose()
			}
		}()
		code, _ := sendUpload(t, base+"/"+c.name, mw.FormDataContentType(), pr)
		if p := <-verdicts; code != c.status || p == nil || p.Status != c.status {
			t.Errorf("%s: answered %d, ReadBody gave %+v; want %d", c.name, code, p, c.status)
		}
		<-settled
	}
}

// badSeeker is a download body whose Seek fails.
type badSeeker struct{ io.Reader }

func (badSeeker) Seek(int64, int) (int64, error) { return 0, errors.New("disk gone") }

// The refusals http.ServeContent writes for a seekable Bytes body (an
// unsatisfiable range, a failed If-Match, a failing seek) are Problems for JSON,
// htmx and navigation clients; ranges and conditionals that succeed still do.
//
//dsh:test DH-T-API-2
func TestDownloadRefusalsAreProblems(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	dl := route("test.download", http.MethodGet, "/download", web.Download)
	dl.Handle = func(*web.Request) web.Response {
		return web.Bytes("text/plain", strings.NewReader("0123456789"), web.ETag(`"v1"`))
	}
	broken := route("test.broken", http.MethodGet, "/broken", web.Download)
	broken.Handle = func(*web.Request) web.Response {
		return web.Bytes("text/plain", badSeeker{strings.NewReader("x")})
	}
	register(t, r, routes, dl, broken)
	get := func(path string, header ...string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		return req
	}

	for _, c := range []struct {
		name   string
		req    *http.Request
		status int
		code   string
	}{
		{"range", get("/download", "Range", "bytes=50-60"), http.StatusRequestedRangeNotSatisfiable, ""},
		{"if-match", get("/download", "If-Match", `"v0"`), http.StatusPreconditionFailed, ""},
		{"seek", get("/broken"), http.StatusInternalServerError, web.CodeInternal},
	} {
		rec := serve(routes, jsonReq(c.req.Clone(c.req.Context())))
		if p := problem(t, rec); rec.Code != c.status || p.Status != c.status || p.Code != c.code {
			t.Errorf("%s json = %d %+v, want %d %q", c.name, rec.Code, p, c.status, c.code)
		}
		if c.name == "range" && rec.Header().Get("Content-Range") != "bytes */10" {
			t.Errorf("range Content-Range %q, want bytes */10", rec.Header().Get("Content-Range"))
		}
		htmx := c.req.Clone(c.req.Context())
		htmx.Header.Set("HX-Request", "true")
		rec = serve(routes, htmx)
		if rec.Code != c.status || rec.Header().Get("HX-Retarget") != web.Notices ||
			!strings.Contains(rec.Body.String(), `class="notice notice-error"`) {
			t.Errorf("%s htmx = %d %v %q", c.name, rec.Code, rec.Header(), rec.Body)
		}
		rec = serve(routes, c.req.Clone(c.req.Context()))
		if rec.Code != c.status || !strings.HasPrefix(rec.Body.String(), "<!doctype html>") ||
			rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s page = %d %v %q", c.name, rec.Code, rec.Header(), rec.Body)
		}
	}

	if rec := serve(routes, get("/download", "Range", "bytes=2-4")); rec.Code != http.StatusPartialContent ||
		rec.Body.String() != "234" || rec.Header().Get("Content-Range") != "bytes 2-4/10" {
		t.Errorf("satisfiable range = %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	if rec := serve(routes, get("/download", "If-None-Match", `"v1"`)); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Errorf("matching If-None-Match = %d %q", rec.Code, rec.Body)
	}
	if rec := serve(routes, get("/download", "If-Match", `"v1"`)); rec.Code != http.StatusOK || rec.Body.String() != "0123456789" {
		t.Errorf("matching If-Match = %d %q", rec.Code, rec.Body)
	}
}

// A streamed body that fails after its 200 drops the connection, so a client
// never takes the bytes sent so far for the whole download.
//
//dsh:test DH-T-API-2
func TestDownloadThatFailsMidStreamIsAborted(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	dl := route("test.cut", http.MethodGet, "/cut", web.Download)
	dl.Handle = func(*web.Request) web.Response {
		return web.Bytes("application/octet-stream", io.MultiReader(strings.NewReader(strings.Repeat("x", 64<<10)), iotest.ErrReader(errors.New("disk gone"))))
	}
	register(t, r, routes, dl)
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	res, err := srv.Client().Get(srv.URL + "/cut")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, err := io.ReadAll(res.Body); err == nil {
		t.Fatalf("the cut download reads as %d complete bytes", len(b))
	}
}

// fakeTab records the interests a handler watches.
type fakeTab struct {
	id      string
	watched []string
}

func (f *fakeTab) ID() string { return f.id }
func (f *fakeTab) Watch(topic, key string) error {
	f.watched = append(f.watched, topic+"/"+key)
	return nil
}
func (f *fakeTab) Unwatch(string, string) {}

type fakeTabs map[string]*fakeTab

func (f fakeTabs) Tab(id string, _ access.Principal) (web.Tab, bool) {
	t, ok := f[id]
	return t, ok
}

func (f fakeTabs) NewTab(access.Principal) web.Tab {
	t := &fakeTab{id: fmt.Sprintf("minted%d", len(f))}
	f[t.id] = t
	return t
}

// A page's document carries a tab the table knows: the one the request names
// when known, else one minted at that render, so its first stream does not
// reset; a fragment, and a handler's rq.Tab, are not minted for.
func TestPageMintsItsTab(t *testing.T) {
	routes, r, who := table(t, web.Config{})
	page := route("test.page", http.MethodGet, "/page", web.Page)
	page.Handle = func(*web.Request) web.Response { return web.PageView(mainView, "x", ui.Page{Title: "T"}) }
	register(t, r, routes, page)
	routes.SetLayout(func(_ context.Context, w io.Writer, env ui.Req, _ ui.Page) error {
		_, err := io.WriteString(w, "tab="+env.Tab)
		return err
	})
	tabs := fakeTabs{"t1": &fakeTab{id: "t1"}}
	routes.SetTabs(tabs)
	get := func(path, tab string) string {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if tab != "" {
			req.Header.Set(web.HeaderTab, tab)
		}
		return serve(routes, req).Body.String()
	}
	if got := get("/page", "t1"); got != "tab=t1" {
		t.Errorf("known tab: %q", got)
	}
	for _, named := range []string{"", "gone"} {
		got := get("/page", named)
		if _, ok := tabs[strings.TrimPrefix(got, "tab=")]; !ok || got == "tab=t1" || got == "tab=gone" {
			t.Errorf("tab %q: %q, want a minted tab of the table", named, got)
		}
	}
	n := len(tabs)
	who.Store(nil)
	get("/page", "")
	if len(tabs) != n {
		t.Errorf("a page without a peer minted a tab")
	}
}

// rq.Tab is the tab the X-Dsh-Tab header or the tab= query names; with no tab
// table, or an id it does not know, Watch fails with web.ErrNoTab (I-6).
func TestRequestTab(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	var errs []error
	watch := route("test.watch", http.MethodGet, "/watch", web.Page)
	watch.Handle = func(rq *web.Request) web.Response {
		errs = append(errs, rq.Tab().Watch("session.row", "s1"))
		return web.NoContent()
	}
	register(t, r, routes, watch)
	withHeader := func(id string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/watch", nil)
		req.Header.Set(web.HeaderTab, id)
		return req
	}
	serve(routes, withHeader("t1"))
	tab := &fakeTab{id: "t1"}
	routes.SetTabs(fakeTabs{"t1": tab})
	serve(routes, withHeader("t1"))
	serve(routes, httptest.NewRequest(http.MethodGet, "/watch?tab=t1", nil))
	serve(routes, withHeader("t2"))
	serve(routes, httptest.NewRequest(http.MethodGet, "/watch", nil))
	want := []error{web.ErrNoTab, nil, nil, web.ErrNoTab, web.ErrNoTab}
	if len(errs) != len(want) {
		t.Fatalf("handler ran %d times", len(errs))
	}
	for i := range want {
		if !errors.Is(errs[i], want[i]) || (want[i] == nil && errs[i] != nil) {
			t.Errorf("request %d: %v, want %v", i, errs[i], want[i])
		}
	}
	if !slices.Equal(tab.watched, []string{"session.row/s1", "session.row/s1"}) {
		t.Errorf("watched = %q", tab.watched)
	}
}

var (
	layoutViews = template.Must(ui.Template("web.test").Funcs(template.FuncMap{
		"boom": func() (string, error) { return "", errors.New("boom") },
	}).Parse(`{{define "web.test.main"}}<p>{{.}}</p>{{end}}{{define "web.test.halfway"}}<p>written before {{boom}}</p>{{end}}`))
	mainView    = ui.Register[string]("web.test.main", layoutViews)
	halfwayView = ui.Register[string]("web.test.halfway", layoutViews)
)

// A Page route's full navigation is drawn through the installed layout with its
// page; an htmx request, a Fragment route and no layout get the fragment alone; a
// view or layout that fails writes nothing and answers 500 web/internal
// (DH-T-UICORE-1; TC-08a).
func TestPageLayout(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	page := route("test.page", http.MethodGet, "/page", web.Page)
	page.Handle = func(*web.Request) web.Response {
		return web.PageView(mainView, "<x>", ui.Page{Title: "T", Session: "s1", Cursor: 7})
	}
	frag := route("test.frag", http.MethodGet, "/frag", web.Fragment)
	frag.Handle = func(*web.Request) web.Response { return web.View(mainView, "f") }
	bad := route("test.bad", http.MethodGet, "/bad", web.Page)
	bad.Handle = func(*web.Request) web.Response { return web.View(halfwayView, "b") }
	register(t, r, routes, page, frag, bad)
	get := func(path string, htmx bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		return serve(routes, req)
	}
	if rec := get("/page", false); rec.Code != 200 || rec.Body.String() != "<p>&lt;x&gt;</p>" {
		t.Fatalf("no layout: %d %q", rec.Code, rec.Body)
	}
	var failLayout atomic.Bool
	routes.SetLayout(func(_ context.Context, w io.Writer, env ui.Req, p ui.Page) error {
		if failLayout.Load() {
			return errors.New("layout failed")
		}
		if env.Partial {
			_, err := fmt.Fprintf(w, "partial|%s", p.Main)
			return err
		}
		_, err := fmt.Fprintf(w, "<html>%s|%s|%d|%s|%s</html>", p.Title, p.Session, p.Cursor, env.Lang, p.Main)
		return err
	})
	if rec := get("/page", false); rec.Code != 200 || rec.Body.String() != "<html>T|s1|7|en|<p>&lt;x&gt;</p></html>" {
		t.Errorf("page: %d %q", rec.Code, rec.Body)
	}
	if rec := get("/page", true); rec.Body.String() != "partial|<p>&lt;x&gt;</p>" {
		t.Errorf("htmx page: %q", rec.Body)
	}
	if rec := get("/frag", false); rec.Body.String() != "<p>f</p>" {
		t.Errorf("fragment: %q", rec.Body)
	}
	for _, path := range []string{"/bad", "/page"} {
		failLayout.Store(path == "/page")
		req := jsonReq(httptest.NewRequest(http.MethodGet, path, nil))
		rec := serve(routes, req)
		if p := problem(t, rec); rec.Code != http.StatusInternalServerError || p.Code != web.CodeInternal || strings.Contains(rec.Body.String(), "written before") {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Body)
		}
	}
	routes.SetLayout(nil)
	if rec := get("/page", false); rec.Body.String() != "<p>&lt;x&gt;</p>" {
		t.Errorf("layout removed: %q", rec.Body)
	}
}

// unflushable is a response whose body write succeeds and whose flush to the
// connection fails, as a browser gone before the page reached it.
type unflushable struct{ *httptest.ResponseRecorder }

func (unflushable) FlushError() error { return errors.New("browser gone") }

// A layout's web.AfterDelivery hooks run once its page response is written and
// flushed, and never when the flush fails or the layout fails; outside a
// layout nothing is queued.
func TestAfterDeliveryWaitsForTheResponse(t *testing.T) {
	if web.AfterDelivery(context.Background(), func() {}) {
		t.Fatal("AfterDelivery queued outside a layout")
	}
	routes, r, _ := table(t, web.Config{})
	page := route("test.page", http.MethodGet, "/page", web.Page)
	page.Handle = func(*web.Request) web.Response { return web.PageView(mainView, "x", ui.Page{Title: "T"}) }
	register(t, r, routes, page)
	var delivered atomic.Int32
	var failLayout atomic.Bool
	routes.SetLayout(func(ctx context.Context, w io.Writer, _ ui.Req, p ui.Page) error {
		if !web.AfterDelivery(ctx, func() { delivered.Add(1) }) {
			return errors.New("a layout's context takes no hook")
		}
		if failLayout.Load() {
			return errors.New("layout failed")
		}
		_, err := fmt.Fprint(w, p.Main)
		return err
	})
	req := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/page", nil) }
	routes.ServeHTTP(unflushable{httptest.NewRecorder()}, req())
	failLayout.Store(true)
	routes.ServeHTTP(httptest.NewRecorder(), req())
	if n := delivered.Load(); n != 0 {
		t.Fatalf("%d hooks ran for pages never delivered", n)
	}
	failLayout.Store(false)
	if rec := serve(routes, req()); rec.Code != 200 || delivered.Load() != 1 {
		t.Fatalf("a delivered page (%d) ran %d hooks, want 1", rec.Code, delivered.Load())
	}
}
