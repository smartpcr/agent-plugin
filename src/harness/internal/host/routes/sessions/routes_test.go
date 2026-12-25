package sessions_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/setup"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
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
	return tableOf(t, r, sessions.Routes(d), stores, origin)
}

// tableOf is table over the routes rs.
func tableOf(t *testing.T, r *cordis.Context, rs []web.Route, stores access.Stores, origin func() string) *web.Routes {
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Origin: origin, Resolver: stores,
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, rs...)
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

// The session page and its history draw through ui/transcript (Stage 4.3;
// H-8): the user's text escaped, the model's script stripped by ui/render, and
// the home page draws no message text.
func TestTranscriptDrawsSafeText(t *testing.T) {
	r := root(t)
	st, _ := seed(t, r, "<script>alert(1)</script>")
	q := query.New(st)
	routes := table(t, r, sessions.Deps{Query: func() (*query.Service, bool) { return q, true }}, access.Stores{Sessions: q}, nil)
	for _, path := range []string{"/sessions/s1", "/sessions/s1/events?at=0", "/"} {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, body)
		}
		if strings.Contains(body, "<script>alert") {
			t.Errorf("GET %s draws the model's script:\n%s", path, body)
		}
		if path == "/" {
			if strings.Contains(body, "hello") {
				t.Errorf("GET / draws message text:\n%s", body)
			}
			continue
		}
		if !strings.Contains(body, `<div class="t-user">hello</div>`) || !strings.Contains(body, `data-seq="1"`) {
			t.Errorf("GET %s does not draw the transcript nodes:\n%s", path, body)
		}
	}
}

// readiness is a fixed setup.Readiness.
type readiness struct {
	st  setup.State
	err error
}

func (r readiness) State(context.Context) (setup.State, error) { return r.st, r.err }
func (readiness) Defer()                                       {}

// DH-T-WEBAPP-5: the home page sends the browser to setup while no model is
// usable and setup was not deferred; ready, deferred, unreadable or absent
// readiness serves the home page.
func TestHomeRedirectsToSetup(t *testing.T) {
	r := root(t)
	st, _ := seed(t, r, "reply")
	q := query.New(st)
	for _, c := range []struct {
		name   string
		setup  func() (setup.Readiness, bool)
		want   int
		logged bool
	}{
		{"not ready", func() (setup.Readiness, bool) { return readiness{}, true }, http.StatusSeeOther, false},
		{"ready", func() (setup.Readiness, bool) { return readiness{st: setup.State{Ready: true}}, true }, http.StatusOK, false},
		{"deferred", func() (setup.Readiness, bool) { return readiness{st: setup.State{Deferred: true}}, true }, http.StatusOK, false},
		{"unreadable", func() (setup.Readiness, bool) { return readiness{err: errors.New("boom")}, true }, http.StatusOK, true},
		{"no setup component", func() (setup.Readiness, bool) { return nil, false }, http.StatusOK, false},
		{"no lookup", nil, http.StatusOK, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			var logged []string
			routes := table(t, r, sessions.Deps{Query: func() (*query.Service, bool) { return q, true }, Setup: c.setup,
				Log: func(format string, args ...any) {
					mu.Lock()
					defer mu.Unlock()
					logged = append(logged, fmt.Sprintf(format, args...))
				}}, access.Stores{Sessions: q}, nil)
			defer func() {
				mu.Lock()
				defer mu.Unlock()
				if got := slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, "boom") }); got != c.logged {
					t.Errorf("readiness error logged = %v, want %v: %q", got, c.logged, logged)
				}
			}()
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			if rec.Code != c.want {
				t.Fatalf("GET / = %d, want %d: %s", rec.Code, c.want, rec.Body.String())
			}
			if c.want == http.StatusSeeOther && rec.Header().Get("Location") != setup.Path {
				t.Fatalf("GET / goes to %q, want %q", rec.Header().Get("Location"), setup.Path)
			}
		})
	}
}

// A node the routes' own transcript cannot fold is drawn as the one "could
// not render" node beside the others, and the fold's cause goes to Deps.Log.
func TestTranscriptFailureIsLogged(t *testing.T) {
	r := root(t)
	st, _ := seed(t, r, "reply")
	q := query.New(st)
	var mu sync.Mutex
	var logged []string
	d := sessions.Deps{Query: func() (*query.Service, bool) { return q, true }, Log: func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logged = append(logged, fmt.Sprintf(format, args...))
	}}
	faulty := transcript.NodeDef{
		Kind:  "probe",
		Types: []string{event.AssistantMessage.Name()},
		Match: func(event.Event) (string, transcript.Role, bool, bool) { return "x", transcript.Start, false, true },
		Fold:  func(transcript.State, event.Event) transcript.State { panic("boom") },
		View:  func(transcript.State, ui.Req) transcript.Node { return transcript.Node{} },
	}
	routes := tableOf(t, r, sessions.RoutesDefining(d, faulty), access.Stores{Sessions: q}, nil)
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/s1", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sessions/s1: %d %s", rec.Code, body)
	}
	if !strings.Contains(body, `id="t-probe_3ax" class="t-node t-failed" data-kind="probe" data-seq="1"`) || !strings.Contains(body, `<div class="t-user">hello</div>`) {
		t.Errorf("the failed node is not drawn beside the others:\n%s", body)
	}
	if strings.Contains(body, "boom") {
		t.Errorf("the cause is drawn:\n%s", body)
	}
	mu.Lock()
	defer mu.Unlock()
	if all := strings.Join(logged, "\n"); !strings.Contains(all, "transcript: probe fold of "+event.AssistantMessage.Name()+" at seq 1: boom") {
		t.Errorf("the fold's cause is not logged: %q", logged)
	}
}

// fakeCommands is conversation commands that answer nothing.
type fakeCommands struct{ conversation.Commands }

type fakeFiles struct{ prefix string }

func (f *fakeFiles) Files(_ context.Context, _ session.ID, prefix string) ([]string, error) {
	f.prefix = prefix
	return []string{"a/main.go", "a/main_test.go"}, nil
}

func userSkill(name string, user bool) skill.Definition {
	return skill.Definition{Entry: skill.Entry{Candidate: skill.Candidate{Name: name, Description: name, ModelInvocable: true, UserInvocable: user}}}
}

// projectSkills lists, for the directory looked up, the skills named there.
type projectSkills map[string][]string

func (p projectSkills) List(_ context.Context, l skill.Lookup) (skill.Observation, error) {
	o := skill.Observation{}
	for _, n := range p[l.Dir] {
		o.Candidates = append(o.Candidates, userSkill(n, true).Candidate)
	}
	return o, nil
}

func (projectSkills) Load(context.Context, skill.Lookup, skill.Candidate) (skill.Body, error) {
	return skill.Body{}, errors.New("not loaded")
}

// Completions follow the session's working directory as the workingDirectory
// fold holds it now -- after a move, live and resumed from the store -- not the
// directory the session was created in.
func TestSkillCompletionsFollowTheWorkingDirectory(t *testing.T) {
	r := root(t)
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	svc := session.NewService(r, st, session.Config{})
	a, b := t.TempDir(), t.TempDir()
	reg := skill.New(skill.Config{}, nil)
	must(reg.RegisterProvider(r, projectSkills{a: {"alpha"}, b: {"beta"}}, skill.ProviderOptions{Name: "test.project", Class: skill.ClassProject}))
	src := sessions.CatalogueSkills(func() (session.Service, bool) { return svc, true }, func() (skill.Registry, bool) { return reg, true })
	names := func() []string {
		t.Helper()
		got := []string{}
		for _, c := range must(src.Skills(bg, "s1", "")) {
			got = append(got, c.Name+"@"+string(c.Source))
		}
		return got
	}
	h := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: a}}))
	if got := names(); !slices.Equal(got, []string{"alpha@project"}) {
		t.Fatalf("before the move: %q", got)
	}
	must(h.Append(bg, must(workdir.ChangeType.Draft(workdir.ChangePayload{Directory: b, Workspace: b, Root: b, Cause: workdir.CauseMove}))))
	if got := names(); !slices.Equal(got, []string{"beta@project"}) {
		t.Fatalf("live after the move: %q", got)
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"beta@project"}) {
		t.Fatalf("stored after the move: %q", got)
	}
}

// H-6 (step 25.8): skill completions answer the catalogue's user-invocable
// winners whose name starts with the prefix, each with its source class and no
// notice; file completions answer the file source's candidates.
func TestCompletions(t *testing.T) {
	r := root(t)
	st, svc := seed(t, r, "reply")
	files := &fakeFiles{}
	reg := skill.New(skill.Config{}, nil)
	must(reg.RegisterProvider(r, skill.Static(userSkill("review", true), userSkill("reflect", true), userSkill("refit", false), userSkill("lint", true)),
		skill.ProviderOptions{Name: "test.user", Class: skill.ClassUser}))
	must(reg.RegisterProvider(r, skill.Static(userSkill("review", true), userSkill("rebase", true)),
		skill.ProviderOptions{Name: "test.embedded", Class: skill.ClassEmbedded}))
	d := sessions.Deps{
		Commands: func() (conversation.Commands, bool) { return fakeCommands{}, true },
		Files:    func() (sessions.FileSource, bool) { return files, true },
		Skills: func() (sessions.SkillSource, bool) {
			return sessions.CatalogueSkills(func() (session.Service, bool) { return svc, true }, func() (skill.Registry, bool) { return reg, true }), true
		},
	}
	routes := table(t, r, d, access.Stores{Sessions: query.New(st)}, nil)
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	code, body := get("/sessions/s1/completions/skill?q=re")
	items := regexp.MustCompile(`<li[^>]*>[^<]*</li>`).FindAllString(body, -1)
	want := []string{`<li data-source="embedded">rebase</li>`, `<li data-source="user">reflect</li>`, `<li data-source="user">review</li>`}
	if code != http.StatusOK || strings.Contains(body, "data-notice") || !slices.Equal(items, want) {
		t.Fatalf("skill: %d %s; items %q, want %q", code, body, items, want)
	}
	if code, body = get("/sessions/s1/completions/skill?q=zz"); code != http.StatusOK || strings.Contains(body, "<li") {
		t.Fatalf("skill without a match: %d %s", code, body)
	}
	code, body = get("/sessions/s1/completions/file?q=a")
	if code != http.StatusOK || !strings.Contains(body, "<li>a/main.go</li>") || !strings.Contains(body, "<li>a/main_test.go</li>") ||
		strings.Contains(body, "data-notice") || files.prefix != "a" {
		t.Fatalf("file: %d %s (prefix %q)", code, body, files.prefix)
	}
	if code, body = get("/sessions/s1/completions/other"); code != http.StatusNotFound {
		t.Fatalf("other: %d %s", code, body)
	}

	// A file source that fails to read is a logged 500, not an empty list.
	var logged []string
	d.Files = func() (sessions.FileSource, bool) { return failingFiles{}, true }
	d.Log = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	routes = table(t, r, d, access.Stores{Sessions: query.New(st)}, nil)
	if code, body = get("/sessions/s1/completions/file?q=sub/"); code != http.StatusInternalServerError || strings.Contains(body, "<li>") {
		t.Fatalf("failing file source: %d %s, want 500", code, body)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "permission denied") {
		t.Fatalf("failing file source logged %q", logged)
	}
}

type failingFiles struct{}

func (failingFiles) Files(context.Context, session.ID, string) ([]string, error) {
	return nil, &fs.PathError{Op: "open", Path: "sub", Err: fs.ErrPermission}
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

// rig is the web profile's front on loopback: the listener, host.access,
// host.web and host.auth over the home database, and the mounted
// host.routes.sessions component, activator included. Its client signed in
// through a launch link: every request carries that cookie, and every change
// the form token of the peer it admits as.
type rig struct {
	origin string
	client *http.Client
	cookie *http.Cookie
	token  string
	st     *sqlite.Store
	reg    agent.Registry
	tr     *model.Transport
	cmds   conversation.Commands
	ws     *workspace.Registry
	root   *cordis.Context
	close  func()
}

// conversationHost is conversationHostAt over a new database in t.TempDir().
func conversationHost(t *testing.T, turns ...model.Turn) *rig {
	t.Helper()
	return conversationHostAt(t, filepath.Join(t.TempDir(), "dsh.db"), turns...)
}

// conversationHostAt is the real conversation commands over a driven registry
// on the sqlite store at path, the fake model answering turns, served by the
// mounted routes component behind real cookie admission. The store is also the
// home database, so the component reads the same workspace registry as ws.
func conversationHostAt(t *testing.T, path string, turns ...model.Turn) *rig {
	t.Helper()
	return newRig(t, path, true, turns...)
}

// bareHost is conversationHost as production mounts it today: no queue and no
// file-completion backend is provided.
func bareHost(t *testing.T, turns ...model.Turn) *rig {
	t.Helper()
	return newRig(t, filepath.Join(t.TempDir(), "dsh.db"), false, turns...)
}

func newRig(t *testing.T, path string, backends bool, turns ...model.Turn) *rig {
	t.Helper()
	return newRigWith(t, path, backends, nil, turns...)
}

// newRigWith is newRig whose conversation commands read the model catalogue
// models; nil is no catalogue.
func newRigWith(t *testing.T, path string, backends bool, models *llm.Catalogue, turns ...model.Turn) *rig {
	t.Helper()
	st := must(sqlite.Open(bg, path))
	r := cordis.New()
	r.Loggers().ClearExporters()
	var once sync.Once
	closeAll := func() { once.Do(func() { r.Dispose(); _ = st.Close(bg) }) }
	t.Cleanup(closeAll)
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
	// The scripted model takes the effort levels the model picker offers, so a
	// model change carrying one passes session.model's effort check.
	model.RegisterRoute(t, rt, llm.Route{ID: route, Adapter: model.NewAdapter(tr),
		Models: []llm.Model{{Name: model.ModelName, Efforts: []string{"low", "medium", "high"}}}})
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
		Views: folds, Config: conversation.Config{Route: route, Models: []string{model.ModelName}}, Catalogue: func() *llm.Catalogue { return models }}))
	titles := must(title.New(views.New()))
	for _, provide := range []func() error{
		func() error { _, err := conversation.Key.Provide(r, cmds); return err },
		func() error { _, err := session.StoreKey.Provide(r, store.Store(st)); return err },
		func() error { _, err := agent.Agents.Provide(r, reg); return err },
		func() error { _, err := kv.DBKey.Provide(r, kv.DB(st)); return err },
		func() error { _, err := title.Key.Provide(r, titles); return err },
		func() error { _, err := llm.RuntimeKey.Provide(r, rt); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	if backends {
		stores := func() (store.Store, bool) { return st, true }
		must(sessions.QueueKey.Provide(r, sessions.InboxQueue()))
		must(sessions.FilesKey.Provide(r, sessions.WorkspaceFiles(stores)))
	}
	for _, c := range []struct {
		c   *cordis.Component
		cfg any
	}{
		{listen.Component, listen.Config{Port: new(uint16(0))}},
		{access.Component, cordis.None{}},
		{web.Component, web.Config{}},
		{auth.Component, auth.Config{}},
		{sessions.Component, sessions.Config{}},
	} {
		must(0, must(r.Use(c.c, c.cfg)).Wait())
	}
	h := &rig{st: st, reg: reg, tr: tr, cmds: cmds, ws: must(workspace.Open(bg, st)), root: r, close: closeAll}
	var svcAuth auth.Service
	must(0, must(r.Apply("probe", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		if svcAuth, err = auth.Key.Get(ctx); err != nil {
			return err
		}
		h.origin = l.Origin()
		// The form token is the admitted peer's; only a signed-in request reaches
		// this mount to read it.
		return l.Mount(ctx, listen.Mount{Prefix: "/probe", Serve: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := listen.PeerFrom(r.Context())
			_, _ = io.WriteString(w, p.FormToken())
		})})
	}, listen.Key.Name(), auth.Key.Name())).Wait())
	h.client = &http.Client{Transport: &http.Transport{}, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(h.client.CloseIdleConnections)
	link := must(svcAuth.Mint())
	resp := must(h.client.Get(link))
	resp.Body.Close()
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.CookieName(h.origin) {
			h.cookie = &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	if h.cookie == nil {
		t.Fatalf("sign-in: %d set no session cookie", resp.StatusCode)
	}
	code, token := h.do(t, must(http.NewRequest(http.MethodGet, h.origin+"/probe", nil)), true)
	if code != http.StatusOK || token == "" {
		t.Fatalf("form token: %d %q", code, token)
	}
	h.token = token
	return h
}

// do sends req, with the session cookie when signed, and answers its status
// and body.
func (h *rig) do(t *testing.T, req *http.Request, signed bool) (int, string) {
	t.Helper()
	if signed {
		req.AddCookie(h.cookie)
	}
	resp := must(h.client.Do(req))
	defer resp.Body.Close()
	return resp.StatusCode, string(must(io.ReadAll(resp.Body)))
}

// form is a same-origin form request, url-encoded or, with multi, as
// multipart/form-data; token is the form token it carries, "" for none.
func (h *rig) form(method, path, token string, fields url.Values, multi bool) *http.Request {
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
	req := must(http.NewRequest(method, h.origin+path, body))
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Origin", h.origin)
	req.Header.Set("Accept", "application/json")
	return req
}

// send sends a signed-in form with the peer's form token.
func send(t *testing.T, h *rig, method, path string, fields url.Values, multi bool) (int, string) {
	t.Helper()
	return h.do(t, h.form(method, path, h.token, fields, multi), true)
}

func post(t *testing.T, h *rig, path string, fields url.Values) (int, string) {
	t.Helper()
	return send(t, h, http.MethodPost, path, fields, false)
}

// fetch is a signed-in GET.
func fetch(t *testing.T, h *rig, path string) (int, string) {
	t.Helper()
	return h.do(t, must(http.NewRequest(http.MethodGet, h.origin+path, nil)), true)
}

// Prompt over HTTP is idempotent (TC-05s) and admitted only with a signed-in
// cookie and its form token: without the cookie, or with a missing or foreign
// token, the request is refused and appends nothing. The same request id sent
// twice, once url-encoded and once as the composer's multipart form, answers
// the same receipt and the log holds one user message.
func TestPromptIsIdempotent(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	h := conversationHost(t, model.Reply("hi there"))
	st, reg, tr, cmds := h.st, h.reg, h.tr, h.cmds
	c := must(cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}}))
	path := "/sessions/" + string(c.Session) + "/prompt"
	form := func() url.Values { return url.Values{"requestId": {"req-1"}, "text": {"hello"}} }
	for _, r := range []struct {
		name   string
		token  string
		signed bool
		want   int
	}{
		{"no cookie", h.token, false, http.StatusUnauthorized},
		{"no token", "", true, http.StatusForbidden},
		{"foreign token", "form-p1", true, http.StatusForbidden},
	} {
		if code, body := h.do(t, h.form(http.MethodPost, path, r.token, form(), r.name == "foreign token"), r.signed); code != r.want {
			t.Errorf("%s: %d %s, want %d", r.name, code, body, r.want)
		}
	}
	code1, body1 := post(t, h, path, form())
	if code1 != http.StatusOK {
		t.Fatalf("first prompt: %d %s", code1, body1)
	}
	code2, body2 := send(t, h, http.MethodPost, path, form(), true)
	if code2 != http.StatusOK {
		t.Fatalf("second prompt: %d %s", code2, body2)
	}
	type receipt struct {
		Session, Message string
		Seq              uint64
		Duplicate        bool
	}
	var r1, r2 receipt
	if err := json.Unmarshal([]byte(body1), &r1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(body2), &r2); err != nil {
		t.Fatal(err)
	}
	if r1.Duplicate || !r2.Duplicate || r1.Seq != r2.Seq || r1.Message != "req-1" || r2.Message != "req-1" || r1.Session != string(c.Session) {
		t.Fatalf("receipts %+v and %+v: want the first answered again as a duplicate", r1, r2)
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
	if users := count(t, st, c.Session, event.UserMessage.Name()); users != 1 {
		t.Fatalf("the log holds %d user messages, want 1", users)
	}
}

// count is the number of events of kind in id's log.
func count(t *testing.T, st *sqlite.Store, id session.ID, kind string) int {
	t.Helper()
	o := must(query.New(st).Observe(bg, id, query.Window{Limit: query.MaxWindow}))
	n := 0
	for _, rec := range o.Events {
		if rec.Type == kind {
			n++
		}
	}
	return n
}

// The sidebar deletes a session this host created and holds idle: the route
// lets it go and the store deletes it, where before it answered 409
// session/writer-held for every session the host had opened.
func TestDeletingASessionTheHostHoldsIdle(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	h := conversationHost(t)
	c := must(h.cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}}))
	if _, ok := h.reg.Get(c.Session); !ok {
		t.Fatal("the created session is not held by the host")
	}
	var told []session.ID
	must(session.Deleted.On(h.root, func(_ *cordis.Context, id session.ID) error { told = append(told, id); return nil }))
	if code, body := send(t, h, http.MethodDelete, "/sessions/"+string(c.Session), url.Values{}, false); code != http.StatusNoContent {
		t.Fatalf("DELETE: %d %s, want 204", code, body)
	}
	if _, err := h.st.Stat(ctx, string(c.Session)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the deleted session stats %v, want not found", err)
	}
	if len(told) != 1 || told[0] != c.Session {
		t.Fatalf("session.Deleted told of %v, want the deleted session once", told)
	}
}
