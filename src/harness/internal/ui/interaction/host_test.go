package interaction_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

var bg = context.Background()

type ownerPeer struct{}

func (ownerPeer) ID() string                  { return "p1" }
func (ownerPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (ownerPeer) Context() context.Context    { return bg }
func (ownerPeer) FormToken() string           { return "form-p1" }

// counting is the human registry, counting the answers that settled an item.
type counting struct {
	human.Registry
	settled atomic.Int32
}

func (c *counting) Answer(ctx context.Context, by human.Actor, id human.ID, a human.Answer) error {
	err := c.Registry.Answer(ctx, by, id, a)
	if err == nil {
		c.settled.Add(1)
	}
	return err
}

func (c *counting) Settled(id human.ID) bool {
	s, ok := c.Registry.(workspaces.Settler)
	return ok && s.Settled(id)
}

func (c *counting) Root(ref agent.Ref) (agent.Ref, bool) {
	r, ok := c.Registry.(interface {
		Root(agent.Ref) (agent.Ref, bool)
	})
	if !ok {
		return agent.Ref{}, false
	}
	return r.Root(ref)
}

// stubAgent is a live agent over the real session of its id. Each prompt it is
// sent asks approval of a write under the host's directory, the prompt's id as
// the call's, as a model turn writing there would.
type stubAgent struct {
	ref agent.Ref
	h   session.Handle
	sc  *scope.Scope
	in  *agent.Inbox
	on  func(agent.Ref, approval.Log, string)
}

func (a *stubAgent) Ref() agent.Ref               { return a.ref }
func (a *stubAgent) Session() session.ReadSession { return a.h }
func (a *stubAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *stubAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *stubAgent) OwnScope() *scope.Scope       { return a.sc }
func (a *stubAgent) Status() agent.Status         { return agent.StatusIdle }
func (a *stubAgent) State() agent.State           { return agent.StateLive }

// Inbox is the agent's inbox over its session, where a late answer is queued.
func (a *stubAgent) Inbox() *agent.Inbox { return a.in }
func (a *stubAgent) Close(ctx context.Context) error {
	_ = a.sc.Close()
	return a.h.Close(ctx)
}

func (a *stubAgent) Send(_ context.Context, _ agent.List, m agent.InboxMessage) (agent.Receipt, error) {
	a.on(a.ref, a.h, m.ID)
	return agent.Receipt{MessageID: m.ID}, nil
}

// host is one in-test host over the sqlite store at its path: listen on
// 127.0.0.1:0 admitting every request as the owner, access, web, host.stream
// with ui.transcript as its renderer, the conversation commands with the
// session routes (session.prompt resumes a stored session), the workspaces
// routes, the human registry, the approval service with its grant table bound
// to the agent lifecycle, ui.interaction, ui.interaction.grants and
// ui.interaction.questions. Its agents
// are bound to the ui channel, or Via the agent via names for their session.
type host struct {
	root     *cordis.Context
	st       *sqlite.Store
	path     string
	origin   string
	hub      stream.Hub
	reg      *counting
	approval *approval.Service
	grants   *approval.Grants
	sessions session.Service
	agents   agent.Registry
	dir      string
	via      map[session.ID]agent.Ref
	decided  chan approval.Decision
	// handles are the agents live created; flushFails fails the next inbox
	// flushes, and armRead sets readErr to errArmed at the next one; readErr,
	// when set, fails every session read (session.Service.OpenRead, and Read
	// of a session Get finds) the routes and streams make.
	handles    map[session.ID]agent.Handle
	flushFails atomic.Int32
	armRead    atomic.Bool
	readErr    atomic.Pointer[error]
}

var errArmed = errors.New("log unreadable after the flush")

// flakyInbox is an inbox log whose flush fails while h.flushFails is above 0.
type flakyInbox struct {
	session.Handle
	h *host
}

func (f flakyInbox) Flush(ctx context.Context) (event.Offset, error) {
	if f.h.armRead.Swap(false) {
		f.h.readErr.Store(&errArmed)
	}
	if f.h.flushFails.Add(-1) >= 0 {
		return 0, errors.New("flush failed")
	}
	f.h.flushFails.Store(0)
	return f.Handle.Flush(ctx)
}

// readFaults is the sessions whose reads fail with h.readErr when it is set.
type readFaults struct {
	session.Service
	h *host
}

func (r readFaults) OpenRead(ctx context.Context, id session.ID) (session.ReadSession, func(), error) {
	if err := r.h.readErr.Load(); err != nil {
		return nil, nil, *err
	}
	return r.Service.OpenRead(ctx, id)
}

func (r readFaults) Get(id session.ID) (session.Session, bool) {
	s, ok := r.Service.Get(id)
	if !ok {
		return nil, false
	}
	return faultySession{Session: s, h: r.h}, true
}

// faultySession is a live session whose Read fails with h.readErr when it is set.
type faultySession struct {
	session.Session
	h *host
}

func (f faultySession) Read(ctx context.Context, from session.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error) {
	if err := f.h.readErr.Load(); err != nil {
		return nil, *err
	}
	return f.Session.Read(ctx, from, limit, opts...)
}

func start(t *testing.T, path, dir string) *host {
	t.Helper()
	st, err := sqlite.Open(bg, path, sqlite.WithFollowInterval(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	h := &host{root: r, st: st, path: path, reg: &counting{Registry: human.New()}, grants: approval.NewGrants(), dir: dir,
		via: map[session.ID]agent.Ref{}, decided: make(chan approval.Decision, 16), handles: map[session.ID]agent.Handle{}}
	t.Cleanup(h.stop)
	h.sessions = session.NewService(r, st, session.Config{})
	h.approval = approval.New(approval.Config{Registry: h.reg, Grants: h.grants})
	h.agents = agent.NewRegistry(r)
	tab := scope.NewTable(r)
	if _, err := h.agents.SetFactory(r, agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		open := h.sessions.Create
		if o.Resume {
			open = func(ctx context.Context, owner *cordis.Context, _ session.CreateOptions) (session.Handle, error) {
				s, _, err := h.sessions.Open(ctx, owner, o.Session, session.OpenOptions{})
				return s, err
			}
		}
		s, err := open(bg, owner, session.CreateOptions{Header: session.Header{ID: string(o.Session)}})
		if err != nil {
			return nil, err
		}
		sc, err := tab.New(owner, ref.String())
		if err != nil {
			return nil, err
		}
		b := human.Binding{Channel: interaction.Channel}
		if p, ok := h.via[o.Session]; ok {
			b = human.Binding{Via: p}
		}
		if _, err := h.reg.Bind(sc.Ctx(), ref, b); err != nil {
			return nil, err
		}
		in, err := agent.OpenInbox(bg, flakyInbox{Handle: s, h: h})
		if err != nil {
			return nil, err
		}
		return &stubAgent{ref: ref, h: s, sc: sc, in: in, on: func(ref agent.Ref, log approval.Log, call string) {
			go func() { h.decided <- <-h.ask(ref, log, call, h.dir) }()
		}}, nil
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := h.grants.Bind(r, h.sessions); err != nil {
		t.Fatal(err)
	}
	apply := func(name string, body func(*cordis.Context) error, inject ...string) {
		t.Helper()
		f, err := r.Apply(name, body, inject...)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	use := func(c *cordis.Component, config any) {
		t.Helper()
		f, err := r.Use(c, config)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatalf("%s: %v", c.Name(), err)
		}
	}
	presets, err := agentpreset.New(r, agentpreset.Options{Scopes: tab, Version: "test",
		Catalogue: must(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))})
	if err != nil {
		t.Fatal(err)
	}
	cmds, err := conversation.New(conversation.Options{Owner: r, Agents: h.agents, Sessions: h.sessions, Store: st, Presets: presets})
	if err != nil {
		t.Fatal(err)
	}
	apply("services", func(ctx *cordis.Context) error {
		for _, p := range []func() error{
			func() error { _, err := session.StoreKey.Provide(ctx, st); return err },
			func() error {
				_, err := session.Key.Provide(ctx, session.Service(readFaults{Service: h.sessions, h: h}))
				return err
			},
			func() error { _, err := agent.Agents.Provide(ctx, h.agents); return err },
			func() error { _, err := human.Key.Provide(ctx, human.Registry(h.reg)); return err },
			func() error { _, err := approval.Key.Provide(ctx, h.approval); return err },
			func() error { _, err := conversation.Key.Provide(ctx, cmds); return err },
		} {
			if err := p(); err != nil {
				return err
			}
		}
		return nil
	})
	use(listen.Component, listen.Config{Port: new(uint16(0))})
	apply("fake auth", func(ctx *cordis.Context) error {
		_, err := listen.Authenticate.On(ctx, func(*cordis.Context, *listen.Credentials) (listen.Peer, bool, error) {
			return ownerPeer{}, true, nil
		})
		return err
	})
	use(access.Component, cordis.None{})
	use(web.Component, web.Config{})
	use(stream.Component, stream.Config{})
	use(shell.Component, cordis.None{})
	use(transcript.Component, transcript.Config{})
	use(sessions.Component, sessions.Config{})
	use(workspaces.Component, workspaces.Config{})
	use(interaction.Component, cordis.None{})
	use(interaction.GrantsComponent, cordis.None{})
	use(interaction.QuestionsComponent, cordis.None{})
	apply("get", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		h.origin = l.Origin()
		h.hub, err = stream.Key.Get(ctx)
		return err
	}, listen.Key.Name(), stream.Key.Name())
	return h
}

func (h *host) stop() {
	if h.root == nil {
		return
	}
	h.root.Dispose()
	_ = h.st.Close(bg)
	h.root = nil
}

// live is the agent of sid, created and bound by the factory.
func (h *host) live(t *testing.T, sid session.ID) (agent.Ref, session.Session) {
	t.Helper()
	hd, err := h.agents.Create(h.root, agent.CreateOptions{Session: sid})
	if err != nil {
		t.Fatal(err)
	}
	h.handles[sid] = hd
	a, ok := h.agents.Get(sid)
	if !ok {
		t.Fatalf("no live agent of %s", sid)
	}
	s, ok := h.sessions.Get(sid)
	if !ok {
		t.Fatalf("no live session %s", sid)
	}
	return a.Ref(), s
}

// prompt posts session.prompt to sid with request id rid; the agent asks
// approval of a write under the host's directory, call rid.
func (h *host) prompt(t *testing.T, sid session.ID, rid string) {
	t.Helper()
	if status, body := h.do(t, http.MethodPost, "/sessions/"+string(sid)+"/prompt", url.Values{"requestId": {rid}, "text": {"write it"}}); status != http.StatusOK {
		t.Fatalf("session.prompt %s: %d %s", sid, status, body)
	}
}

// decision is the next decision of a prompted write.
func (h *host) decision(t *testing.T) approval.Decision {
	t.Helper()
	select {
	case d := <-h.decided:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("no decision within 10s")
	}
	return approval.Decision{}
}

// revoke sends the strip's revoke as the browser does: DELETE with the form
// token in its X-DSH-Token header (hx-headers).
func (h *host) revoke(t *testing.T, path string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, h.origin+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(web.HeaderToken, ownerPeer{}.FormToken())
	req.Header.Set("Origin", h.origin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ask requests approval of a write under dir, decided on the returned channel.
func (h *host) ask(ref agent.Ref, log approval.Log, call, dir string) <-chan approval.Decision {
	out := make(chan approval.Decision, 1)
	go func() {
		d, err := h.approval.Request(bg, log, approval.Request{Agent: ref, Tool: "write", Call: call, Origin: "model", Reason: "writes",
			Subject: &approval.Subject{Kind: approval.ScopeDirectory, Path: dir}})
		if err != nil {
			d.Detail = err.Error()
		}
		out <- d
	}()
	return out
}

func (h *host) do(t *testing.T, method, path string, fields url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if method != http.MethodGet {
		if fields == nil {
			fields = url.Values{}
		}
		fields.Set(web.TokenField, ownerPeer{}.FormToken())
		body = strings.NewReader(fields.Encode())
	}
	req, err := http.NewRequest(method, h.origin+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", h.origin)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// tab is one browser tab's open event stream: its events' names and data.
type tab chan [2]string

func (h *host) tab(t *testing.T, path string) tab {
	t.Helper()
	tb, _ := h.open(t, path, h.hub.NewTab(access.OwnerPrincipal()).ID())
	return tb
}

// open is a stream of the tab id at path, as the page opens it again on a
// reconnect, and the func that drops it.
func (h *host) open(t *testing.T, path, id string) (tab, func()) {
	t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	req, err := http.NewRequest(http.MethodGet, h.origin+path+sep+"tab="+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(c.CloseIdleConnections)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s: %d %s", path, resp.StatusCode, b)
	}
	out := make(tab, 1024)
	go func() {
		defer close(out)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		var name string
		var data []string
		for sc.Scan() {
			switch line := sc.Text(); {
			case line == "":
				if name != "" {
					out <- [2]string{name, strings.Join(data, "\n")}
				}
				name, data = "", nil
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = append(data, strings.TrimPrefix(line, "data: "))
			}
		}
	}()
	return out, func() { resp.Body.Close(); c.CloseIdleConnections() }
}

// await is the data of the tab's next event named name holding every frag.
func (tb tab) await(t *testing.T, name string, frags ...string) string {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-tb:
			if !ok {
				t.Fatalf("the stream ended before a %s event with %q", name, frags)
			}
			if ev[0] == name && containsAll(ev[1], frags) {
				return ev[1]
			}
		case <-deadline:
			t.Fatalf("no %s event with %q within 10s", name, frags)
		}
	}
}

// awaitBoth waits for an event matching a and one matching b, in either order,
// and is their data; each is an event name followed by the fragments its data
// holds.
func (tb tab) awaitBoth(t *testing.T, a, b []string) (string, string) {
	t.Helper()
	want, got := [][]string{a, b}, map[int]string{}
	deadline := time.After(10 * time.Second)
	for len(got) < len(want) {
		select {
		case ev, ok := <-tb:
			if !ok {
				t.Fatalf("the stream ended before %q", want)
			}
			for i, w := range want {
				if _, done := got[i]; !done && ev[0] == w[0] && containsAll(ev[1], w[1:]) {
					got[i] = ev[1]
					break
				}
			}
		case <-deadline:
			t.Fatalf("no events %q within 10s (got %d)", want, len(got))
		}
	}
	return got[0], got[1]
}

func containsAll(s string, frags []string) bool {
	for _, f := range frags {
		if !strings.Contains(s, f) {
			return false
		}
	}
	return true
}

var iidAttr = regexp.MustCompile(`data-iid="([^"]+)"`)

func workDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "w", "a")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func homeDB(t *testing.T) string {
	t.Helper()
	home := temphome.Dir(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, "dsh.db")
}
