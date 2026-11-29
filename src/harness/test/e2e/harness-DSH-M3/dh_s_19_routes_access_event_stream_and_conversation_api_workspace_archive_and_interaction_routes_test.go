//go:build e2e

// Stage 2.10 (DH-S-19) workspace archive and interaction routes, end to end:
// archive with running work over a real replay turn on a SQLite store in a temp
// home served on a loopback listener (TC-13s), a settled interaction answering
// 409 over a fake human.Registry (TC-13a), a directory grant revoked over the
// store (TC-13s), and archtest rule 7 plus the committed routes.golden (TC-10s).
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/answerer"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

const warRoute vocab.RouteID = "r/war"

var warBG = context.Background()

// warOuterT is the test running the suite; scenario temp dirs come from it.
var warOuterT *testing.T

// warFatal is the panic a warTB.Fatalf raises; warGuard turns it into the step's error.
type warFatal struct{ msg string }

// warTB is a scenario-scoped testing.TB for the test kit: its cleanups run when
// the scenario ends and its errors fail the scenario, not the whole suite.
type warTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (t *warTB) Helper() {}

func (t *warTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *warTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}

func (t *warTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *warTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(warFatal{fmt.Sprintf(format, args...)})
}

func (t *warTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *warTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

// finish runs the cleanups last first and reports every error recorded.
func (t *warTB) finish() error {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(warFatal); !ok {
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

// warGuard runs step, turning a warTB fatal into the step's error.
func warGuard(step func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if f, ok := r.(warFatal); ok {
				err = errors.New(f.msg)
				return
			}
			panic(r)
		}
	}()
	return step()
}

// warOwner is the host owner, the peer of every request.
type warOwner struct{}

func (warOwner) ID() string                  { return "p1" }
func (warOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (warOwner) Context() context.Context    { return warBG }
func (warOwner) FormToken() string           { return "form-p1" }

// warPrompt is a Prompter of one fixed section and no tools.
type warPrompt struct{}

func (warPrompt) Assemble(context.Context, prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "e2e", Order: prompt.OrderHarness, Owner: "war-e2e", Text: "You are the e2e agent."}}}
	fp, err := vocab.Digest(a.Sections[0].Text)
	a.Fingerprint = fp
	return a, err
}

func (warPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// warAgent is a live agent over a stored session; it is idle and never stopped.
type warAgent struct {
	ref agent.Ref
	h   session.Handle
	sc  *scope.Scope
}

func (f *warAgent) Ref() agent.Ref                              { return f.ref }
func (f *warAgent) Session() session.ReadSession                { return f.h }
func (f *warAgent) Scope() *cordis.Context                      { return f.sc.Ctx() }
func (f *warAgent) ScopeKey() scope.Key                         { return f.sc.Key() }
func (f *warAgent) State() agent.State                          { return agent.StateLive }
func (f *warAgent) Status() agent.Status                        { return agent.StatusIdle }
func (f *warAgent) Stop(context.Context, agent.StopCause) error { return nil }
func (f *warAgent) Close(ctx context.Context) error {
	_ = f.sc.Close()
	return f.h.Close(ctx)
}

// warSettled is a human.Registry whose i1 has settled; it counts Answer calls.
type warSettled struct {
	human.Registry
	answers atomic.Int32
}

func (r *warSettled) PendingAll() []human.Item { return nil }
func (r *warSettled) Settled(id human.ID) bool { return id == "i1" }
func (r *warSettled) Answer(context.Context, human.Actor, human.ID, human.Answer) error {
	r.answers.Add(1)
	return nil
}

type warState struct {
	t *warTB

	root   *cordis.Context
	home   string
	reg    *workspace.Registry
	agents agent.Registry
	svc    session.Service
	srv    *httptest.Server

	// archive scenario
	live  agent.Agent
	model *fakemodel.Scripted

	// interaction scenario
	settled *warSettled

	// grant scenario
	fake  *warAgent
	grant approval.Grant

	status int
	body   string

	// archtest scenario
	modRoot    string
	pkgs       []archtest.Package
	rule7      archtest.Rule
	violations []string
}

func (s *warState) must(err error) {
	if err != nil {
		s.t.Fatal(err)
	}
}

// warMust fails the step (through warGuard) when err is set.
func warMust[T any](v T, err error) T {
	if err != nil {
		panic(warFatal{err.Error()})
	}
	return v
}

func (s *warState) newRoot() *cordis.Context {
	r := cordis.New()
	r.Loggers().ClearExporters()
	s.t.Cleanup(r.Dispose)
	return r
}

// serve registers workspaces.Routes(d) for the owner on a loopback listener.
func (s *warState) serve(d workspaces.Deps, stores access.Stores) {
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: stores,
		Peer: func(*http.Request) (listen.Peer, bool) { return warOwner{}, true }})
	f := warMust(s.root.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, workspaces.Routes(d)...)
		return err
	}))
	s.t.Cleanup(f.Dispose)
	s.must(f.Wait())
	s.srv = httptest.NewServer(routes)
	s.t.Cleanup(s.srv.Close)
	origin = s.srv.URL
	if !strings.HasPrefix(s.srv.URL, "http://127.0.0.1:") {
		s.t.Fatalf("listener %s is not on IPv4 loopback", s.srv.URL)
	}
}

// host seats session s1 through factory on a SQLite store in a temp home and
// serves the workspaces routes over it.
func (s *warState) host(factory func(r *cordis.Context, svc session.Service, tab scope.Table, st *sqlite.Store) agent.Factory, extra workspaces.Deps, route vocab.RouteID) {
	s.home = temphome.Dir(s.t)
	s.must(os.MkdirAll(s.home, 0o700))
	st := warMust(sqlite.Open(warBG, filepath.Join(s.home, "dsh.db")))
	s.t.Cleanup(func() { _ = st.Close(warBG) })
	s.root = s.newRoot()
	s.reg = warMust(workspace.Open(warBG, st))
	s.svc = session.NewService(s.root, st, session.Config{})
	tab := scope.NewTable(s.root)
	s.agents = agent.NewRegistry(s.root)
	warMust(s.agents.SetFactory(s.root, factory(s.root, s.svc, tab, st)))
	h := warMust(s.agents.Create(s.root, agent.CreateOptions{Session: "s1", Model: agent.ModelSelection{Route: route}}))
	s.t.Cleanup(func() { _ = h.Dispose(warBG) })
	d := workspaces.Deps{
		Workspaces: func(context.Context) (*workspace.Registry, error) { return s.reg, nil },
		Archiver: func(context.Context) (*workspace.Archiver, error) {
			return workspace.NewArchiver(s.reg, workspace.AgentProvider(s.agents), workspace.LeaseProvider(st, st.Instance())), nil
		},
		Documents:    func(context.Context) (string, error) { return s.home, nil },
		Interactions: extra.Interactions,
		Grants:       extra.Grants,
	}
	s.serve(d, access.Stores{Sessions: query.New(st, query.WithWorkspaces(s.reg)), Workspaces: s.reg})
}

// do sends a same-origin request with the owner's form token.
func (s *warState) do(method, path string, fields url.Values) error {
	if fields == nil {
		fields = url.Values{}
	}
	var body io.Reader
	if method != http.MethodGet {
		fields.Set(web.TokenField, warOwner{}.FormToken())
		body = strings.NewReader(fields.Encode())
	} else if len(fields) > 0 {
		path += "?" + fields.Encode()
	}
	req, err := http.NewRequest(method, s.srv.URL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.srv.URL)
	req.Header.Set("Accept", "application/json")
	resp, err := s.srv.Client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	s.status, s.body = resp.StatusCode, string(b)
	return err
}

// --- Scenario: Archive with running work ---

func (s *warState) runningReplayTurn(sid string) error {
	if sid != "s1" {
		return fmt.Errorf("the host seats s1, not %q", sid)
	}
	s.model = fakemodel.NewScripted(s.t, fakemodel.Blocks())
	s.host(func(r *cordis.Context, svc session.Service, tab scope.Table, _ *sqlite.Store) agent.Factory {
		for _, c := range []*cordis.Component{scope.Component, core.Component} {
			fib := warMust(r.Use(c, cordis.None{}))
			s.must(fib.Wait())
		}
		var tsvc tools.Service
		fib := warMust(r.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
			tsvc, err = tools.Key.Get(c)
			return err
		}))
		s.must(fib.Wait())
		rt := llm.New()
		fakemodel.RegisterScripted(s.t, rt, warRoute, s.model)
		var drvCtx *cordis.Context
		fib = warMust(r.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil }))
		s.must(fib.Wait())
		return warMust(driver.NewFactory(driver.FactoryOptions{Context: drvCtx, Sessions: svc, Scopes: tab, Models: rt, Tools: tsvc, Prompt: warPrompt{}}))
	}, workspaces.Deps{}, warRoute)
	a, ok := s.agents.Get("s1")
	if !ok {
		return errors.New("no live agent for s1")
	}
	s.live = a
	if _, err := agent.Send(warBG, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "go"}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(warBG, 10*time.Second)
	defer cancel()
	if err := s.model.WaitAttempts(ctx, 1); err != nil {
		return fmt.Errorf("the replay turn never reached the model: %w", err)
	}
	if st := a.Status(); st != agent.StatusRunning {
		return fmt.Errorf("s1 status = %s, want running", st)
	}
	return nil
}

func warSplit(req string) (string, string, error) {
	method, path, ok := strings.Cut(req, " ")
	if !ok {
		return "", "", fmt.Errorf("request %q is not METHOD PATH", req)
	}
	return method, path, nil
}

func (s *warState) send(req string) error {
	method, path, err := warSplit(req)
	if err != nil {
		return err
	}
	return s.do(method, path, nil)
}

func (s *warState) sendStop(req string) error {
	method, path, err := warSplit(req)
	if err != nil {
		return err
	}
	return s.do(method, path, url.Values{"stop": {"1"}})
}

func (s *warState) answers(code int) error {
	if s.status != code {
		return fmt.Errorf("status = %d %s, want %d", s.status, s.body, code)
	}
	return nil
}

func (s *warState) conflictNamingTurn() error {
	if s.status != http.StatusConflict || !strings.Contains(s.body, "running a turn") {
		return fmt.Errorf("archive of a running turn = %d %s, want 409 naming the running turn", s.status, s.body)
	}
	return nil
}

func (s *warState) archiveIs(sid string, want workspace.ArchiveState) error {
	f, err := s.reg.Flags(warBG, session.ID(sid))
	if err != nil {
		return err
	}
	if f.Archive != want {
		return fmt.Errorf("session %s reads archive %q, want %q", sid, f.Archive, want)
	}
	return nil
}

func (s *warState) turnCancelled(sid string) error {
	evs, err := s.live.Session().Read(warBG, 0, 0)
	if err != nil {
		return err
	}
	var end *event.TurnEnd
	for _, ev := range evs {
		if te, err := event.TurnEndType.As(ev); err == nil {
			end = &te
		}
	}
	if end == nil || end.Turn != 1 || end.Reason.Kind != event.ReasonAborted {
		return fmt.Errorf("%s turn/end = %+v, want turn 1 ended %s (cancelled)", sid, end, event.ReasonAborted)
	}
	if st := s.live.Status(); st == agent.StatusRunning {
		return fmt.Errorf("%s is still running after stop=1", sid)
	}
	return nil
}

// --- Scenario: Settled interaction answers 409 ---

func (s *warState) settledRegistry(id string) error {
	if id != "i1" {
		return fmt.Errorf("the fake settles i1, not %q", id)
	}
	s.settled = &warSettled{}
	s.root = s.newRoot()
	s.serve(workspaces.Deps{Interactions: func() (human.Registry, bool) { return s.settled, true }}, access.Stores{})
	return nil
}

func (s *warState) driveWithToken(req string) error {
	method, path, err := warSplit(req)
	if err != nil {
		return err
	}
	return s.do(method, path, url.Values{"outcome": {string(human.OutcomeAllowedOnce)}})
}

func (s *warState) answerCalls(n int) error {
	if got := s.settled.answers.Load(); int(got) != n {
		return fmt.Errorf("Answer called %d times, want %d", got, n)
	}
	return nil
}

// --- Scenario: Grant revoke over the store ---

func (s *warState) liveSessionWithGrant(sid string) error {
	if sid != "s1" {
		return fmt.Errorf("the host seats s1, not %q", sid)
	}
	g := approval.NewGrants()
	s.host(func(_ *cordis.Context, svc session.Service, tab scope.Table, _ *sqlite.Store) agent.Factory {
		return agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
			h, err := svc.Create(warBG, nil, session.CreateOptions{Header: session.Header{ID: string(o.Session), Cwd: s.home}})
			if err != nil {
				return nil, err
			}
			sc, err := tab.New(owner, string(o.Session))
			if err != nil {
				return nil, err
			}
			s.fake = &warAgent{ref: ref, h: h, sc: sc}
			return s.fake, nil
		})
	}, workspaces.Deps{Grants: func() (workspaces.GrantDeps, bool) {
		return workspaces.GrantDeps{Table: g, Agents: s.agents, Sessions: s.svc}, true
	}}, "")
	reg := human.New()
	answerer.Register(s.t, s.root, reg, workspaces.ChannelUI, answerer.AllowSession())
	warMust(reg.Bind(s.root, s.fake.ref, human.Binding{Channel: workspaces.ChannelUI}))
	svc := approval.New(approval.Config{Registry: reg, Grants: g})
	dir := filepath.Join(s.home, "granted")
	s.must(os.MkdirAll(dir, 0o700))
	if _, err := svc.Request(warBG, s.fake.h, approval.Request{Agent: s.fake.ref, Tool: "write", Call: "c1", Origin: "model", Reason: "writes",
		Subject: &approval.Subject{Kind: approval.ScopeDirectory, Path: dir}}); err != nil {
		return err
	}
	if err := s.do(http.MethodGet, "/sessions/s1/grants", nil); err != nil {
		return err
	}
	var list []approval.Grant
	if s.status != http.StatusOK || json.Unmarshal([]byte(s.body), &list) != nil || len(list) != 1 {
		return fmt.Errorf("grants = %d %s, want one", s.status, s.body)
	}
	if list[0].Subject.Kind != approval.ScopeDirectory {
		return fmt.Errorf("grant %+v is not a directory grant", list[0])
	}
	s.grant = list[0]
	created := false
	for _, ev := range warMust(s.fake.h.Read(warBG, 0, 0)) {
		if c, err := approval.GrantCreatedType.As(ev); err == nil && c.ID == s.grant.ID {
			created = true
		}
	}
	if !created {
		return fmt.Errorf("the store holds no grant/created for %s", s.grant.ID)
	}
	return nil
}

func (s *warState) revoke(req string) error {
	method, path, err := warSplit(req)
	if err != nil {
		return err
	}
	if err := s.do(method, strings.ReplaceAll(path, "{gid}", s.grant.ID), nil); err != nil {
		return err
	}
	if s.status != http.StatusNoContent {
		return fmt.Errorf("revoke = %d %s, want 204", s.status, s.body)
	}
	return nil
}

func (s *warState) follows(req string) error { return s.send(req) }

func (s *warState) grantListEmpty() error {
	if s.status != http.StatusOK || strings.TrimSpace(s.body) != "[]" {
		return fmt.Errorf("grants after revoke = %d %s, want []", s.status, s.body)
	}
	return nil
}

func (s *warState) grantEnded(reason string) error {
	var ended *approval.GrantEnded
	for _, ev := range warMust(s.fake.h.Read(warBG, 0, 0)) {
		if e, err := approval.GrantEndedType.As(ev); err == nil && e.ID == s.grant.ID {
			if ended != nil {
				return fmt.Errorf("grant %s ended twice", s.grant.ID)
			}
			ended = &e
		}
	}
	if ended == nil {
		return fmt.Errorf("the store records no grant/ended for %s", s.grant.ID)
	}
	if ended.Reason != reason || ended.By != access.OwnerPrincipal().Kind {
		return fmt.Errorf("grant/ended = %+v, want reason %q by %q", *ended, reason, access.OwnerPrincipal().Kind)
	}
	return nil
}

// --- Scenario: Route packages stay independent ---

func (s *warState) moduleTree() error {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return fmt.Errorf("no harness module at %s: %v", root, err)
	}
	s.modRoot = root
	return nil
}

func (s *warState) rule7Runs() error {
	tool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("service:go-toolchain: the go tool is required: %w", err)
	}
	cmd := exec.Command(tool, "list", "-e", "-deps", "-json", "./...")
	cmd.Dir = s.modRoot
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go list -deps ./...: %v\n%s", err, stderr.String())
	}
	if s.pkgs, err = archtest.Parse(bytes.NewReader(out)); err != nil {
		return err
	}
	i := slices.IndexFunc(archtest.Rules, func(r archtest.Rule) bool { return strings.HasPrefix(r.Name, "rule 7:") })
	if i < 0 {
		return errors.New("archtest.Rules has no rule 7")
	}
	s.rule7 = archtest.Rules[i]
	if s.rule7.Module != archtest.HarnessModule {
		return fmt.Errorf("rule 7 reads %s, want %s", s.rule7.Module, archtest.HarnessModule)
	}
	s.violations = s.rule7.Check(s.pkgs)
	return nil
}

func (s *warState) noCrossImport() error {
	if len(s.violations) != 0 {
		return fmt.Errorf("rule 7 over the tree: %q", s.violations)
	}
	i := slices.IndexFunc(s.pkgs, func(p archtest.Package) bool { return p.ImportPath == archtest.RoutesWorkspacesPackage })
	if i < 0 {
		return fmt.Errorf("go list did not load %s", archtest.RoutesWorkspacesPackage)
	}
	for _, p := range s.pkgs {
		for _, pair := range [][2]string{{archtest.RoutesWorkspacesPackage, archtest.RoutesSessionsPackage}, {archtest.RoutesSessionsPackage, archtest.RoutesWorkspacesPackage}} {
			if p.ImportPath != pair[0] && !strings.HasPrefix(p.ImportPath, pair[0]+"/") {
				continue
			}
			for _, imp := range p.Imports {
				if imp == pair[1] || strings.HasPrefix(imp, pair[1]+"/") {
					return fmt.Errorf("%s imports %s", p.ImportPath, imp)
				}
			}
		}
	}
	return nil
}

func (s *warState) seededCrossImport() error {
	seeded := []archtest.Package{
		{ImportPath: archtest.RoutesSessionsPackage, Name: "sessions", GoFiles: []string{"a.go"}, Imports: []string{archtest.RoutesWorkspacesPackage}},
		{ImportPath: archtest.RoutesWorkspacesPackage, Name: "workspaces", GoFiles: []string{"a.go"}, Imports: []string{archtest.RoutesSessionsPackage}},
	}
	if got := s.rule7.Check(seeded); len(got) != 2 {
		return fmt.Errorf("rule 7 over a seeded two-way cross-import reported %q, want 2 violations", got)
	}
	return nil
}

func (s *warState) tableEqualsGolden(rel string) error {
	want, err := os.ReadFile(filepath.Join(s.modRoot, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("golden fixture: %w", err)
	}
	s.root = s.newRoot()
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return warOwner{}, true }})
	f := warMust(s.root.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, workspaces.Routes(workspaces.Deps{})...)
		return err
	}))
	s.t.Cleanup(f.Dispose)
	s.must(f.Wait())
	var b strings.Builder
	for _, in := range routes.List() {
		from := make([]string, 0)
		for _, f := range in.Access.From() {
			from = append(from, f.Kind().String()+":"+f.Param())
		}
		fmt.Fprintf(&b, "%s %s %s kind=%s access=%s(%s) activation=%d params=%s", in.Name, in.Method, in.Pattern,
			in.Kind, in.Access.Kind(), strings.Join(from, ","), in.Activation, strings.Join(in.Params, ","))
		if workspaces.OwnerOnly(in.Name) {
			b.WriteString(" guard=owner")
		}
		b.WriteString("\n")
	}
	norm := strings.ReplaceAll(string(want), "\r\n", "\n")
	if b.String() != norm {
		return fmt.Errorf("registered table differs from %s:\n--- got\n%s--- want\n%s", rel, b.String(), norm)
	}
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_workspace_archive_and_interaction_routes(ctx *godog.ScenarioContext) {
	var s *warState
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if warOuterT == nil {
			return c, errors.New("no outer *testing.T; run through TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_workspace_archive_and_interaction_routes")
		}
		s = &warState{t: &warTB{TB: warOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s == nil {
			return c, err
		}
		if ferr := s.t.finish(); ferr != nil && err == nil {
			return c, ferr
		}
		return c, err
	})

	step := func(expr string, f any) { ctx.Step(expr, f) }
	g0 := func(f func() error) func() error { return func() error { return warGuard(f) } }
	g1 := func(f func(string) error) func(string) error {
		return func(a string) error { return warGuard(func() error { return f(a) }) }
	}

	step(`^a host on loopback over a SQLite store in a temp home with session "([^"]*)" running a replay turn$`, g1(func(a string) error { return s.runningReplayTurn(a) }))
	step(`^"([^"]+)" is sent$`, g1(func(a string) error { return s.send(a) }))
	step(`^"([^"]+)" is sent with stop=1$`, g1(func(a string) error { return s.sendStop(a) }))
	step(`^it answers 409 naming the running turn$`, g0(func() error { return s.conflictNamingTurn() }))
	step(`^it answers (\d+)$`, func(n int) error { return warGuard(func() error { return s.answers(n) }) })
	step(`^session "([^"]*)" is not archived$`, g1(func(a string) error { return s.archiveIs(a, workspace.ArchiveNone) }))
	step(`^session "([^"]*)" reads archived$`, g1(func(a string) error { return s.archiveIs(a, workspace.ArchiveArchived) }))
	step(`^the replay turn of session "([^"]*)" ends cancelled$`, g1(func(a string) error { return s.turnCancelled(a) }))

	step(`^a fake human\.Registry whose item "([^"]*)" is already answered$`, g1(func(a string) error { return s.settledRegistry(a) }))
	step(`^"([^"]+)" is driven with a valid token$`, g1(func(a string) error { return s.driveWithToken(a) }))
	step(`^Answer was called (\d+) times$`, func(n int) error { return warGuard(func() error { return s.answerCalls(n) }) })

	step(`^a live session "([^"]*)" with one directory grant persisted in a temp home$`, g1(func(a string) error { return s.liveSessionWithGrant(a) }))
	step(`^"([^"]+)" is sent for that grant$`, g1(func(a string) error { return s.revoke(a) }))
	step(`^"([^"]+)" follows$`, g1(func(a string) error { return s.follows(a) }))
	step(`^the grant list is empty$`, g0(func() error { return s.grantListEmpty() }))
	step(`^the store records the grant ended with reason "([^"]*)" by the owner$`, g1(func(a string) error { return s.grantEnded(a) }))

	step(`^the harness module tree$`, g0(func() error { return s.moduleTree() }))
	step(`^archtest rule 7 runs$`, g0(func() error { return s.rule7Runs() }))
	step(`^neither route package imports the other$`, g0(func() error { return s.noCrossImport() }))
	step(`^rule 7 reports a seeded cross-import between the route packages$`, g0(func() error { return s.seededCrossImport() }))
	step(`^the registered workspaces table equals the committed "([^"]*)"$`, g1(func(a string) error { return s.tableEqualsGolden(a) }))
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_workspace_archive_and_interaction_routes(t *testing.T) {
	warOuterT = t
	t.Cleanup(func() { warOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_workspace_archive_and_interaction_routes,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_workspace_archive_and_interaction_routes.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
