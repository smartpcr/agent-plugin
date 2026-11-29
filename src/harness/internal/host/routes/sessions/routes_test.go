package sessions_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return bg }
func (owner) FormToken() string           { return "form-p1" }

func root(t *testing.T) *cordis.Context {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	return r
}

// table registers sessions.Routes(d) on a table whose every request comes from
// the owner, resolving sessions over stores.
func table(t *testing.T, r *cordis.Context, d sessions.Deps, stores access.Stores, origin func() string) *web.Routes {
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Origin: origin, Resolver: stores,
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessions.Routes(d)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	return routes
}

// The registered table equals the committed testdata/routes.golden; every
// changing route is an Action or an Upload, which host/web holds to the forgery
// check, and prompt, queue, rename and model may resume the session (M3-C-2).
func TestRoutesGolden(t *testing.T) {
	routes := table(t, root(t), sessions.Deps{}, access.Stores{}, nil)
	var b strings.Builder
	got := map[string]web.Info{}
	for _, in := range routes.List() {
		got[in.Name] = in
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
	golden.Assert(t, "routes", b.String())
	for name, in := range got {
		if in.Method != http.MethodGet && in.Kind != web.Action && in.Kind != web.Upload {
			t.Errorf("%s changes state as %s, outside the forgery check", name, in.Kind)
		}
	}
	for _, name := range []string{"session.prompt", "session.queue", "session.unqueue", "session.rename", "session.model"} {
		if got[name].Activation != web.MayResume {
			t.Errorf("%s activation %d, want MayResume", name, got[name].Activation)
		}
	}
	if _, ok := got["session.follow"]; ok {
		t.Error("session.follow is host/stream's")
	}
}

// seed is a sqlite store in t.TempDir() holding session s1 whose assistant
// message carries script.
func seed(t *testing.T, r *cordis.Context, text string) (*sqlite.Store, session.Service) {
	t.Helper()
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	svc := session.NewService(r, st, session.Config{})
	h := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}}))
	user := must(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hello")))
	reply := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.TextBlock(text)))
	must(h.Append(bg, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user}))))
	must(h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: reply}))))
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	return st, svc
}

// No model text before safe rendering (M3-C-1): the session page and its
// history draw the events' kind, seq and time and no part of the message text.
func TestPlaceholderDrawsNoModelText(t *testing.T) {
	r := root(t)
	const text = "<script>alert(1)</script>"
	st, _ := seed(t, r, text)
	q := query.New(st)
	routes := table(t, r, sessions.Deps{Query: func() (*query.Service, bool) { return q, true }}, access.Stores{Sessions: q}, nil)
	for _, path := range []string{"/sessions/s1", "/sessions/s1/events?at=0", "/"} {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, body)
		}
		for _, part := range []string{"script", "alert", "hello"} {
			if strings.Contains(body, part) {
				t.Errorf("GET %s draws %q:\n%s", path, part, body)
			}
		}
		if path != "/" && (!strings.Contains(body, event.AssistantMessage.Name()) || !strings.Contains(body, `data-seq="1"`)) {
			t.Errorf("GET %s does not draw the events by kind and seq:\n%s", path, body)
		}
	}
}

// fakeCommands answers completions as host/conversation does; nothing else.
type fakeCommands struct{ conversation.Commands }

func (fakeCommands) Completions(kind, _ string) []string {
	if kind == conversation.CompletionSkill {
		return []string{}
	}
	return nil
}

type fakeFiles struct{ prefix string }

func (f *fakeFiles) Files(_ context.Context, _ session.ID, prefix string) ([]string, error) {
	f.prefix = prefix
	return []string{"a/main.go", "a/main_test.go"}, nil
}

// Skill completions are held open (H-6): an empty list with the not-available-yet
// key; file completions answer the file source's candidates.
func TestCompletions(t *testing.T) {
	r := root(t)
	st, _ := seed(t, r, "reply")
	files := &fakeFiles{}
	d := sessions.Deps{
		Commands: func() (conversation.Commands, bool) { return fakeCommands{}, true },
		Files:    func() (sessions.FileSource, bool) { return files, true },
	}
	routes := table(t, r, d, access.Stores{Sessions: query.New(st)}, nil)
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	code, body := get("/sessions/s1/completions/skill?q=a")
	if code != http.StatusOK || strings.Contains(body, "<li>") || !strings.Contains(body, `data-notice="`+conversation.NotAvailable().Key+`"`) {
		t.Fatalf("skill: %d %s", code, body)
	}
	code, body = get("/sessions/s1/completions/file?q=a")
	if code != http.StatusOK || !strings.Contains(body, "<li>a/main.go</li>") || !strings.Contains(body, "<li>a/main_test.go</li>") ||
		strings.Contains(body, "data-notice") || files.prefix != "a" {
		t.Fatalf("file: %d %s (prefix %q)", code, body, files.prefix)
	}
	if code, body = get("/sessions/s1/completions/other"); code != http.StatusNotFound {
		t.Fatalf("other: %d %s", code, body)
	}
}

type stubPrompt struct{}

func (stubPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "test", Order: prompt.OrderHarness, Owner: "sessions-test", Text: "You are the test agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (stubPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

const route vocab.RouteID = "r/a"

// rig is a host on loopback whose session routes are the mounted
// host.routes.sessions component, activator included.
type rig struct {
	srv  *httptest.Server
	st   *sqlite.Store
	reg  agent.Registry
	tr   *model.Transport
	cmds conversation.Commands
	ws   *workspace.Registry
}

// conversationHost is the real conversation commands over a driven registry on
// a sqlite store in t.TempDir(), the fake model answering turns, served by the
// mounted routes component on a loopback listener. The store is also the home
// database, so the component reads the same workspace registry as ws.
func conversationHost(t *testing.T, turns ...model.Turn) *rig {
	t.Helper()
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(func() { r.Dispose(); _ = st.Close(bg) })
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(r.Use(c, cordis.None{})).Wait())
	}
	var tsvc tools.Service
	must(0, must(r.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		tsvc, err = tools.Key.Get(c)
		return err
	})).Wait())
	folds := views.New()
	svc := session.NewService(r, st, session.Config{Folder: folds})
	reg := agent.NewRegistry(r)
	rt := llm.New()
	tr := model.NewTransport(t, turns...)
	model.Register(t, rt, route, tr)
	scopes := scope.NewTable(r)
	var drvCtx *cordis.Context
	must(0, must(r.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
	must(reg.SetFactory(r, must(driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: scopes, Models: rt, Tools: tsvc, Prompt: stubPrompt{},
	}))))
	cat := must(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
	presets := must(agentpreset.New(r, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "test"}))
	if err := presets.Load(agentpreset.Config{Default: "test-preset"}, []agentpreset.Declaration{{ID: "test-preset"}}); err != nil {
		t.Fatal(err)
	}
	cmds := must(conversation.New(conversation.Options{Owner: r, Agents: reg, Sessions: svc, Store: st, Presets: presets,
		Views: folds, Config: conversation.Config{Route: route, Models: []string{model.ModelName}}}))
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: access.Stores{Sessions: query.New(st)},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	for _, provide := range []func() error{
		func() error { _, err := web.Key.Provide(r, routes); return err },
		func() error { _, err := conversation.Key.Provide(r, cmds); return err },
		func() error { _, err := session.StoreKey.Provide(r, store.Store(st)); return err },
		func() error { _, err := agent.Agents.Provide(r, reg); return err },
		func() error { _, err := kv.DBKey.Provide(r, kv.DB(st)); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	must(0, must(r.Use(sessions.Component, sessions.Config{})).Wait())
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return &rig{srv: srv, st: st, reg: reg, tr: tr, cmds: cmds, ws: must(workspace.Open(bg, st))}
}

// send sends a same-origin form with the owner's form token, url-encoded or,
// with multi, as multipart/form-data.
func send(t *testing.T, srv *httptest.Server, method, path string, fields url.Values, multi bool) (int, string) {
	t.Helper()
	fields.Set(web.TokenField, owner{}.FormToken())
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
	req := must(http.NewRequest(method, srv.URL+path, body))
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Accept", "application/json")
	resp := must(srv.Client().Do(req))
	defer resp.Body.Close()
	return resp.StatusCode, string(must(io.ReadAll(resp.Body)))
}

func post(t *testing.T, srv *httptest.Server, path string, fields url.Values) (int, string) {
	t.Helper()
	return send(t, srv, http.MethodPost, path, fields, false)
}

// Prompt over HTTP is idempotent (TC-05s): the same request id sent twice, once
// url-encoded and once as the composer's multipart form, answers the same
// receipt and the log holds one user message.
func TestPromptIsIdempotent(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	h := conversationHost(t, model.Reply("hi there"))
	srv, st, reg, tr, cmds := h.srv, h.st, h.reg, h.tr, h.cmds
	c := must(cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}}))
	path := "/sessions/" + string(c.Session) + "/prompt"
	form := func() url.Values { return url.Values{"requestId": {"req-1"}, "text": {"hello"}} }
	code1, body1 := post(t, srv, path, form())
	if code1 != http.StatusOK {
		t.Fatalf("first prompt: %d %s", code1, body1)
	}
	code2, body2 := send(t, srv, http.MethodPost, path, form(), true)
	if code2 != http.StatusOK {
		t.Fatalf("second prompt: %d %s", code2, body2)
	}
	type receipt struct {
		Session, Message string
		Seq              uint64
	}
	var r1, r2 receipt
	if err := json.Unmarshal([]byte(body1), &r1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(body2), &r2); err != nil {
		t.Fatal(err)
	}
	if r1 != r2 || r1.Message != "req-1" || r1.Session != string(c.Session) {
		t.Fatalf("receipts %+v and %+v differ", r1, r2)
	}
	if err := tr.WaitRequests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	a, ok := reg.Get(c.Session)
	if !ok {
		t.Fatal("the session is not live")
	}
	if err := agent.WaitIdle(ctx, a); err != nil {
		t.Fatal(err)
	}
	o := must(query.New(st).Observe(ctx, c.Session, query.Window{Limit: query.MaxWindow}))
	users := 0
	for _, rec := range o.Events {
		if rec.Type == event.UserMessage.Name() {
			users++
		}
	}
	if users != 1 {
		t.Fatalf("the log holds %d user messages, want 1", users)
	}
}
