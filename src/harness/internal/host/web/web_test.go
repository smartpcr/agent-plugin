package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsconn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func root(t *testing.T) *cordis.Context {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	return r
}

func load(t *testing.T, r *cordis.Context, name string, body func(ctx *cordis.Context) error, inject ...string) (*cordis.Fiber, error) {
	t.Helper()
	f, err := r.Apply(name, body, inject...)
	if err != nil {
		return nil, err
	}
	t.Cleanup(f.Dispose)
	return f, f.Wait()
}

func ok(*web.Request) web.Response { return web.Bytes("text/plain", strings.NewReader("ok")) }

// route is an owner-only route of kind; params are opaque path parameters, named
// by an On rule.
func route(name, method, pattern string, kind web.Kind, params ...string) web.Route {
	rule := access.Owner()
	if len(params) > 0 {
		from := make([]access.From, 0, len(params))
		for _, p := range params {
			from = append(from, access.Opaque(p))
		}
		rule = access.On(from...)
	}
	return web.Route{Name: name, Method: method, Pattern: pattern, Access: rule, Kind: kind, Handle: ok}
}

// withPeer is the Options of an in-process table whose every request comes from
// peer p1.
func withPeer() web.Options {
	return web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return peer("p1"), true }}
}

// A declaration with no effect, and every other refused declaration, fails
// registration with its reason; the table is unchanged, also for the declarations of
// the same call that were valid.
//
//dsh:test DH-T-API-1
func TestUndeclaredRouteRefused(t *testing.T) {
	r := root(t)
	routes := web.New(web.Config{}, withPeer())
	owner := func(name string, decls ...web.Route) error {
		_, err := load(t, r, name, func(ctx *cordis.Context) error {
			_, err := routes.Handle(ctx, decls...)
			return err
		})
		return err
	}
	if err := owner("first", route("session.show", http.MethodGet, "/sessions/{sid}", web.Page, "sid")); err != nil {
		t.Fatal(err)
	}
	before := routes.List()

	undeclared := route("session.prompt", http.MethodPost, "/sessions/{sid}/prompt", web.Action, "sid")
	undeclared.Access = access.Rule{}
	err := owner("undeclared", route("home", http.MethodGet, "/", web.Page), undeclared)
	if !herr.Has(err, web.ReasonUndeclared) {
		t.Fatalf("undeclared access: %v, want %s", err, web.ReasonUndeclared)
	}
	if got := routes.List(); !reflect.DeepEqual(got, before) {
		t.Fatalf("table changed by a refused call: %v, want %v", got, before)
	}

	noServe := route("x.no-serve", http.MethodGet, "/x", web.Page)
	noServe.Handle = nil
	noKind := route("x.no-kind", http.MethodGet, "/x", "")
	anon, _ := access.Public(access.ClassAnonymous, "test")
	publicParam := route("x.a", http.MethodGet, "/x/{id}", web.Page)
	publicParam.Access = anon
	live := route("x.a", http.MethodPost, "/x/{id}", web.Action, "id")
	live.Activation = web.LiveOnly
	badForm := route("x.a", http.MethodPost, "/x", web.Action)
	badForm.Form = struct{ A string }{}
	uploadForm := route("x.a", http.MethodPost, "/x", web.Upload)
	uploadForm.Form = &struct{ A string }{}
	pagePolicy := route("x.a", http.MethodGet, "/x", web.Page)
	pagePolicy.Policy = web.FramePolicy{"worker-src blob:"}
	framePolicy := route("x.a", http.MethodGet, "/x", web.Frame)
	framePolicy.Policy = web.FramePolicy{"script-src 'unsafe-inline'"}
	for _, c := range []struct {
		name   string
		decls  []web.Route
		reason herr.Reason
	}{
		{"no kind", []web.Route{noKind}, web.ReasonUndeclared},
		{"unknown kind", []web.Route{route("x.a", http.MethodGet, "/x", "write")}, web.ReasonInvalid},
		{"socket that posts", []web.Route{route("x.a", http.MethodPost, "/x", web.Socket)}, web.ReasonInvalid},
		{"method outside the kind", []web.Route{route("x.a", http.MethodPost, "/x", web.Page)}, web.ReasonInvalid},
		{"GET that changes", []web.Route{route("x.a", http.MethodGet, "/x", web.Action)}, web.ReasonInvalid},
		{"GET upload", []web.Route{route("x.a", http.MethodGet, "/x", web.Upload)}, web.ReasonInvalid},
		{"POST download", []web.Route{route("x.a", http.MethodPost, "/x", web.Download)}, web.ReasonInvalid},
		{"unbound path parameter", []web.Route{route("x.a", http.MethodGet, "/x/{id}", web.Page)}, web.ReasonInvalid},
		{"path parameter of a public rule", []web.Route{publicParam}, web.ReasonInvalid},
		{"parameter not in the pattern", []web.Route{route("x.a", http.MethodGet, "/x", web.Page, "id")}, web.ReasonInvalid},
		{"activation without a session", []web.Route{live}, web.ReasonInvalid},
		{"form not a struct pointer", []web.Route{badForm}, web.ReasonInvalid},
		{"upload with a form", []web.Route{uploadForm}, web.ReasonInvalid},
		{"policy off a frame", []web.Route{pagePolicy}, web.ReasonInvalid},
		{"policy outside the list", []web.Route{framePolicy}, web.ReasonInvalid},
		{"unbound path parameter", []web.Route{route("x.a", http.MethodGet, "/x/{id}", web.Page)}, web.ReasonInvalid},
		{"parameter not in the pattern", []web.Route{route("x.a", http.MethodGet, "/x", web.Page, "id")}, web.ReasonInvalid},
		{"bad name", []web.Route{route("X A", http.MethodGet, "/x", web.Page)}, web.ReasonInvalid},
		{"no handler", []web.Route{noServe}, web.ReasonInvalid},
		{"relative pattern", []web.Route{route("x.a", http.MethodGet, "x", web.Page)}, web.ReasonInvalid},
		{"trailing slash", []web.Route{route("x.a", http.MethodGet, "/x/", web.Page)}, web.ReasonInvalid},
		{"duplicate name", []web.Route{route("session.show", http.MethodGet, "/x", web.Page)}, web.ReasonTaken},
		{"duplicate pattern", []web.Route{route("x.a", http.MethodGet, "/sessions/{sid}", web.Page, "sid")}, web.ReasonTaken},
		{"duplicate in one call", []web.Route{route("x.a", http.MethodGet, "/x", web.Page), route("x.a", http.MethodGet, "/y", web.Page)}, web.ReasonTaken},
		{"conflicting pattern", []web.Route{route("x.a", http.MethodGet, "/sessions/{id}", web.Page, "id")}, web.ReasonInvalid},
	} {
		if err := owner(c.name, c.decls...); !herr.Has(err, c.reason) {
			t.Errorf("%s: %v, want %s", c.name, err, c.reason)
		}
		if got := routes.List(); !reflect.DeepEqual(got, before) {
			t.Errorf("%s: table changed: %v", c.name, got)
		}
	}
	if _, err := routes.Handle(nil, route("x.a", http.MethodGet, "/x", web.Page)); err == nil {
		t.Error("a registration with no owner was accepted")
	}
}

type peer string

func (p peer) ID() string                { return string(p) }
func (peer) Principal() access.Principal { return access.OwnerPrincipal() }
func (peer) Context() context.Context    { return context.Background() }
func (p peer) FormToken() string         { return "form-" + string(p) }

// host loads host.listen on 127.0.0.1:0, an admit-all fake and host.web, and
// returns the table and the listener's origin. Each pause, if any, runs inside the
// fake's authentication of every request, after the listener's stream decision.
func host(t *testing.T, r *cordis.Context, pause ...func()) (*web.Routes, string) {
	t.Helper()
	lf, err := r.Use(listen.Component, listen.Config{Port: new(uint16(0))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lf.Dispose)
	if err := lf.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := load(t, r, "fake auth", func(ctx *cordis.Context) error {
		_, err := listen.Authenticate.On(ctx, func(*cordis.Context, *listen.Credentials) (listen.Peer, bool, error) {
			for _, p := range pause {
				p()
			}
			return peer("p1"), true, nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if af, err := r.Use(access.Component, cordis.None{}); err != nil || af.Wait() != nil {
		t.Fatalf("load host.access: %v", err)
	}
	wf, err := r.Use(web.Component, web.Config{UnloadGrace: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wf.Dispose)
	if err := wf.Wait(); err != nil {
		t.Fatal(err)
	}
	var routes *web.Routes
	var origin string
	if _, err := load(t, r, "get", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		origin = l.Origin()
		routes, err = web.Key.Get(ctx)
		return err
	}, listen.Key.Name(), web.Key.Name()); err != nil {
		t.Fatal(err)
	}
	if routes == nil {
		t.Fatal("host.web provided no table")
	}
	return routes, origin
}

func client(t *testing.T) *http.Client {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func status(t *testing.T, c *http.Client, url string) (int, string) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// A slow handler serving a request on the loopback listener has its context
// cancelled, with ErrUnloaded as the cause, when its component is disposed; the
// dispose returns once the handler has, and the next request is 404.
//
//dsh:test DH-T-API-1
func TestCleanupCancelsInFlight(t *testing.T) {
	r := root(t)
	routes, origin := host(t, r)

	started, cause := make(chan struct{}), make(chan error, 1)
	slow := web.Route{Name: "slow.show", Method: http.MethodGet, Pattern: "/slow/{id}", Kind: web.Stream,
		Access: access.On(access.Opaque("id")),
		Handle: func(rq *web.Request) web.Response {
			if rq.Param("id") != "7" {
				t.Errorf("path value %q, want 7", rq.Param("id"))
			}
			if rq.Peer() == nil {
				t.Error("no peer on the request")
			}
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
	f, err := load(t, r, "slow routes", func(ctx *cordis.Context) error {
		k, err := web.Key.Get(ctx)
		if err != nil {
			return err
		}
		_, err = k.Handle(ctx, slow)
		return err
	}, web.Key.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got := routes.List(); len(got) != 1 || got[0].Name != "slow.show" {
		t.Fatalf("table %v, want slow.show", got)
	}

	c := client(t)
	resp, err := c.Get(origin + "/slow/7")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	<-started

	f.Dispose()
	select {
	case err := <-cause:
		if !errors.Is(err, web.ErrUnloaded) {
			t.Fatalf("handler context cause %v, want %v", err, web.ErrUnloaded)
		}
	default:
		t.Fatal("dispose returned before the handler did")
	}
	io.Copy(io.Discard, resp.Body)

	if code, _ := status(t, c, origin+"/slow/7"); code != http.StatusNotFound {
		t.Fatalf("after dispose: %d, want 404", code)
	}
	if got := routes.List(); len(got) != 0 {
		t.Fatalf("table after dispose %v, want empty", got)
	}
}

// Disposing the returned effect removes only its own routes; the root path is the
// root alone, a GET route answers HEAD, and only Stream routes stream.
func TestEffectHandleAndDispatch(t *testing.T) {
	r := root(t)
	routes, origin := host(t, r)
	var home, events *cordis.EffectHandle
	if _, err := load(t, r, "routes", func(ctx *cordis.Context) (err error) {
		if home, err = routes.Handle(ctx, route("home", http.MethodGet, "/", web.Page)); err != nil {
			return err
		}
		events, err = routes.Handle(ctx, route("events", http.MethodGet, "/events", web.Stream))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := client(t)
	if code, body := status(t, c, origin+"/"); code != http.StatusOK || body != "ok" {
		t.Fatalf("GET /: %d %q", code, body)
	}
	if code, _ := status(t, c, origin+"/other"); code != http.StatusNotFound {
		t.Fatalf("GET /other: %d, want 404", code)
	}
	if resp, err := c.Head(origin + "/"); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD /: %v %v", resp, err)
	}
	ev, _ := http.NewRequest(http.MethodGet, origin+"/events", nil)
	hm, _ := http.NewRequest(http.MethodGet, origin+"/", nil)
	if !routes.Streams(ev) || routes.Streams(hm) {
		t.Fatal("Streams reports the wrong routes")
	}

	home.Dispose()
	if code, _ := status(t, c, origin+"/"); code != http.StatusNotFound {
		t.Fatalf("GET / after dispose: %d, want 404", code)
	}
	if got := routes.List(); len(got) != 1 || got[0].Name != "events" || !events.Alive() {
		t.Fatalf("table %v, want events alone", got)
	}
}

// The listener decides whether a request streams before it authenticates it. A Read
// route replaced by a Stream route at the same path while a request is being
// authenticated must not run the Stream handler under the old non-stream decision
// (ungated, compressible): it is refused 503 before the handler runs. The next
// request, decided over the new table, streams.
//
//dsh:test DH-T-API-1
func TestStreamDecisionPinnedAcrossSwap(t *testing.T) {
	r := root(t)
	var armed atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	routes, origin := host(t, r, func() {
		if armed.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
	})
	read, err := load(t, r, "read route", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, route("x.read", http.MethodGet, "/x", web.Page))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan struct{}, 2)
	c := client(t)
	codes := make(chan int, 1)
	armed.Store(true)
	requested := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		<-requested
	})
	go func() {
		defer close(requested)
		resp, err := c.Get(origin + "/x")
		if err != nil {
			codes <- -1
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		codes <- resp.StatusCode
	}()
	<-entered // the listener has decided "not a stream" over the table holding x.read

	read.Dispose()
	if _, err := load(t, r, "stream route", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, web.Route{Name: "x.stream", Method: http.MethodGet, Pattern: "/x", Kind: web.Stream,
			Access: access.Owner(),
			Handle: func(rq *web.Request) web.Response {
				if s, ok := listen.Streaming(rq.Context()); !ok || !s {
					t.Errorf("stream handler ran with stream decision %v, %v", s, ok)
				}
				ran <- struct{}{}
				return web.Hijack(func(w http.ResponseWriter) { io.WriteString(w, "stream") })
			}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if code := <-codes; code != http.StatusServiceUnavailable {
		t.Fatalf("request decided over the old table: %d, want 503", code)
	}
	select {
	case <-ran:
		t.Fatal("the stream handler ran under a non-stream decision")
	default:
	}
	if code, body := status(t, c, origin+"/x"); code != http.StatusOK || body != "stream" {
		t.Fatalf("request over the new table: %d %q, want 200 stream", code, body)
	}
}

// Concurrent registrations, dispatch and removals: a reader never sees a batch
// partially published, of two conflicting registrations exactly one succeeds, and
// an unrelated route keeps serving through every swap and cleanup.
func TestConcurrentPublication(t *testing.T) {
	r := root(t)
	routes := web.New(web.Config{}, withPeer())
	handle := func(name string, decls ...web.Route) (*cordis.Fiber, error) {
		var herrs error
		f, err := r.Apply(name, func(ctx *cordis.Context) error {
			_, herrs = routes.Handle(ctx, decls...)
			return herrs
		})
		if err != nil {
			return nil, err
		}
		f.Wait()
		return f, herrs
	}
	stable, err := handle("stable", route("stable", http.MethodGet, "/stable", web.Page))
	if err != nil {
		t.Fatal(err)
	}
	defer stable.Dispose()

	const batches, rounds, contested = 8, 15, 8
	stop := make(chan struct{})
	readerDone := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
		<-readerDone
	})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			names := map[string]bool{}
			for _, info := range routes.List() {
				names[info.Name] = true
			}
			if !names["stable"] {
				t.Error("the unrelated route left the table")
				return
			}
			for i := range batches {
				if a, b := names[fmt.Sprintf("b%d.a", i)], names[fmt.Sprintf("b%d.b", i)]; a != b {
					t.Errorf("batch %d partially visible: a=%v b=%v", i, a, b)
					return
				}
			}
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stable", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("GET /stable during swaps: %d", rec.Code)
				return
			}
		}
	}()

	var wg sync.WaitGroup
	for i := range batches {
		wg.Go(func() {
			for n := range rounds {
				f, err := handle(fmt.Sprintf("batch %d/%d", i, n),
					route(fmt.Sprintf("b%d.a", i), http.MethodGet, fmt.Sprintf("/b%d/a", i), web.Page),
					route(fmt.Sprintf("b%d.b", i), http.MethodPost, fmt.Sprintf("/b%d/b", i), web.Action))
				if err != nil {
					t.Errorf("batch %d round %d: %v", i, n, err)
					return
				}
				f.Dispose()
			}
		})
	}
	var won [contested]atomic.Int32
	var keep sync.Mutex
	var kept []*cordis.Fiber
	for k := range contested {
		for _, side := range []string{"x", "y"} {
			wg.Go(func() {
				f, err := handle(fmt.Sprintf("contest %d %s", k, side),
					route(fmt.Sprintf("c%d.%s", k, side), http.MethodGet, fmt.Sprintf("/c%d", k), web.Page))
				if err == nil {
					won[k].Add(1)
				} else if !herr.Has(err, web.ReasonTaken) {
					t.Errorf("contest %d %s: %v, want %s", k, side, err, web.ReasonTaken)
				}
				if f != nil {
					keep.Lock()
					kept = append(kept, f)
					keep.Unlock()
				}
			})
		}
	}
	wg.Wait()
	close(stop)
	<-readerDone

	for k := range contested {
		if n := won[k].Load(); n != 1 {
			t.Errorf("contest %d: %d registrations succeeded, want 1", k, n)
		}
	}
	got := map[string]bool{}
	for _, info := range routes.List() {
		got[info.Name] = true
	}
	if len(got) != 1+contested || !got["stable"] {
		t.Fatalf("table after the run %v, want stable and one route per contest", got)
	}
	for _, f := range kept {
		f.Dispose()
	}
	if got := routes.List(); len(got) != 1 || got[0].Name != "stable" {
		t.Fatalf("table after cleanup %v, want stable alone", got)
	}
}

// On the loopback listener, a form POST from a foreign origin is refused by the
// listener as a 403 web/forgery Problem, and a 2 MiB body with a valid token is
// 413; each Problem carries a request id (TC-02s).
//
//dsh:test DH-T-API-2
func TestForgeryAndOversizeOnSocket(t *testing.T) {
	r := root(t)
	_, origin := host(t, r)
	var calls atomic.Int32
	act := route("test.act", http.MethodPost, "/act", web.Action)
	act.Handle = func(*web.Request) web.Response { calls.Add(1); return web.NoContent() }
	if _, err := load(t, r, "act routes", func(ctx *cordis.Context) error {
		k, err := web.Key.Get(ctx)
		if err != nil {
			return err
		}
		_, err = k.Handle(ctx, act)
		return err
	}, web.Key.Name()); err != nil {
		t.Fatal(err)
	}
	c := client(t)
	send := func(from string, body string) (int, web.Problem) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, origin+"/act", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Origin", from)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var p web.Problem
		if ct := resp.Header.Get("Content-Type"); ct != web.MediaProblem {
			t.Fatalf("content type %q, want %s", ct, web.MediaProblem)
		}
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
			t.Fatal(err)
		}
		if p.RequestID == "" || p.RequestID != resp.Header.Get(web.HeaderRequestID) {
			t.Errorf("request id %q, header %q", p.RequestID, resp.Header.Get(web.HeaderRequestID))
		}
		if resp.Header.Get("Content-Security-Policy") == "" {
			t.Error("refusal without the security headers")
		}
		return resp.StatusCode, p
	}
	token := web.TokenField + "=form-p1"
	if code, p := send("http://evil.example", token); code != http.StatusForbidden || p.Code != web.CodeForgery {
		t.Errorf("foreign origin: %d %+v, want 403 %s", code, p, web.CodeForgery)
	}
	big := token + "&title=" + strings.Repeat("a", 2<<20)
	if code, p := send(origin, big); code != http.StatusRequestEntityTooLarge || p.Code != web.CodeBadRequest {
		t.Errorf("2 MiB body: %d %+v, want 413", code, p)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("handler ran %d times", n)
	}
}

// On the loopback listener, the refusals admission makes before any route is
// looked at -- a foreign Host, a malformed token parameter -- carry the
// six security headers and are Problems with a request id and the listener's reason.
//
//dsh:test DH-T-API-2
func TestListenerRefusalsCarryTheHeaderSet(t *testing.T) {
	r := root(t)
	_, origin := host(t, r)
	c := client(t)
	for _, tc := range []struct {
		path, host string
		status     int
		reason     herr.Reason
		key        msg.Key
	}{
		{"/", "evil.example", http.StatusForbidden, listen.ReasonHost, msg.WebRefuseHost},
		{"/?token=a&token=b", "", http.StatusBadRequest, listen.ReasonTokenParameter, msg.WebRefuseTokenParameter},
	} {
		req, _ := http.NewRequest(http.MethodGet, origin+tc.path, nil)
		if tc.host != "" {
			req.Host = tc.host
		}
		req.Header.Set("Accept", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var p web.Problem
		err = json.NewDecoder(resp.Body).Decode(&p)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tc.status || p.Detail != msg.T(ui.Req{Lang: "en"}, tc.key, string(tc.reason)) || p.Reason != string(tc.reason) || p.RequestID == "" ||
			p.RequestID != resp.Header.Get(web.HeaderRequestID) {
			t.Errorf("%s (Host %q): %d %+v %v", tc.path, tc.host, resp.StatusCode, p, err)
		}
		for _, h := range web.SecurityHeaders {
			if resp.Header.Get(h) == "" {
				t.Errorf("%s: no %s", tc.path, h)
			}
		}
	}
}

// The mounted table decides with the host.access service the tree provides: a
// kind registered through access.Key is one the mounted request's filter knows
// (C58 depends on C59; no second, private service).
func TestMountedTableUsesTheProvidedAccessService(t *testing.T) {
	r := root(t)
	routes, origin := host(t, r)
	notes := web.Route{Name: "note.list", Method: http.MethodGet, Pattern: "/notes", Kind: web.Fragment,
		Access: access.On(), Handle: func(rq *web.Request) web.Response {
			return web.Bytes("text/plain", strings.NewReader(fmt.Sprint(rq.Filter("note").Allows("n1"))))
		}}
	register(t, r, routes, notes)
	c := client(t)
	if code, body := status(t, c, origin+"/notes"); code != http.StatusOK || body != "false" {
		t.Fatalf("before RegisterKind: %d %q, want 200 false", code, body)
	}
	svc, err := access.Key.Get(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterKind(access.Kind{Name: "note"}); err != nil {
		t.Fatal(err)
	}
	if code, body := status(t, c, origin+"/notes"); code != http.StatusOK || body != "true" {
		t.Fatalf("after RegisterKind on access.Key: %d %q, want 200 true", code, body)
	}
}

// A Socket route upgrades through the listener when the upgrade is same-origin and
// is refused 403 web/forgery when it comes from another origin, before its handler
// runs (api.md §6.2 (c), DH-T-API-25 "a cross-origin socket upgrade is refused").
func TestSocketUpgradeIsSameOriginOnly(t *testing.T) {
	r := root(t)
	routes, origin := host(t, r)
	var served atomic.Int32
	sock := route("x.socket", http.MethodGet, "/sock", web.Socket)
	sock.Handle = func(rq *web.Request) web.Response {
		return web.Upgrade(func(w http.ResponseWriter, req *http.Request) {
			served.Add(1)
			c, err := wsconn.Accept(w, req, wsconn.Limits{})
			if err != nil {
				return
			}
			down := make(chan []byte, 1)
			down <- []byte("hello")
			close(down)
			_ = c.Run(rq.Context(), nil, down)
		})
	}
	if _, err := load(t, r, "socket", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sock)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ws := "ws" + strings.TrimPrefix(origin, "http") + "/sock"
	dial := func(from string) (*wsconn.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return wsconn.Dial(ctx, ws, wsconn.DialOptions{Client: client(t), Header: http.Header{"Origin": {from}}})
	}
	if _, resp, err := dial("http://evil.example"); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin upgrade: %v %v, want 403", resp, err)
	}
	if n := served.Load(); n != 0 {
		t.Fatalf("the handler ran %d times for a refused upgrade", n)
	}
	c, _, err := dial(origin)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if got, err := c.Receive(ctx); err != nil || string(got) != "hello" {
		t.Fatalf("receive = %q %v, want hello", got, err)
	}
}
