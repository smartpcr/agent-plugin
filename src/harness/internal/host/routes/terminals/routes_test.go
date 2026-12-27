package terminals_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/terminals"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm/usertermtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsconn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

var (
	owner = peer{access.OwnerPrincipal()}
	guest = peer{access.Principal{Kind: "guest", ID: "g1"}}
)

// sessions resolves s1; any other session is unknown.
type sessions struct{}

func (sessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

type env struct {
	tok  string
	srv  *httptest.Server
	svc  *userterm.Service
	echo *usertermtest.Echo
	// terms is the world service svc runs over, where an agent opens its own.
	terms *terminal.Service
}

func newEnv(t *testing.T) *env { t.Helper(); return newEnvAs(t, owner) }

func newEnvAs(t *testing.T, p peer) *env {
	t.Helper()
	echo := &usertermtest.Echo{}
	terms := terminal.New(map[string]terminal.Backend{"echo": echo}, terminal.Options{})
	t.Cleanup(func() { _ = terms.Shutdown(context.Background()) })
	svc := userterm.New(terms, userterm.Options{Type: "echo"})
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return p, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, terminals.Routes(terminals.Deps{Terms: func() (*userterm.Service, bool) { return svc, true }, Log: t.Logf})...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	e := &env{srv: srv, svc: svc, echo: echo, terms: terms, tok: p.FormToken()}
	origin = e.srv.URL
	return e
}

func (e *env) post(t *testing.T, path string, fields url.Values) (int, string) {
	t.Helper()
	if fields == nil {
		fields = url.Values{}
	}
	fields.Set(web.TokenField, e.tok)
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(fields.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("Accept", "application/json")
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (e *env) dial(t *testing.T, path string) (*wsconn.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return wsconn.Dial(ctx, "ws"+strings.TrimPrefix(e.srv.URL, "http")+path,
		wsconn.DialOptions{Client: e.srv.Client(), Header: http.Header{"Origin": {e.srv.URL}}})
}

func (e *env) attach(t *testing.T) *wsconn.Conn {
	t.Helper()
	c, _, err := e.dial(t, "/api/terminals/s1/t1/socket")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// receiveUntil reads messages until their bytes contain want.
func receiveUntil(t *testing.T, c *wsconn.Conn, want string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got strings.Builder
	for !strings.Contains(got.String(), want) {
		p, err := c.Receive(ctx)
		if err != nil {
			t.Fatalf("waiting for %q, have %q: %v", want, got.String(), err)
		}
		got.Write(p)
	}
	return got.String()
}

// closeCode reads until the socket closes and returns its close code.
func closeCode(t *testing.T, c *wsconn.Conn) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if _, err := c.Receive(ctx); err != nil {
			return wsconn.CloseCode(err)
		}
	}
}

func waitUnheld(t *testing.T, svc *userterm.Service) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); <-tick.C {
		if l := svc.List("s1"); len(l) == 1 && l[0].Holds == 0 {
			return
		}
	}
	t.Fatal("the socket's hold outlived it")
}

// TestATerminalSurvivesAReloadAndIsCleanedUp is DH-T-API-23 over the routes:
// create is idempotent by id, an attach restores the screen and then streams,
// a bad message closes with 1011, and close ends the socket (1000) and the
// program, after which the id is refused.
func TestATerminalSurvivesAReloadAndIsCleanedUp(t *testing.T) {
	e := newEnv(t)
	for range 2 {
		status, body := e.post(t, "/api/terminals/s1", url.Values{"id": {"t1"}, "cols": {"100"}, "rows": {"30"}})
		var in userterm.Info
		if status != http.StatusOK || json.Unmarshal([]byte(body), &in) != nil || in.ID != "t1" || in.Cols != 100 {
			t.Fatalf("create = %d %s", status, body)
		}
	}
	if e.echo.Started() != 1 {
		t.Fatalf("two creates of t1 started %d programs", e.echo.Started())
	}

	c := e.attach(t)
	if err := c.Send(context.Background(), append([]byte{terminals.MsgInput}, "echo hi"...)); err != nil {
		t.Fatal(err)
	}
	receiveUntil(t, c, "echo hi")
	_ = c.Close() // the page reloads
	waitUnheld(t, e.svc)

	c = e.attach(t)
	if got := receiveUntil(t, c, "echo hi"); !strings.HasPrefix(got, "echo hi") {
		t.Fatalf("the reattached screen = %q", got)
	}
	if err := c.Send(context.Background(), []byte{terminals.MsgResize, 0, 120, 0, 40}); err != nil {
		t.Fatal(err)
	}
	if err := c.Send(context.Background(), []byte{9, 'x'}); err != nil {
		t.Fatal(err)
	}
	if code := closeCode(t, c); code != 1011 {
		t.Fatalf("a bad message closed with %d, want 1011", code)
	}
	waitUnheld(t, e.svc)
	if l := e.svc.List("s1"); l[0].Cols != 120 || l[0].Rows != 40 {
		t.Fatalf("after resize %+v", l[0])
	}

	c = e.attach(t)
	receiveUntil(t, c, "echo hi")
	if status, body := e.post(t, "/api/terminals/s1/t1/close", nil); status != http.StatusNoContent {
		t.Fatalf("close = %d %s", status, body)
	}
	if code := closeCode(t, c); code != 1000 {
		t.Fatalf("the ended terminal's socket closed with %d, want 1000", code)
	}
	if e.echo.Running() != 0 || len(e.svc.List("s1")) != 0 {
		t.Fatalf("after close: %d running, roster %+v", e.echo.Running(), e.svc.List("s1"))
	}
	if status, _ := e.post(t, "/api/terminals/s1", url.Values{"id": {"t1"}}); status != http.StatusConflict {
		t.Fatalf("re-create of a closed id = %d, want 409", status)
	}
	if _, resp, err := e.dial(t, "/api/terminals/s1/t1/socket"); err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("attach to a closed terminal: %v %v, want 409", resp, err)
	}
}

// TestAMessageRacingTheCloseKeepsTheEndedClose: input and resize sent while the
// terminal closes are dropped, not typed, and the socket still ends 1000 (the
// page shows "ended"), not 1011, after which the page would reattach to a
// closed terminal and be answered 409.
func TestAMessageRacingTheCloseKeepsTheEndedClose(t *testing.T) {
	e := newEnv(t)
	if status, body := e.post(t, "/api/terminals/s1", url.Values{"id": {"t1"}}); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	c := e.attach(t)
	ctx := context.Background()
	if err := c.Send(ctx, append([]byte{terminals.MsgInput}, "before"...)); err != nil {
		t.Fatal(err)
	}
	receiveUntil(t, c, "before")
	e.echo.FailCloses.Store(1) // the close is under way: the program still runs
	if status, _ := e.post(t, "/api/terminals/s1/t1/close", nil); status == http.StatusNoContent {
		t.Fatal("the first close succeeded although the program's close failed")
	}
	if err := c.Send(ctx, append([]byte{terminals.MsgInput}, "late"...)); err != nil {
		t.Fatal(err)
	}
	if err := c.Send(ctx, []byte{terminals.MsgResize, 0, 120, 0, 40}); err != nil {
		t.Fatal(err)
	}
	if status, body := e.post(t, "/api/terminals/s1/t1/close", nil); status != http.StatusNoContent {
		t.Fatalf("close = %d %s", status, body)
	}
	var got strings.Builder
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		p, err := c.Receive(rctx)
		if err != nil {
			if code := wsconn.CloseCode(err); code != 1000 {
				t.Fatalf("the socket closed with %d (%v), want 1000: the terminal ended", code, err)
			}
			break
		}
		got.Write(p)
	}
	if strings.Contains(got.String(), "late") {
		t.Fatalf("input typed while the terminal closed reached it: %q", got.String())
	}
}

// TestATypedAttachToAClosedTerminalEnds: the page's socket (?ctl=1) attaching
// to a terminal that is closing or closed (its tab closed while its island
// still loaded) is accepted and closed 1000, which the page shows as "ended";
// a refused handshake the page cannot read, the browser logs as an error and
// the island answers by reattaching. An untyped attach is still answered 409,
// and neither holds the terminal.
func TestATypedAttachToAClosedTerminalEnds(t *testing.T) {
	e := newEnv(t)
	if status, body := e.post(t, "/api/terminals/s1", url.Values{"id": {"t1"}}); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	ended := func(when string) {
		t.Helper()
		c, resp, err := e.dial(t, "/api/terminals/s1/t1/socket?ctl=1")
		if err != nil {
			t.Fatalf("a typed attach %s: %v %v, want a socket", when, resp, err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if code := closeCode(t, c); code != 1000 {
			t.Fatalf("a typed attach %s closed with %d, want 1000", when, code)
		}
		if _, resp, err := e.dial(t, "/api/terminals/s1/t1/socket"); err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
			t.Fatalf("an untyped attach %s: %v %v, want 409", when, resp, err)
		}
	}
	e.echo.FailCloses.Store(1) // the close is under way: the program still runs
	if status, _ := e.post(t, "/api/terminals/s1/t1/close", nil); status == http.StatusNoContent {
		t.Fatal("the first close succeeded although the program's close failed")
	}
	ended("while the terminal closes")
	if l := e.svc.List("s1"); len(l) != 1 || l[0].Holds != 0 {
		t.Fatalf("an attach while the terminal closes holds it: %+v", l)
	}
	if status, body := e.post(t, "/api/terminals/s1/t1/close", nil); status != http.StatusNoContent {
		t.Fatalf("close = %d %s", status, body)
	}
	ended("after the close")
}

// TestASupersededSocketIsAViewer: the latest attachment owns input and resize;
// an earlier socket still sees output, but what it types or resizes is dropped.
func TestASupersededSocketIsAViewer(t *testing.T) {
	e := newEnv(t)
	if status, body := e.post(t, "/api/terminals/s1", url.Values{"id": {"t1"}}); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	old := e.attach(t)
	latest := e.attach(t)
	ctx := context.Background()
	if err := old.Send(ctx, append([]byte{terminals.MsgInput}, "ignored"...)); err != nil {
		t.Fatal(err)
	}
	if err := old.Send(ctx, []byte{terminals.MsgResize, 0, 120, 0, 40}); err != nil {
		t.Fatal(err)
	}
	if err := latest.Send(ctx, append([]byte{terminals.MsgInput}, "mine"...)); err != nil {
		t.Fatal(err)
	}
	receiveUntil(t, old, "mine")
	if err := old.Send(ctx, []byte{9}); err != nil { // processed after the earlier messages
		t.Fatal(err)
	}
	if code := closeCode(t, old); code != 1011 {
		t.Fatalf("the viewer closed with %d, want 1011 for its bad message", code)
	}
	if err := latest.Send(ctx, append([]byte{terminals.MsgInput}, "!"...)); err != nil {
		t.Fatal(err)
	}
	if got := receiveUntil(t, latest, "mine!"); strings.Contains(got, "ignored") {
		t.Fatalf("the superseded socket typed: %q", got)
	}
	if l := e.svc.List("s1"); l[0].Cols != 80 || l[0].Rows != 24 {
		t.Fatalf("the superseded socket resized: %+v", l[0])
	}
}

// awaitControl reads a typed socket's frames until the Control want.
func awaitControl(t *testing.T, c *wsconn.Conn, want terminals.Control) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		p, err := c.Receive(ctx)
		if err != nil {
			t.Fatalf("waiting for the control %+v: %v", want, err)
		}
		if len(p) == 0 || (p[0] != terminals.FrameOutput && p[0] != terminals.FrameControl) {
			t.Fatalf("an untyped frame %q", p)
		}
		if p[0] == terminals.FrameControl {
			var ctl terminals.Control
			if err := json.Unmarshal(p[1:], &ctl); err != nil {
				t.Fatal(err)
			}
			if ctl == want {
				return
			}
		}
	}
}

// TestATypedSocketKnowsWhetherItOwnsInput: a ?ctl=1 socket is told it owns
// input, that a later attach took it, and the size the owner set, which a
// viewer follows.
func TestATypedSocketKnowsWhetherItOwnsInput(t *testing.T) {
	e := newEnv(t)
	if status, body := e.post(t, "/api/terminals/s1", url.Values{"id": {"t1"}}); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	typed := func() *wsconn.Conn {
		c, _, err := e.dial(t, "/api/terminals/s1/t1/socket?ctl=1")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	first := typed()
	awaitControl(t, first, terminals.Control{Owner: true, Cols: 80, Rows: 24})
	second := typed()
	awaitControl(t, second, terminals.Control{Owner: true, Cols: 80, Rows: 24})
	awaitControl(t, first, terminals.Control{Owner: false, Cols: 80, Rows: 24})
	if err := second.Send(context.Background(), []byte{terminals.MsgResize, 0, 97, 0, 23}); err != nil {
		t.Fatal(err)
	}
	awaitControl(t, first, terminals.Control{Owner: false, Cols: 97, Rows: 23})
	_ = second.Close() // the owner goes: the viewer takes over
	awaitControl(t, first, terminals.Control{Owner: true, Cols: 97, Rows: 23})
}

func TestACrossOriginAttachIsRefused(t *testing.T) {
	e := newEnv(t)
	if status, body := e.post(t, "/api/terminals/s1", url.Values{"id": {"t1"}}); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := wsconn.Dial(ctx, "ws"+strings.TrimPrefix(e.srv.URL, "http")+"/api/terminals/s1/t1/socket",
		wsconn.DialOptions{Client: e.srv.Client(), Header: http.Header{"Origin": {"http://evil.example"}}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin attach: %v %v, want 403", resp, err)
	}
	if l := e.svc.List("s1"); l[0].Holds != 0 {
		t.Fatal("a refused attach holds the terminal")
	}
}

// TestOnlyTheOwnerReachesTerminals: a terminal is the person's own shell, so a
// principal another policy lets into the session is still refused.
func TestOnlyTheOwnerReachesTerminals(t *testing.T) {
	e := newEnvAs(t, guest)
	if status, _ := e.post(t, "/api/terminals/s1", url.Values{"id": {"t1"}}); status != http.StatusForbidden {
		t.Fatalf("a guest's create = %d, want 403", status)
	}
	if _, err := e.svc.Create(context.Background(), "s1", "t1", proc.Size{Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	if _, resp, err := e.dial(t, "/api/terminals/s1/t1/socket"); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a guest's attach: %v %v, want 403", resp, err)
	}
	if l := e.svc.List("s1"); l[0].Holds != 0 {
		t.Fatal("a refused attach holds the terminal")
	}
}

// TestAMessageTypedIntoAnAgentTerminalTakesControl: the socket of an agent's
// terminal says who controls it; a report and a resize change nothing, input
// hands it to the person.
func TestAMessageTypedIntoAnAgentTerminalTakesControl(t *testing.T) {
	e := newEnv(t)
	ti, err := e.terms.Open(context.Background(), "echo", terminal.StartRequest{Owner: "agent", Session: "s1", Size: proc.Size{Cols: 160, Rows: 40}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := e.dial(t, "/api/terminals/s1/"+url.PathEscape(userterm.AgentID(ti.ID))+"/socket?ctl=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	awaitControl(t, c, terminals.Control{Owner: true, Cols: 160, Rows: 40, Control: userterm.ControlAgent})
	for _, m := range [][]byte{append([]byte{terminals.MsgReport}, "\x1b[I"...), {terminals.MsgResize, 0, 90, 0, 20}, append([]byte{terminals.MsgInput}, "ls"...)} {
		if err := c.Send(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	// The resize before the input was dropped: the size is still the agent's.
	awaitControl(t, c, terminals.Control{Owner: true, Cols: 160, Rows: 40, Control: userterm.ControlPerson})
	if status, body := e.post(t, "/api/terminals/s1/"+url.PathEscape(userterm.AgentID(ti.ID))+"/close", nil); status != http.StatusNoContent {
		t.Fatalf("close = %d %s", status, body)
	}
}
