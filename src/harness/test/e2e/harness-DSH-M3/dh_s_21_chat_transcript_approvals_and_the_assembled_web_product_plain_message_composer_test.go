//go:build e2e

// Stage 4.2 (DH-S-21) plain message composer, end to end: a stale draft save
// refused with 409 through the composer.draft route over an embedded SQLite
// storage.db in a temp home (TC-13s); a draft's request id posted twice to
// session.prompt over a real loopback listener with cookie admission is one
// receipt and one user message (TC-05s, TC-13s); request ids minted per draft
// and kept across a reload (TC-13a); and the composer partial in en and zh
// against its committed goldens, plain forms with no script (TC-08g).
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
)

const pmcRoute vocab.RouteID = "r/pmc"

var pmcBG = context.Background()

// pmcOuterT is the test running the suite; scenario temp dirs come from it.
var pmcOuterT *testing.T

// pmcFatal is the panic a pmcTB.Fatalf raises; pmcGuard turns it into the step's error.
type pmcFatal struct{ msg string }

// pmcTB is a scenario-scoped testing.TB for the test kit: its cleanups run when
// the scenario ends and its errors fail the scenario, not the whole suite.
type pmcTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (t *pmcTB) Helper() {}

func (t *pmcTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *pmcTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}

func (t *pmcTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *pmcTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(pmcFatal{fmt.Sprintf(format, args...)})
}

func (t *pmcTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *pmcTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

// finish runs the cleanups last first and reports every error recorded.
func (t *pmcTB) finish() error {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(pmcFatal); !ok {
						t.Errorf("cleanup panicked: %v", r)
					}
				}
			}()
			cs[i]()
		}()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) > 0 {
		return errors.New(strings.Join(t.errs, "\n"))
	}
	return nil
}

func pmcGuard(step func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if f, ok := r.(pmcFatal); ok {
				err = errors.New(f.msg)
				return
			}
			panic(r)
		}
	}()
	return step()
}

func pmcMust[T any](v T, err error) T {
	if err != nil {
		panic(pmcFatal{err.Error()})
	}
	return v
}

func pmcCheck(err error) {
	if err != nil {
		panic(pmcFatal{err.Error()})
	}
}

// pmcOwner is the host owner, the peer of every in-process request.
type pmcOwner struct{}

func (pmcOwner) ID() string                  { return "p1" }
func (pmcOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (pmcOwner) Context() context.Context    { return pmcBG }
func (pmcOwner) FormToken() string           { return "form-p1" }

// pmcPrompt is a Prompter of one fixed section and the view's tools.
type pmcPrompt struct{}

func (pmcPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "e2e", Order: prompt.OrderHarness, Owner: "pmc-e2e", Text: "You are the e2e agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (pmcPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

type pmcReceipt struct {
	Session, Message string
	Seq              uint64
	Duplicate        bool
}

// pmcRequestID and pmcRev read the composer partial's prompt form.
var (
	pmcRequestID = regexp.MustCompile(`id="composer-form"[^>]*>(?:<input [^>]*>)*?<input type="hidden" name="requestId" value="([^"]+)">`)
	pmcRev       = regexp.MustCompile(`id="composer-form"[^>]*>(?:<input [^>]*>)*?<input type="hidden" name="rev" value="(\d+)">`)
)

type pmcState struct {
	t *pmcTB

	// HTTP front shared by the stale-draft and loopback scenarios
	origin string
	client *http.Client
	cookie *http.Cookie
	token  string

	// stale draft
	dbPath string
	st     *sqlite.Store
	drafts *composer.Store
	sid    session.ID
	codes  []int
	bodies []string

	// loopback
	reg   agent.Registry
	tr    *fakemodel.Transport
	cmds  conversation.Commands
	names map[string]string // request id alias -> drawn id
	rev   uint64

	// in-memory drafts
	mem   *composer.Store
	fresh [2]composer.Draft

	// golden
	partial composer.Form
	html    string
}

func (s *pmcState) do(req *http.Request, signed bool) (int, string) {
	if signed && s.cookie != nil {
		req.AddCookie(s.cookie)
	}
	resp := pmcMust(s.client.Do(req))
	defer resp.Body.Close()
	return resp.StatusCode, string(pmcMust(io.ReadAll(resp.Body)))
}

// form is a same-origin form request with the form token, url-encoded or, with
// multi, as the composer's multipart/form-data.
func (s *pmcState) form(method, path string, fields url.Values, multi bool) *http.Request {
	fields.Set(web.TokenField, s.token)
	var body io.Reader = strings.NewReader(fields.Encode())
	ct := "application/x-www-form-urlencoded"
	if multi {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		for k, vs := range fields {
			for _, v := range vs {
				_ = mw.WriteField(k, v)
			}
		}
		_ = mw.Close()
		body, ct = &b, mw.FormDataContentType()
	}
	req := pmcMust(http.NewRequest(method, s.origin+path, body))
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Accept", "application/json")
	return req
}

// --- Scenario: Stale draft refused ---

// staleDraftAt3 opens storage.db in a temp home, a session s1 in it, and the
// composer's routes on a table whose every request comes from the owner, then
// brings s1's draft to Rev 3.
func (s *pmcState) staleDraftAt3() error {
	s.dbPath = temphome.New(s.t).DB()
	st := pmcMust(sqlite.Open(pmcBG, s.dbPath))
	s.t.Cleanup(func() { _ = st.Close(pmcBG) })
	r := cordis.New()
	r.Loggers().ClearExporters()
	s.t.Cleanup(r.Dispose)
	s.sid = "s1"
	h := pmcMust(session.NewService(r, st, session.Config{}).Create(pmcBG, nil,
		session.CreateOptions{Header: session.Header{ID: string(s.sid), Cwd: s.t.TempDir()}}))
	pmcCheck(h.Close(pmcBG))
	s.st, s.drafts = st, pmcMust(composer.Open(pmcBG, st))
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: query.New(st)},
		Origin: func() string { return s.origin },
		Peer:   func(*http.Request) (listen.Peer, bool) { return pmcOwner{}, true }})
	f := pmcMust(r.Apply("composer", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, composer.Routes(s.drafts, nil, nil, nil, s.t.Logf)...)
		return err
	}))
	pmcCheck(f.Wait())
	srv := httptest.NewServer(routes)
	s.t.Cleanup(srv.Close)
	s.origin, s.client, s.token = srv.URL, srv.Client(), pmcOwner{}.FormToken()

	who := access.OwnerPrincipal()
	d := pmcMust(s.drafts.Get(pmcBG, who, s.sid))
	for d.Rev < 3 {
		d = pmcMust(s.drafts.Save(pmcBG, who, s.sid, "draft", d.Rev, d.RequestID))
	}
	if d.Rev != 3 {
		return fmt.Errorf("draft at Rev %d, want 3", d.Rev)
	}
	return nil
}

func (s *pmcState) tabSaves(tab, text string, rev int) error {
	if want := map[string]int{"A": 0, "B": 1}[tab]; len(s.codes) != want {
		return fmt.Errorf("tab %s saves out of order", tab)
	}
	code, body := s.do(s.form(http.MethodPut, "/sessions/"+string(s.sid)+"/draft",
		url.Values{"text": {text}, "rev": {strconv.Itoa(rev)}}, false), true)
	s.codes, s.bodies = append(s.codes, code), append(s.bodies, body)
	return nil
}

func (s *pmcState) tabAStores(rev int) error {
	var d composer.Draft
	if s.codes[0] != http.StatusOK || json.Unmarshal([]byte(s.bodies[0]), &d) != nil {
		return fmt.Errorf("tab A: %d %s, want 200 with the draft", s.codes[0], s.bodies[0])
	}
	if d.Rev != uint64(rev) || d.Text != "from tab A" {
		return fmt.Errorf("tab A stored %+v, want Rev %d", d, rev)
	}
	return nil
}

func (s *pmcState) tabBRefused(code int, text string) error {
	var p struct{ Detail string }
	if s.codes[1] != code || json.Unmarshal([]byte(s.bodies[1]), &p) != nil || p.Detail != text {
		return fmt.Errorf("tab B: %d %s, want %d carrying %q", s.codes[1], s.bodies[1], code, text)
	}
	return nil
}

func (s *pmcState) reopenedHolds(text string, rev int) error {
	pmcCheck(s.st.Close(pmcBG))
	st := pmcMust(sqlite.Open(pmcBG, s.dbPath))
	s.t.Cleanup(func() { _ = st.Close(pmcBG) })
	d := pmcMust(pmcMust(composer.Open(pmcBG, st)).Get(pmcBG, access.OwnerPrincipal(), s.sid))
	if d.Text != text || d.Rev != uint64(rev) {
		return fmt.Errorf("stored row after reopen %+v, want %q at Rev %d", d, text, rev)
	}
	return nil
}

// --- Scenario: One message for a repeated send ---

// loopbackHost is the web profile's front on loopback: the listener,
// host.access, host.web and host.auth over a SQLite home database, the mounted
// host.routes.sessions component with the composer's draft hook, the
// composer's routes, and the real conversation commands over a driven registry
// and the replay model. The client signs in through a launch link and reads
// its form token through a probe mount.
func (s *pmcState) loopbackHost() error {
	home := temphome.Dir(s.t)
	pmcCheck(os.MkdirAll(home, 0o700))
	st := pmcMust(sqlite.Open(pmcBG, filepath.Join(home, "dsh.db")))
	r := cordis.New()
	r.Loggers().ClearExporters()
	s.t.Cleanup(func() { r.Dispose(); _ = st.Close(pmcBG) })
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		pmcMust(0, pmcMust(r.Use(c, cordis.None{})).Wait())
	}
	var tsvc tools.Service
	pmcMust(0, pmcMust(r.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		tsvc, err = tools.Key.Get(c)
		return err
	})).Wait())
	folds := views.New()
	svc := session.NewService(r, st, session.Config{Folder: folds})
	reg := agent.NewRegistry(r)
	rt := llm.New()
	tr := fakemodel.NewTransport(s.t, fakemodel.Reply("hi there"))
	fakemodel.Register(s.t, rt, pmcRoute, tr)
	scopes := scope.NewTable(r)
	var drvCtx *cordis.Context
	pmcMust(0, pmcMust(r.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
	pmcMust(reg.SetFactory(r, pmcMust(driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: scopes, Models: rt, Tools: tsvc, Prompt: pmcPrompt{},
	}))))
	cat := pmcMust(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
	presets := pmcMust(agentpreset.New(r, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "e2e"}))
	pmcCheck(presets.Load(agentpreset.Config{Default: "e2e-preset"}, []agentpreset.Declaration{{ID: "e2e-preset"}}))
	cmds := pmcMust(conversation.New(conversation.Options{Owner: r, Agents: reg, Sessions: svc, Store: st, Presets: presets,
		Views: folds, Config: conversation.Config{Route: pmcRoute, Models: []string{fakemodel.ModelName}}}))
	titles := pmcMust(title.New(views.New()))
	drafts := pmcMust(composer.Open(pmcBG, st))
	for _, provide := range []func() error{
		func() error { _, err := conversation.Key.Provide(r, cmds); return err },
		func() error { _, err := session.StoreKey.Provide(r, store.Store(st)); return err },
		func() error { _, err := agent.Agents.Provide(r, reg); return err },
		func() error { _, err := kv.DBKey.Provide(r, kv.DB(st)); return err },
		func() error { _, err := title.Key.Provide(r, titles); return err },
		func() error {
			_, err := sessions.DraftsKey.Provide(r, sessions.Drafts(composer.Hook{S: drafts}))
			return err
		},
	} {
		pmcCheck(provide())
	}
	port := uint16(0)
	for _, c := range []struct {
		c   *cordis.Component
		cfg any
	}{
		{listen.Component, listen.Config{Port: &port}},
		{access.Component, cordis.None{}},
		{web.Component, web.Config{}},
		{auth.Component, auth.Config{}},
		{sessions.Component, sessions.Config{}},
	} {
		pmcMust(0, pmcMust(r.Use(c.c, c.cfg)).Wait())
	}
	pmcMust(0, pmcMust(r.Apply("composer", func(c *cordis.Context) error {
		routes, err := web.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = routes.Handle(c, composer.Routes(drafts, nil, nil, nil, s.t.Logf)...)
		return err
	}, web.Key.Name())).Wait())
	var svcAuth auth.Service
	pmcMust(0, pmcMust(r.Apply("probe", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		if svcAuth, err = auth.Key.Get(ctx); err != nil {
			return err
		}
		s.origin = l.Origin()
		return l.Mount(ctx, listen.Mount{Prefix: "/probe", Serve: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := listen.PeerFrom(r.Context())
			_, _ = io.WriteString(w, p.FormToken())
		})})
	}, listen.Key.Name(), auth.Key.Name())).Wait())
	if !strings.HasPrefix(s.origin, "http://127.0.0.1:") {
		return fmt.Errorf("listener %s is not on IPv4 loopback", s.origin)
	}
	s.st, s.drafts, s.reg, s.tr, s.cmds = st, drafts, reg, tr, cmds
	s.client = &http.Client{Transport: &http.Transport{}, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	s.t.Cleanup(s.client.CloseIdleConnections)
	resp := pmcMust(s.client.Get(pmcMust(svcAuth.Mint())))
	resp.Body.Close()
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.CookieName(s.origin) {
			s.cookie = &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	if s.cookie == nil {
		return fmt.Errorf("sign-in answered %d and set no session cookie", resp.StatusCode)
	}
	code, token := s.do(pmcMust(http.NewRequest(http.MethodGet, s.origin+"/probe", nil)), true)
	if code != http.StatusOK || token == "" {
		return fmt.Errorf("form token: %d %q", code, token)
	}
	s.token = token
	return nil
}

func (s *pmcState) conversationCreated() error {
	c, err := s.cmds.Create(pmcBG, conversation.CreateRequest{Workspace: s.t.TempDir(), Preset: "e2e-preset",
		Model: agent.ModelSelection{Route: pmcRoute, Model: fakemodel.ModelName}})
	if err != nil {
		return err
	}
	s.sid = c.Session
	return nil
}

// drawn is the request id and revision of the composer partial drawn now.
func (s *pmcState) drawn() (string, uint64, error) {
	code, body := s.do(pmcMust(http.NewRequest(http.MethodGet, s.origin+"/sessions/"+string(s.sid)+"/composer", nil)), true)
	id, rev := pmcRequestID.FindStringSubmatch(body), pmcRev.FindStringSubmatch(body)
	if code != http.StatusOK || id == nil || rev == nil {
		return "", 0, fmt.Errorf("composer: %d %s, want the form with its request id and revision", code, body)
	}
	return id[1], pmcMust(strconv.ParseUint(rev[1], 10, 64)), nil
}

// drawsDraft draws the composer twice (the id is the draft's, not the
// drawing's) and saves "hello" as its text through composer.draft.
func (s *pmcState) drawsDraft(alias string) error {
	id, rev, err := s.drawn()
	if err != nil {
		return err
	}
	if again, _, err := s.drawn(); err != nil || again != id {
		return fmt.Errorf("redrawn request id %s %v, want the draft's %s", again, err, id)
	}
	code, body := s.do(s.form(http.MethodPut, "/sessions/"+string(s.sid)+"/draft",
		url.Values{"text": {"hello"}, "rev": {strconv.FormatUint(rev, 10)}, "requestId": {id}}, false), true)
	var d composer.Draft
	if code != http.StatusOK || json.Unmarshal([]byte(body), &d) != nil || d.RequestID != id {
		return fmt.Errorf("draft save: %d %s", code, body)
	}
	s.names = map[string]string{alias: id}
	s.rev = d.Rev
	return nil
}

func (s *pmcState) sentTwice(route, alias string) error {
	if route != "POST /sessions/{sid}/prompt" {
		return fmt.Errorf("unexpected route %q", route)
	}
	id, ok := s.names[alias]
	if !ok {
		return fmt.Errorf("no draft request id called %q", alias)
	}
	s.codes, s.bodies = nil, nil
	for range 2 {
		code, body := s.do(s.form(http.MethodPost, "/sessions/"+string(s.sid)+"/prompt",
			url.Values{"requestId": {id}, "rev": {strconv.FormatUint(s.rev, 10)}, "text": {"hello"}}, true), true)
		s.codes, s.bodies = append(s.codes, code), append(s.bodies, body)
	}
	return nil
}

func (s *pmcState) sameReceipt(alias string) error {
	var rs [2]pmcReceipt
	for i := range rs {
		if s.codes[i] != http.StatusOK {
			return fmt.Errorf("prompt %d answered %d: %s", i+1, s.codes[i], s.bodies[i])
		}
		if err := json.Unmarshal([]byte(s.bodies[i]), &rs[i]); err != nil {
			return fmt.Errorf("prompt %d receipt %q: %w", i+1, s.bodies[i], err)
		}
	}
	id := s.names[alias]
	a, b := rs[0], rs[1]
	if a.Message != id || b.Message != id || a.Seq != b.Seq || a.Session != b.Session || a.Duplicate || !b.Duplicate {
		return fmt.Errorf("receipts %+v and %+v: want the first answered again for %s", a, b, id)
	}
	return nil
}

func (s *pmcState) logHolds(want int) error {
	ctx, cancel := context.WithTimeout(pmcBG, 30*time.Second)
	defer cancel()
	if err := s.tr.WaitRequests(ctx, 1); err != nil {
		return err
	}
	a, ok := s.reg.Get(s.sid)
	if !ok {
		return errors.New("the session is not live")
	}
	if err := agent.WaitIdle(ctx, a); err != nil {
		return err
	}
	o, err := query.New(s.st).Observe(pmcBG, s.sid, query.Window{Limit: query.MaxWindow})
	if err != nil {
		return err
	}
	n := 0
	for _, rec := range o.Events {
		if rec.Type == event.UserMessage.Name() {
			n++
		}
	}
	if n != want {
		return fmt.Errorf("the session log holds %d user messages, want %d", n, want)
	}
	return nil
}

func (s *pmcState) nextDrawnDiffers(alias string) error {
	id, rev, err := s.drawn()
	if err != nil {
		return err
	}
	if id == s.names[alias] || rev <= s.rev {
		return fmt.Errorf("after the send the composer carries %s at rev %d, want a new request id past rev %d", id, rev, s.rev)
	}
	if d := pmcMust(s.drafts.Get(pmcBG, access.OwnerPrincipal(), s.sid)); d.Text != "" || d.RequestID != id {
		return fmt.Errorf("after the send the stored draft is %+v, want it emptied under %s", d, id)
	}
	return nil
}

// --- Scenario: Request id minted per draft ---

func (s *pmcState) memoryStore() error { s.mem = composer.NewMemory(); return nil }

var pmcHexID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *pmcState) twoFreshDrafts() error {
	for i, id := range []session.ID{"s1", "s2"} {
		d, err := s.mem.Get(pmcBG, access.OwnerPrincipal(), id)
		if err != nil {
			return err
		}
		if d.Rev != 1 || d.Text != "" || !pmcHexID.MatchString(d.RequestID) {
			return fmt.Errorf("fresh draft %+v, want an empty draft at Rev 1 with a minted 16-byte hex id", d)
		}
		s.fresh[i] = d
	}
	return nil
}

func (s *pmcState) idsDiffer() error {
	if s.fresh[0].RequestID == s.fresh[1].RequestID {
		return fmt.Errorf("both drafts carry request id %s", s.fresh[0].RequestID)
	}
	return nil
}

func (s *pmcState) reloadKeepsID() error {
	for _, d := range s.fresh {
		again, err := s.mem.Get(pmcBG, access.OwnerPrincipal(), d.Session)
		if err != nil {
			return err
		}
		if again.RequestID != d.RequestID || again.Rev != d.Rev {
			return fmt.Errorf("reloaded %+v, want %+v", again, d)
		}
	}
	return nil
}

// --- Scenario: Composer works without script ---

// partialFor is the form the committed goldens were recorded from.
func (s *pmcState) partialFor(state string) error {
	switch state {
	case "idle":
		s.partial = composer.Form{Session: "s1", Token: "tok", ContinueID: "c1",
			Draft: composer.Draft{Session: "s1", Text: "half-written <b>", RequestID: "r1", Rev: 3,
				Attachments: []composer.Attachment{{Ref: "att-1", Name: "notes.txt"}}}}
	case "running":
		s.partial = composer.Form{Session: "s1", Token: "tok", Running: true, Waiting: "explain <this>",
			Draft: composer.Draft{Session: "s1", RequestID: "r2", Rev: 1}}
	default:
		return fmt.Errorf("unknown state %q", state)
	}
	return nil
}

func (s *pmcState) rendered(lang string) error {
	out, err := composer.HTML(ui.Req{Lang: lang}, s.partial)
	if err != nil {
		return err
	}
	s.html = out.String()
	return nil
}

func (s *pmcState) equalsGolden(rel string) error {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("read committed golden: %w", err)
	}
	want := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if got := s.html + "\n"; got != want {
		return fmt.Errorf("rendered partial differs from %s:\n%s", rel, golden.Diff(want, got))
	}
	return nil
}

func (s *pmcState) plainForm(action, token string) error {
	for _, want := range []string{
		`action="` + action + `" enctype="multipart/form-data"`,
		`name="` + token + `" value="tok"`,
		`name="requestId" value="` + s.partial.Draft.RequestID + `"`,
	} {
		if !strings.Contains(s.html, want) {
			return fmt.Errorf("partial has no %s", want)
		}
	}
	if strings.Contains(s.html, "<script") || strings.Contains(s.html, "<b>") || strings.Contains(s.html, "<this>") {
		return fmt.Errorf("script or unescaped text in %s", s.html)
	}
	return nil
}

func (s *pmcState) runningShowsWaiting() error {
	waiting := strings.Contains(s.html, `class="composer-waiting"`) && strings.Contains(s.html, "explain &lt;this&gt;")
	cancel := strings.Contains(s.html, `action="/sessions/s1/cancel"`)
	if waiting != s.partial.Running || cancel != s.partial.Running {
		return fmt.Errorf("running=%v: waiting message drawn %v, cancel form drawn %v", s.partial.Running, waiting, cancel)
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_plain_message_composer(ctx *godog.ScenarioContext) {
	s := &pmcState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = pmcState{t: &pmcTB{TB: pmcOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if ferr := s.t.finish(); ferr != nil && err == nil {
			return c, ferr
		}
		return c, nil
	})
	g0 := func(f func() error) func() error { return func() error { return pmcGuard(f) } }
	g1 := func(f func(string) error) func(string) error {
		return func(a string) error { return pmcGuard(func() error { return f(a) }) }
	}
	g2 := func(f func(string, string) error) func(string, string) error {
		return func(a, b string) error { return pmcGuard(func() error { return f(a, b) }) }
	}
	gi := func(f func(int) error) func(int) error {
		return func(n int) error { return pmcGuard(func() error { return f(n) }) }
	}

	ctx.Step(`^a draft at Rev 3 in storage\.db served by the composer draft route$`, g0(s.staleDraftAt3))
	ctx.Step(`^tab (A|B) (?:then )?saves "([^"]*)" with Rev (\d+)$`, func(tab, text string, rev int) error {
		return pmcGuard(func() error { return s.tabSaves(tab, text, rev) })
	})
	ctx.Step(`^tab A's save stores Rev (\d+)$`, gi(s.tabAStores))
	ctx.Step(`^tab B receives (\d+) carrying "([^"]*)"$`, func(code int, text string) error {
		return pmcGuard(func() error { return s.tabBRefused(code, text) })
	})
	ctx.Step(`^after storage\.db is reopened the stored row holds "([^"]*)" at Rev (\d+)$`, func(text string, rev int) error {
		return pmcGuard(func() error { return s.reopenedHolds(text, rev) })
	})

	ctx.Step(`^a host on loopback over a store in a temp dir with the composer mounted$`, g0(s.loopbackHost))
	ctx.Step(`^a conversation created in a temp workspace$`, g0(s.conversationCreated))
	ctx.Step(`^the composer draws a draft whose request id is called "([^"]+)"$`, g1(s.drawsDraft))
	ctx.Step(`^"([^"]+)" with request id "([^"]+)" is sent twice$`, g2(s.sentTwice))
	ctx.Step(`^both answer with the same receipt for "([^"]+)", the second marked duplicate$`, g1(s.sameReceipt))
	ctx.Step(`^the session log holds (\d+) user message once the turn settles$`, gi(s.logHolds))
	ctx.Step(`^the next drawn draft carries a request id other than "([^"]+)"$`, g1(s.nextDrawnDiffers))

	ctx.Step(`^an in-memory draft store$`, g0(s.memoryStore))
	ctx.Step(`^two fresh drafts each mint their request id$`, g0(s.twoFreshDrafts))
	ctx.Step(`^the two request ids differ$`, g0(s.idsDiffer))
	ctx.Step(`^each draft reloaded keeps its request id$`, g0(s.reloadKeepsID))

	ctx.Step(`^the composer partial for an? (idle|running) session$`, g1(s.partialFor))
	ctx.Step(`^it is rendered in "([^"]+)"$`, g1(s.rendered))
	ctx.Step(`^it equals the committed golden "([^"]+)"$`, g1(s.equalsGolden))
	ctx.Step(`^it is a plain multipart form to "([^"]+)" carrying "([^"]+)" and no script$`, g2(s.plainForm))
	ctx.Step(`^while running it shows the waiting message and a cancel form$`, g0(s.runningShowsWaiting))
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_plain_message_composer(t *testing.T) {
	pmcOuterT = t
	suite := godog.TestSuite{
		Name:                "dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_plain_message_composer",
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_plain_message_composer,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_plain_message_composer.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("plain message composer scenarios failed")
	}
}
