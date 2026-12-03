//go:build e2e

// Stage 2.8 (DH-S-19) session routes, end to end: the registered table against
// the committed routes.golden with a live forgery probe of every Action route
// (M3-C-2), prompt idempotency over a real loopback listener with cookie
// admission and a SQLite store in a temp dir (TC-05s), the session
// page drawing safe transcript text (Stage 4.3, H-8), and skill completions
// answering a fake skill source with each skill's source class while file
// completions answer a fake file source (H-6, closed by DH-S-25).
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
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
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

const srtRoute vocab.RouteID = "r/srt"

var srtBG = context.Background()

// srtOuterT is the test running the suite; scenario temp dirs come from it.
var srtOuterT *testing.T

// srtFatal is the panic an srtTB.Fatalf raises; srtGuard turns it into the step's error.
type srtFatal struct{ msg string }

// srtTB is a scenario-scoped testing.TB for the test kit: its cleanups run when
// the scenario ends and its errors fail the scenario, not the whole suite.
type srtTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (t *srtTB) Helper() {}

func (t *srtTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *srtTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}

func (t *srtTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *srtTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(srtFatal{fmt.Sprintf(format, args...)})
}

func (t *srtTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *srtTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

// finish runs the cleanups last first and reports every error recorded.
func (t *srtTB) finish() error {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(srtFatal); !ok {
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

// srtGuard runs step, turning an srtTB fatal into the step's error.
func srtGuard(step func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if f, ok := r.(srtFatal); ok {
				err = errors.New(f.msg)
				return
			}
			panic(r)
		}
	}()
	return step()
}

// srtMust fails the step (through srtGuard) when err is set.
func srtMust[T any](v T, err error) T {
	if err != nil {
		panic(srtFatal{err.Error()})
	}
	return v
}

func srtCheck(err error) {
	if err != nil {
		panic(srtFatal{err.Error()})
	}
}

// srtOwner is the host owner, the peer of every in-process request.
type srtOwner struct{}

func (srtOwner) ID() string                  { return "p1" }
func (srtOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (srtOwner) Context() context.Context    { return srtBG }
func (srtOwner) FormToken() string           { return "form-p1" }

// srtPrompt is a Prompter of one fixed section and the view's tools.
type srtPrompt struct{}

func (srtPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "e2e", Order: prompt.OrderHarness, Owner: "srt-e2e", Text: "You are the e2e agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (srtPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// srtCommands is conversation commands the completion routes never call.
type srtCommands struct{ conversation.Commands }

// srtSkills is a fake skill source that records the prefix it was asked for.
type srtSkills struct {
	mu     sync.Mutex
	prefix string
	calls  int
}

func (k *srtSkills) Skills(_ context.Context, _ session.ID, prefix string) ([]sessions.SkillCandidate, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.prefix, k.calls = prefix, k.calls+1
	return []sessions.SkillCandidate{{Name: "audit", Source: skill.ClassProject}}, nil
}

// srtFiles is a fake file source that records the prefix it was asked for.
type srtFiles struct {
	mu     sync.Mutex
	prefix string
	calls  int
}

func (f *srtFiles) Files(_ context.Context, _ session.ID, prefix string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prefix, f.calls = prefix, f.calls+1
	return []string{"a/main.go", "a/main_test.go"}, nil
}

type srtReceipt struct {
	Session, Message string
	Seq              uint64
	Duplicate        bool
}

type srtState struct {
	t *srtTB

	// table scenario
	routes *web.Routes
	infos  []web.Info
	listed string

	// in-process scenarios
	st     *sqlite.Store
	files  *srtFiles
	skills *srtSkills

	// loopback scenario
	origin string
	client *http.Client
	cookie *http.Cookie
	token  string
	reg    agent.Registry
	tr     *fakemodel.Transport
	cmds   conversation.Commands
	sid    session.ID
	codes  []int
	bodies []string

	status int
	body   string
}

func (s *srtState) newRoot() *cordis.Context {
	r := cordis.New()
	r.Loggers().ClearExporters()
	s.t.Cleanup(r.Dispose)
	return r
}

// table registers sessions.Routes(d) on a table whose every request comes from
// the owner, resolving sessions over stores.
func (s *srtState) table(r *cordis.Context, d sessions.Deps, stores access.Stores, origin func() string) *web.Routes {
	routes := web.New(web.Config{}, web.Options{Origin: origin, Resolver: stores,
		Peer: func(*http.Request) (listen.Peer, bool) { return srtOwner{}, true }})
	f := srtMust(r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessions.Routes(d)...)
		return err
	}))
	s.t.Cleanup(f.Dispose)
	srtCheck(f.Wait())
	return routes
}

// seed opens a SQLite store in a temp dir holding session id with one user
// message "hello" and one assistant message carrying text.
func (s *srtState) seed(r *cordis.Context, id, text string) {
	st := srtMust(sqlite.Open(srtBG, filepath.Join(s.t.TempDir(), "dsh.db")))
	s.t.Cleanup(func() { _ = st.Close(srtBG) })
	svc := session.NewService(r, st, session.Config{})
	h := srtMust(svc.Create(srtBG, nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: s.t.TempDir()}}))
	user := srtMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hello")))
	reply := srtMust(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.TextBlock(text)))
	srtMust(h.Append(srtBG, srtMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user}))))
	srtMust(h.Append(srtBG, srtMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: reply}))))
	srtCheck(h.Close(srtBG))
	s.st = st
}

func (s *srtState) record(path string) {
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	s.status, s.body = rec.Code, rec.Body.String()
}

// --- Scenario: Session route table pinned ---

func (s *srtState) registeredPackage() error {
	var origin string
	s.routes = s.table(s.newRoot(), sessions.Deps{}, access.Stores{}, func() string { return origin })
	srv := httptest.NewServer(s.routes)
	s.t.Cleanup(srv.Close)
	origin = srv.URL
	s.origin = srv.URL
	s.client = srv.Client()
	return nil
}

func (s *srtState) tableListed() error {
	s.infos = s.routes.List()
	var b strings.Builder
	for _, in := range s.infos {
		from := make([]string, 0)
		for _, f := range in.Access.From() {
			from = append(from, f.Kind().String()+":"+f.Param())
		}
		fmt.Fprintf(&b, "%s %s %s kind=%s access=%s(%s) activation=%d params=%s", in.Name, in.Method, in.Pattern,
			in.Kind, in.Access.Kind(), strings.Join(from, ","), in.Activation, strings.Join(in.Params, ","))
		if sessions.OwnerOnly(in.Name) {
			b.WriteString(" guard=owner")
		}
		b.WriteString("\n")
	}
	s.listed = b.String()
	return nil
}

func (s *srtState) equalsGolden(rel string) error {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("read committed golden: %w", err)
	}
	want := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if s.listed != want {
		return fmt.Errorf("registered table differs from %s:\n--- got\n%s--- want\n%s", rel, s.listed, want)
	}
	return nil
}

func (s *srtState) changingRoutesGuarded() error {
	for _, in := range s.infos {
		if in.Method != http.MethodGet && in.Kind != web.Action && in.Kind != web.Upload {
			return fmt.Errorf("%s changes state as %s, outside the forgery check", in.Name, in.Kind)
		}
	}
	return nil
}

var srtParam = regexp.MustCompile(`\{[^}]+\}`)

// actionsRefuseForgery sends every Action route a same-origin form carrying no
// form token over the loopback listener; host/web must refuse it with 403.
func (s *srtState) actionsRefuseForgery() error {
	n := 0
	for _, in := range s.infos {
		if in.Kind != web.Action {
			continue
		}
		n++
		path := srtParam.ReplaceAllString(in.Pattern, "x1")
		req, err := http.NewRequest(in.Method, s.origin+path, strings.NewReader(url.Values{"text": {"hi"}}.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", s.origin)
		resp, err := s.client.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			return fmt.Errorf("%s %s %s without a form token answered %d, want 403", in.Name, in.Method, path, resp.StatusCode)
		}
	}
	if n == 0 {
		return errors.New("the table holds no Action route")
	}
	return nil
}

func (s *srtState) readMayResume(a, b, c, d string) error {
	got := map[string]web.Info{}
	for _, in := range s.infos {
		got[in.Name] = in
	}
	for _, name := range []string{a, b, c, d} {
		in, ok := got[name]
		if !ok {
			return fmt.Errorf("%s is not registered", name)
		}
		if in.Activation != web.MayResume {
			return fmt.Errorf("%s activation %d, want MayResume", name, in.Activation)
		}
	}
	return nil
}

// --- Scenario: Prompt over HTTP is idempotent ---

// loopbackHost is the web profile's front on loopback: the listener,
// host.access, host.web and host.auth over a SQLite home database, and the
// mounted host.routes.sessions component, the real conversation commands over
// a driven registry and the fake model. The client signs in through a launch
// link and reads its form token through a probe mount.
func (s *srtState) loopbackHost() error {
	home := temphome.Dir(s.t)
	srtCheck(os.MkdirAll(home, 0o700))
	st := srtMust(sqlite.Open(srtBG, filepath.Join(home, "dsh.db")))
	r := cordis.New()
	r.Loggers().ClearExporters()
	s.t.Cleanup(func() { r.Dispose(); _ = st.Close(srtBG) })
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		srtMust(0, srtMust(r.Use(c, cordis.None{})).Wait())
	}
	var tsvc tools.Service
	srtMust(0, srtMust(r.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		tsvc, err = tools.Key.Get(c)
		return err
	})).Wait())
	folds := views.New()
	svc := session.NewService(r, st, session.Config{Folder: folds})
	reg := agent.NewRegistry(r)
	rt := llm.New()
	tr := fakemodel.NewTransport(s.t, fakemodel.Reply("hi there"))
	fakemodel.Register(s.t, rt, srtRoute, tr)
	scopes := scope.NewTable(r)
	var drvCtx *cordis.Context
	srtMust(0, srtMust(r.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
	srtMust(reg.SetFactory(r, srtMust(driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: scopes, Models: rt, Tools: tsvc, Prompt: srtPrompt{},
	}))))
	cat := srtMust(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
	presets := srtMust(agentpreset.New(r, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "e2e"}))
	srtCheck(presets.Load(agentpreset.Config{Default: "e2e-preset"}, []agentpreset.Declaration{{ID: "e2e-preset"}}))
	cmds := srtMust(conversation.New(conversation.Options{Owner: r, Agents: reg, Sessions: svc, Store: st, Presets: presets,
		Views: folds, Config: conversation.Config{Route: srtRoute, Models: []string{fakemodel.ModelName}}}))
	titles := srtMust(title.New(views.New()))
	for _, provide := range []func() error{
		func() error { _, err := conversation.Key.Provide(r, cmds); return err },
		func() error { _, err := session.StoreKey.Provide(r, store.Store(st)); return err },
		func() error { _, err := agent.Agents.Provide(r, reg); return err },
		func() error { _, err := kv.DBKey.Provide(r, kv.DB(st)); return err },
		func() error { _, err := title.Key.Provide(r, titles); return err },
	} {
		srtCheck(provide())
	}
	stores := func() (store.Store, bool) { return st, true }
	srtMust(sessions.QueueKey.Provide(r, sessions.InboxQueue()))
	srtMust(sessions.FilesKey.Provide(r, sessions.WorkspaceFiles(stores)))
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
		srtMust(0, srtMust(r.Use(c.c, c.cfg)).Wait())
	}
	var svcAuth auth.Service
	srtMust(0, srtMust(r.Apply("probe", func(ctx *cordis.Context) error {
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
	s.st, s.reg, s.tr, s.cmds = st, reg, tr, cmds
	s.client = &http.Client{Transport: &http.Transport{}, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	s.t.Cleanup(s.client.CloseIdleConnections)
	resp := srtMust(s.client.Get(srtMust(svcAuth.Mint())))
	resp.Body.Close()
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.CookieName(s.origin) {
			s.cookie = &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	if s.cookie == nil {
		return fmt.Errorf("sign-in answered %d and set no session cookie", resp.StatusCode)
	}
	code, token := s.do(srtMust(http.NewRequest(http.MethodGet, s.origin+"/probe", nil)), true)
	if code != http.StatusOK || token == "" {
		return fmt.Errorf("form token: %d %q", code, token)
	}
	s.token = token
	return nil
}

func (s *srtState) conversationCreated() error {
	c, err := s.cmds.Create(srtBG, conversation.CreateRequest{Workspace: s.t.TempDir(), Preset: "e2e-preset",
		Model: agent.ModelSelection{Route: srtRoute, Model: fakemodel.ModelName}})
	if err != nil {
		return err
	}
	s.sid = c.Session
	return nil
}

func (s *srtState) do(req *http.Request, signed bool) (int, string) {
	if signed {
		req.AddCookie(s.cookie)
	}
	resp := srtMust(s.client.Do(req))
	defer resp.Body.Close()
	return resp.StatusCode, string(srtMust(io.ReadAll(resp.Body)))
}

// form is a same-origin form request, url-encoded or, with multi, as the
// composer's multipart/form-data; token is the form token it carries.
func (s *srtState) form(method, path, token string, fields url.Values, multi bool) *http.Request {
	if token != "" {
		fields.Set(web.TokenField, token)
	}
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
	req := srtMust(http.NewRequest(method, s.origin+path, body))
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Accept", "application/json")
	return req
}

func (s *srtState) promptPath(route string) (string, error) {
	if route != "POST /sessions/{sid}/prompt" {
		return "", fmt.Errorf("unexpected route %q", route)
	}
	return "/sessions/" + string(s.sid) + "/prompt", nil
}

func srtPromptForm(id string) url.Values { return url.Values{"requestId": {id}, "text": {"hello"}} }

func (s *srtState) sentWithoutCookie(route string) error {
	path, err := s.promptPath(route)
	if err != nil {
		return err
	}
	s.status, s.body = s.do(s.form(http.MethodPost, path, s.token, srtPromptForm("req-0"), false), false)
	return nil
}

func (s *srtState) sentWithoutToken(route string) error {
	path, err := s.promptPath(route)
	if err != nil {
		return err
	}
	s.status, s.body = s.do(s.form(http.MethodPost, path, "", srtPromptForm("req-0"), false), true)
	return nil
}

func (s *srtState) answers(code int) error {
	if s.status != code {
		return fmt.Errorf("answered %d, want %d: %s", s.status, code, s.body)
	}
	return nil
}

// sentTwice sends the same request id once url-encoded and once as the
// composer's multipart form.
func (s *srtState) sentTwice(route, id string) error {
	path, err := s.promptPath(route)
	if err != nil {
		return err
	}
	s.codes, s.bodies = nil, nil
	for _, multi := range []bool{false, true} {
		code, body := s.do(s.form(http.MethodPost, path, s.token, srtPromptForm(id), multi), true)
		s.codes, s.bodies = append(s.codes, code), append(s.bodies, body)
	}
	return nil
}

func (s *srtState) sameReceipt() error {
	var rs [2]srtReceipt
	for i := range rs {
		if s.codes[i] != http.StatusOK {
			return fmt.Errorf("prompt %d answered %d: %s", i+1, s.codes[i], s.bodies[i])
		}
		if err := json.Unmarshal([]byte(s.bodies[i]), &rs[i]); err != nil {
			return fmt.Errorf("prompt %d receipt %q: %w", i+1, s.bodies[i], err)
		}
	}
	r1, r2 := rs[0], rs[1]
	if r1.Duplicate || !r2.Duplicate || r1.Seq != r2.Seq || r1.Message != "req-1" || r2.Message != "req-1" || r1.Session != string(s.sid) {
		return fmt.Errorf("receipts %+v and %+v: want the first answered again as a duplicate", r1, r2)
	}
	return nil
}

func (s *srtState) logHolds(want int) error {
	ctx, cancel := context.WithTimeout(srtBG, 30*time.Second)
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
	o, err := query.New(s.st).Observe(srtBG, s.sid, query.Window{Limit: query.MaxWindow})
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
		return fmt.Errorf("the log holds %d user messages, want %d", n, want)
	}
	return nil
}

// --- Scenario: The session page draws safe text ---

func (s *srtState) sessionWithAssistant(id, text string) error {
	r := s.newRoot()
	s.seed(r, id, text)
	q := query.New(s.st)
	s.routes = s.table(r, sessions.Deps{Query: func() (*query.Service, bool) { return q, true }}, access.Stores{Sessions: q}, nil)
	return nil
}

func (s *srtState) recordedPage(req string) error {
	path, ok := strings.CutPrefix(req, "GET ")
	if !ok {
		return fmt.Errorf("unexpected request %q", req)
	}
	s.record(path)
	return nil
}

func (s *srtState) noModelScript() error {
	if strings.Contains(s.body, "<script>alert") {
		return fmt.Errorf("the body draws the model's script:\n%s", s.body)
	}
	return nil
}

func (s *srtState) drawsTranscript() error {
	if !strings.Contains(s.body, `<div class="t-user">hello</div>`) || !strings.Contains(s.body, `data-seq="1"`) {
		return fmt.Errorf("the body does not draw the transcript nodes:\n%s", s.body)
	}
	return nil
}

// --- Scenario: Skill completions answer from the catalogue ---

func (s *srtState) completionSession(id string) error {
	r := s.newRoot()
	s.seed(r, id, "reply")
	s.files = &srtFiles{}
	s.skills = &srtSkills{}
	d := sessions.Deps{
		Commands: func() (conversation.Commands, bool) { return srtCommands{}, true },
		Files:    func() (sessions.FileSource, bool) { return s.files, true },
		Skills:   func() (sessions.SkillSource, bool) { return s.skills, true },
	}
	s.routes = s.table(r, d, access.Stores{Sessions: query.New(s.st)}, nil)
	return nil
}

func (s *srtState) recorded(req string) error { return s.recordedPage(req) }

func (s *srtState) skillCandidate(name, source string) error {
	if s.status != http.StatusOK {
		return fmt.Errorf("answered %d: %s", s.status, s.body)
	}
	if want := `<li data-source="` + source + `">` + name + `</li>`; !strings.Contains(s.body, want) {
		return fmt.Errorf("skill completions lack %s:\n%s", want, s.body)
	}
	if strings.Contains(s.body, "data-notice") {
		return fmt.Errorf("skill completions carry a notice:\n%s", s.body)
	}
	s.files.mu.Lock()
	defer s.files.mu.Unlock()
	if s.files.calls != 0 {
		return errors.New("skill completions consulted the file source")
	}
	return nil
}

func (s *srtState) askedSkillPrefix(want string) error {
	s.skills.mu.Lock()
	defer s.skills.mu.Unlock()
	if s.skills.calls != 1 || s.skills.prefix != want {
		return fmt.Errorf("the skill source was asked %d times, last for %q, want once for %q", s.skills.calls, s.skills.prefix, want)
	}
	return nil
}

func (s *srtState) candidates(a, b string) error {
	if s.status != http.StatusOK {
		return fmt.Errorf("answered %d: %s", s.status, s.body)
	}
	for _, c := range []string{a, b} {
		if !strings.Contains(s.body, "<li>"+c+"</li>") {
			return fmt.Errorf("file completions lack %q:\n%s", c, s.body)
		}
	}
	if strings.Contains(s.body, "data-notice") {
		return fmt.Errorf("file completions carry a notice:\n%s", s.body)
	}
	return nil
}

func (s *srtState) askedPrefix(want string) error {
	s.files.mu.Lock()
	defer s.files.mu.Unlock()
	if s.files.prefix != want {
		return fmt.Errorf("the file source was asked for %q, want %q", s.files.prefix, want)
	}
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_session_routes(ctx *godog.ScenarioContext) {
	s := &srtState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = srtState{t: &srtTB{TB: srtOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if ferr := s.t.finish(); ferr != nil && err == nil {
			return c, ferr
		}
		return c, nil
	})
	g0 := func(f func() error) func() error { return func() error { return srtGuard(f) } }
	g1 := func(f func(string) error) func(string) error {
		return func(a string) error { return srtGuard(func() error { return f(a) }) }
	}
	g2 := func(f func(string, string) error) func(string, string) error {
		return func(a, b string) error { return srtGuard(func() error { return f(a, b) }) }
	}
	gi := func(f func(int) error) func(int) error {
		return func(n int) error { return srtGuard(func() error { return f(n) }) }
	}

	ctx.Step(`^the registered session route package$`, g0(s.registeredPackage))
	ctx.Step(`^the table is listed$`, g0(s.tableListed))
	ctx.Step(`^it equals the committed "([^"]+)"$`, g1(s.equalsGolden))
	ctx.Step(`^every state-changing route is an Action or an Upload$`, g0(s.changingRoutesGuarded))
	ctx.Step(`^every Action route sent without a form token is refused with 403$`, g0(s.actionsRefuseForgery))
	ctx.Step(`^"([^"]+)", "([^"]+)", "([^"]+)" and "([^"]+)" read MayResume$`, func(a, b, c, d string) error {
		return srtGuard(func() error { return s.readMayResume(a, b, c, d) })
	})

	ctx.Step(`^the host on loopback with a store in a temp dir, a signed-in cookie and a form token$`, g0(s.loopbackHost))
	ctx.Step(`^a conversation created in a temp workspace$`, g0(s.conversationCreated))
	ctx.Step(`^"([^"]+)" is sent without the cookie$`, g1(s.sentWithoutCookie))
	ctx.Step(`^"([^"]+)" is sent without a form token$`, g1(s.sentWithoutToken))
	ctx.Step(`^it answers (\d+)$`, gi(s.answers))
	ctx.Step(`^"([^"]+)" is sent twice with request id "([^"]+)"$`, g2(s.sentTwice))
	ctx.Step(`^both answer 200 with the same receipt, the second marked duplicate$`, g0(s.sameReceipt))
	ctx.Step(`^the log holds (\d+) user message once the turn settles$`, gi(s.logHolds))

	ctx.Step(`^a session "([^"]+)" whose assistant message contains "([^"]+)"$`, g2(s.sessionWithAssistant))
	ctx.Step(`^"([^"]+)" is recorded as the session page$`, g1(s.recordedPage))
	ctx.Step(`^the body draws no model script$`, g0(s.noModelScript))
	ctx.Step(`^the body draws the user's text escaped and the nodes by seq$`, g0(s.drawsTranscript))

	ctx.Step(`^a session "([^"]+)" with a fake skill source and a fake file source$`, g1(s.completionSession))
	ctx.Step(`^"([^"]+)" is recorded$`, g1(s.recorded))
	ctx.Step(`^it answers 200 with the skill "([^"]+)" from source "([^"]+)" and no notice$`, g2(s.skillCandidate))
	ctx.Step(`^the skill source was asked for prefix "([^"]+)"$`, g1(s.askedSkillPrefix))
	ctx.Step(`^it answers 200 with the candidates "([^"]+)" and "([^"]+)"$`, g2(s.candidates))
	ctx.Step(`^the file source was asked for prefix "([^"]+)"$`, g1(s.askedPrefix))
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_session_routes(t *testing.T) {
	srtOuterT = t
	suite := godog.TestSuite{
		Name:                "dh_s_19_routes_access_event_stream_and_conversation_api_session_routes",
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_session_routes,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_session_routes.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("session routes scenarios failed")
	}
}
