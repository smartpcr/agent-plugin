package interaction_test

import (
	"bufio"
	"context"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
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

// stubAgent is a live agent over the real session of its id.
type stubAgent struct {
	ref agent.Ref
	h   session.Handle
	sc  *scope.Scope
}

func (a *stubAgent) Ref() agent.Ref               { return a.ref }
func (a *stubAgent) Session() session.ReadSession { return a.h }
func (a *stubAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *stubAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *stubAgent) Status() agent.Status         { return agent.StatusIdle }
func (a *stubAgent) State() agent.State           { return agent.StateLive }
func (a *stubAgent) Close(ctx context.Context) error {
	_ = a.sc.Close()
	return a.h.Close(ctx)
}

// host is one in-test host over the sqlite store at its path: listen on
// 127.0.0.1:0 admitting every request as the owner, access, web, host.stream,
// the workspaces routes, the human registry, the approval service with its
// grant table bound to the agent lifecycle, and ui.interaction.
type host struct {
	root     *cordis.Context
	st       *sqlite.Store
	origin   string
	hub      stream.Hub
	reg      *counting
	approval *approval.Service
	grants   *approval.Grants
	sessions session.Service
	agents   agent.Registry
}

func start(t *testing.T, path string) *host {
	t.Helper()
	st, err := sqlite.Open(bg, path, sqlite.WithFollowInterval(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	h := &host{root: r, st: st, reg: &counting{Registry: human.New()}, grants: approval.NewGrants()}
	t.Cleanup(h.stop)
	h.sessions = session.NewService(r, st, session.Config{})
	h.approval = approval.New(approval.Config{Registry: h.reg, Grants: h.grants})
	h.agents = agent.NewRegistry(r)
	tab := scope.NewTable(r)
	if _, err := h.agents.SetFactory(r, agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		s, _, err := h.sessions.Open(bg, owner, o.Session, session.OpenOptions{})
		if err != nil {
			s, err = h.sessions.Create(bg, owner, session.CreateOptions{Header: session.Header{ID: string(o.Session)}})
		}
		if err != nil {
			return nil, err
		}
		sc, err := tab.New(owner, ref.String())
		if err != nil {
			return nil, err
		}
		return &stubAgent{ref: ref, h: s, sc: sc}, nil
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
	apply("services", func(ctx *cordis.Context) error {
		for _, p := range []func() error{
			func() error { _, err := session.StoreKey.Provide(ctx, st); return err },
			func() error { _, err := session.Key.Provide(ctx, h.sessions); return err },
			func() error { _, err := agent.Agents.Provide(ctx, h.agents); return err },
			func() error { _, err := human.Key.Provide(ctx, human.Registry(h.reg)); return err },
			func() error { _, err := approval.Key.Provide(ctx, h.approval); return err },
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
	use(workspaces.Component, workspaces.Config{})
	use(interaction.Component, cordis.None{})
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

// live is the agent of sid, created (or resumed) and bound to the ui channel.
func (h *host) live(t *testing.T, sid session.ID) (agent.Ref, session.Session) {
	t.Helper()
	if _, err := h.agents.Create(h.root, agent.CreateOptions{Session: sid}); err != nil {
		t.Fatal(err)
	}
	a, ok := h.agents.Get(sid)
	if !ok {
		t.Fatalf("no live agent of %s", sid)
	}
	if _, err := h.reg.Bind(h.root, a.Ref(), human.Binding{Channel: interaction.Channel}); err != nil {
		t.Fatal(err)
	}
	s, ok := h.sessions.Get(sid)
	if !ok {
		t.Fatalf("no live session %s", sid)
	}
	return a.Ref(), s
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
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	req, err := http.NewRequest(http.MethodGet, h.origin+path+sep+"tab="+h.hub.NewTab(access.OwnerPrincipal()).ID(), nil)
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
	return out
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
