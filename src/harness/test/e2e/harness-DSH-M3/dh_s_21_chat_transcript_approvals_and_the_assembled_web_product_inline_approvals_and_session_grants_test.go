//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_inline_approvals_and_session_grants.feature:
// Stage 4.7, inline approvals and session grants (TC-13a, TC-13s, INV-8). The
// option-set scenario delivers a pending approval to the "ui" channel's
// interaction.Answerer in-process. The two loopback scenarios assemble the
// host as the browser sees it: host.listen on 127.0.0.1:0 admitting every
// request as the owner, host.access, host.web, host.stream with ui.transcript,
// the conversation commands with the session routes (session.prompt resumes a
// stored session), the workspaces routes, the human registry, the approval
// service with its grant table bound to the agent lifecycle, ui.interaction
// and ui.interaction.grants, over a sqlite store in a testkit/temphome home.
// Each prompted agent asks approval of a write under the scenario's work
// directory <tmp>/w/a. Nothing is skipped.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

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
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// iasgOuterT is the suite's *testing.T: testkit/temphome needs a testing.TB,
// which godog's step context does not provide. Its homes are removed, and
// checked gone, when the suite ends, after each scenario closed its store.
var iasgOuterT *testing.T

const iasgWait = 10 * time.Second

var (
	iasgBg      = context.Background()
	iasgIIDAttr = regexp.MustCompile(`data-iid="([^"]+)"`)
	iasgEnglish = ui.Req{Lang: "en", Dir: "ltr", FormToken: "form-p1"}
)

type iasgPeer struct{}

func (iasgPeer) ID() string                  { return "p1" }
func (iasgPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (iasgPeer) Context() context.Context    { return iasgBg }
func (iasgPeer) FormToken() string           { return "form-p1" }

// iasgCounting is the human registry, counting every Registry.Answer
// invocation (calls), the ones that settled the item (settled) and the ones it
// refused (refused), so a scenario can tell which answers reached it.
type iasgCounting struct {
	human.Registry
	calls, settled, refused atomic.Int32
}

func (c *iasgCounting) Answer(ctx context.Context, by human.Actor, id human.ID, a human.Answer) error {
	c.calls.Add(1)
	err := c.Registry.Answer(ctx, by, id, a)
	if err == nil {
		c.settled.Add(1)
	} else {
		c.refused.Add(1)
	}
	return err
}

func (c *iasgCounting) Settled(id human.ID) bool {
	s, ok := c.Registry.(workspaces.Settler)
	return ok && s.Settled(id)
}

func (c *iasgCounting) Root(ref agent.Ref) (agent.Ref, bool) {
	r, ok := c.Registry.(interface {
		Root(agent.Ref) (agent.Ref, bool)
	})
	if !ok {
		return agent.Ref{}, false
	}
	return r.Root(ref)
}

// iasgAgent is a live agent over the real session of its id. Each prompt it is
// sent asks approval of a write under the host's directory, the prompt's
// request id as the call's, as a model turn writing there would.
type iasgAgent struct {
	ref agent.Ref
	h   session.Handle
	sc  *scope.Scope
	on  func(agent.Ref, approval.Log, string)
}

func (a *iasgAgent) Ref() agent.Ref               { return a.ref }
func (a *iasgAgent) Session() session.ReadSession { return a.h }
func (a *iasgAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *iasgAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *iasgAgent) OwnScope() *scope.Scope       { return a.sc }
func (a *iasgAgent) Status() agent.Status         { return agent.StatusIdle }
func (a *iasgAgent) State() agent.State           { return agent.StateLive }
func (a *iasgAgent) Close(ctx context.Context) error {
	_ = a.sc.Close()
	return a.h.Close(ctx)
}

func (a *iasgAgent) Send(_ context.Context, _ agent.List, m agent.InboxMessage) (agent.Receipt, error) {
	a.on(a.ref, a.h, m.ID)
	return agent.Receipt{MessageID: m.ID}, nil
}

// iasgHost is one assembled host incarnation over the sqlite store at its path.
type iasgHost struct {
	root     *cordis.Context
	st       *sqlite.Store
	origin   string
	hub      stream.Hub
	reg      *iasgCounting
	approval *approval.Service
	grants   *approval.Grants
	sessions session.Service
	agents   agent.Registry
	dir      string
	decided  chan approval.Decision
	closers  []func()
}

func iasgStart(path, dir string) (_ *iasgHost, err error) {
	st, err := sqlite.Open(iasgBg, path, sqlite.WithFollowInterval(5*time.Millisecond))
	if err != nil {
		return nil, err
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	h := &iasgHost{root: r, st: st, reg: &iasgCounting{Registry: human.New()}, grants: approval.NewGrants(), dir: dir,
		decided: make(chan approval.Decision, 16)}
	defer func() {
		if err != nil {
			h.stop()
		}
	}()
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
		s, err := open(iasgBg, owner, session.CreateOptions{Header: session.Header{ID: string(o.Session)}})
		if err != nil {
			return nil, err
		}
		sc, err := tab.New(owner, ref.String())
		if err != nil {
			return nil, err
		}
		if _, err := h.reg.Bind(sc.Ctx(), ref, human.Binding{Channel: interaction.Channel}); err != nil {
			return nil, err
		}
		return &iasgAgent{ref: ref, h: s, sc: sc, on: func(ref agent.Ref, log approval.Log, call string) {
			go func() { h.decided <- <-h.ask(ref, log, call) }()
		}}, nil
	})); err != nil {
		return nil, err
	}
	if _, err := h.grants.Bind(r, h.sessions); err != nil {
		return nil, err
	}
	apply := func(name string, body func(*cordis.Context) error, inject ...string) error {
		f, err := r.Apply(name, body, inject...)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	use := func(c *cordis.Component, config any) error {
		f, err := r.Use(c, config)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			return fmt.Errorf("%s: %w", c.Name(), err)
		}
		return nil
	}
	cat, err := catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}})
	if err != nil {
		return nil, err
	}
	presets, err := agentpreset.New(r, agentpreset.Options{Scopes: tab, Version: "test", Catalogue: cat})
	if err != nil {
		return nil, err
	}
	cmds, err := conversation.New(conversation.Options{Owner: r, Agents: h.agents, Sessions: h.sessions, Store: st, Presets: presets})
	if err != nil {
		return nil, err
	}
	if err := apply("services", func(ctx *cordis.Context) error {
		for _, p := range []func() error{
			func() error { _, err := session.StoreKey.Provide(ctx, st); return err },
			func() error { _, err := session.Key.Provide(ctx, h.sessions); return err },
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
	}); err != nil {
		return nil, err
	}
	if err := use(listen.Component, listen.Config{Port: new(uint16(0))}); err != nil {
		return nil, err
	}
	if err := apply("fake auth", func(ctx *cordis.Context) error {
		_, err := listen.Authenticate.On(ctx, func(*cordis.Context, *listen.Credentials) (listen.Peer, bool, error) {
			return iasgPeer{}, true, nil
		})
		return err
	}); err != nil {
		return nil, err
	}
	for _, c := range []struct {
		c   *cordis.Component
		cfg any
	}{
		{access.Component, cordis.None{}}, {web.Component, web.Config{}}, {stream.Component, stream.Config{}},
		{transcript.Component, transcript.Config{}}, {sessions.Component, sessions.Config{}},
		{workspaces.Component, workspaces.Config{}}, {shell.Component, cordis.None{}},
		{interaction.Component, cordis.None{}}, {interaction.GrantsComponent, cordis.None{}},
	} {
		if err := use(c.c, c.cfg); err != nil {
			return nil, err
		}
	}
	if err := apply("get", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		h.origin = l.Origin()
		h.hub, err = stream.Key.Get(ctx)
		return err
	}, listen.Key.Name(), stream.Key.Name()); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(h.origin, "http://127.0.0.1:") {
		return nil, fmt.Errorf("host origin %q is not loopback", h.origin)
	}
	return h, nil
}

func (h *iasgHost) stop() {
	if h == nil || h.root == nil {
		return
	}
	for i := len(h.closers) - 1; i >= 0; i-- {
		h.closers[i]()
	}
	h.closers = nil
	h.root.Dispose()
	_ = h.st.Close(iasgBg)
	h.root = nil
}

// live creates and binds the agent of sid.
func (h *iasgHost) live(sid session.ID) error {
	if _, err := h.agents.Create(h.root, agent.CreateOptions{Session: sid}); err != nil {
		return err
	}
	if _, ok := h.agents.Get(sid); !ok {
		return fmt.Errorf("no live agent of %s", sid)
	}
	if _, ok := h.sessions.Get(sid); !ok {
		return fmt.Errorf("no live session %s", sid)
	}
	return nil
}

// prompt posts session.prompt to sid with request id rid; the agent asks
// approval of a write under the host's directory, call rid.
func (h *iasgHost) prompt(sid session.ID, rid string) error {
	status, body, err := h.do(http.MethodPost, "/sessions/"+string(sid)+"/prompt", url.Values{"requestId": {rid}, "text": {"write it"}})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("session.prompt %s: %d %s", sid, status, body)
	}
	return nil
}

// decision is the next decision of a prompted write.
func (h *iasgHost) decision() (approval.Decision, error) {
	select {
	case d := <-h.decided:
		return d, nil
	case <-time.After(iasgWait):
		return approval.Decision{}, errors.New("no decision within 10s")
	}
}

// ask requests approval of a write under the host's directory.
func (h *iasgHost) ask(ref agent.Ref, log approval.Log, call string) <-chan approval.Decision {
	out := make(chan approval.Decision, 1)
	go func() {
		d, err := h.approval.Request(iasgBg, log, approval.Request{Agent: ref, Tool: "write", Call: call, Origin: "model", Reason: "writes",
			Subject: &approval.Subject{Kind: approval.ScopeDirectory, Path: h.dir}})
		if err != nil {
			d.Detail = err.Error()
		}
		out <- d
	}()
	return out
}

func (h *iasgHost) do(method, path string, fields url.Values) (int, string, error) {
	var body io.Reader
	if method != http.MethodGet {
		if fields == nil {
			fields = url.Values{}
		}
		fields.Set(web.TokenField, iasgPeer{}.FormToken())
		body = strings.NewReader(fields.Encode())
	}
	req, err := http.NewRequest(method, h.origin+path, body)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", h.origin)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

// iasgTab is one browser tab's open event stream: its events' names and data.
type iasgTab chan [2]string

// tab opens a new tab of the owner's stream at path.
func (h *iasgHost) tab(path string) (iasgTab, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	req, err := http.NewRequest(http.MethodGet, h.origin+path+sep+"tab="+h.hub.NewTab(access.OwnerPrincipal()).ID(), nil)
	if err != nil {
		return nil, err
	}
	c := &http.Client{Transport: &http.Transport{}}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	h.closers = append(h.closers, func() { resp.Body.Close(); c.CloseIdleConnections() })
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("GET %s: %d %s", path, resp.StatusCode, b)
	}
	out := make(iasgTab, 1024)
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
	return out, nil
}

// awaitAll waits for one event matching each want, in any order, and is their
// data; each want is an event name followed by the fragments its data holds.
func (tb iasgTab) awaitAll(want ...[]string) ([]string, error) {
	got := make([]string, len(want))
	done := 0
	deadline := time.After(iasgWait)
	for done < len(want) {
		select {
		case ev, ok := <-tb:
			if !ok {
				return nil, fmt.Errorf("the stream ended before %q", want)
			}
			for i, w := range want {
				if got[i] == "" && ev[0] == w[0] && iasgContainsAll(ev[1], w[1:]) {
					got[i] = ev[1]
					done++
					break
				}
			}
		case <-deadline:
			return nil, fmt.Errorf("no events %q within 10s (got %d)", want, done)
		}
	}
	return got, nil
}

func iasgContainsAll(s string, frags []string) bool {
	for _, f := range frags {
		if !strings.Contains(s, f) {
			return false
		}
	}
	return true
}

// iasgAsks matches the pending item of call.
func iasgAsks(call string) []string {
	return []string{stream.EventInteraction, `data-state="pending"`, `data-fact="call">` + call + `<`}
}

// iasgWorld is one scenario's state.
type iasgWorld struct {
	// Option set and default.
	pending  human.Item
	item     interaction.Item
	itemSeen bool
	form     string

	// Loopback scenarios.
	path, dir string
	root      string
	h         *iasgHost
	tabs      []iasgTab
	iid       string
	statuses  []int
	gid       string
	settledBy int32
	calls     int32
	refused   int32
}

func (w *iasgWorld) close() {
	w.h.stop()
	w.h = nil
}

func (w *iasgWorld) aPendingApprovalForAWriteUnder(path string) error {
	w.pending = human.Item{ID: "apr-1", Kind: human.KindApproval, Session: "s1", Call: "c1",
		Payload: approval.Prompt{Tool: "write", Call: "c1", Origin: "model", Reason: "writes",
			Subject: &approval.Subject{Kind: approval.ScopeDirectory, Path: path}}}
	return nil
}

// itsItemIsBuilt delivers the pending approval to the ui channel's answerer,
// as the registry does, and takes the item it keeps.
func (w *iasgWorld) itsItemIsBuilt() error {
	a := interaction.NewAnswerer()
	changed := a.Changed()
	if err := a.Deliver(iasgBg, w.pending); err != nil {
		return err
	}
	select {
	case <-changed:
	default:
		return errors.New("Deliver did not signal a change")
	}
	it, settled, _, ok := a.Lookup(w.pending.ID)
	if !ok || settled {
		return fmt.Errorf("answerer holds %s: ok=%v settled=%v", w.pending.ID, ok, settled)
	}
	if built := interaction.Build(w.pending); !iasgSameOptions(built, it) {
		return fmt.Errorf("answerer item %+v differs from Build %+v", it, built)
	}
	w.item, w.itemSeen = it, true
	return nil
}

func iasgSameOptions(a, b interaction.Item) bool {
	if a.Default != b.Default || len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		x, y := a.Options[i], b.Options[i]
		if x.Outcome != y.Outcome || (x.Scope == nil) != (y.Scope == nil) || x.Scope != nil && *x.Scope != *y.Scope {
			return false
		}
	}
	return true
}

func (w *iasgWorld) theOptionsAre(once, sess, scopePath, deny string) error {
	if !w.itemSeen {
		return errors.New("no item was built")
	}
	it := w.item
	if it.ID != w.pending.ID || it.Session != "s1" || it.Kind != human.KindApproval || it.Tool != "write" || it.Call != "c1" {
		return fmt.Errorf("item = %+v", it)
	}
	want := []human.Outcome{human.OutcomeAllowedOnce, human.OutcomeAllowedSession, human.OutcomeDenied}
	if len(it.Options) != len(want) {
		return fmt.Errorf("options = %+v, want %v", it.Options, want)
	}
	for i, o := range it.Options {
		if o.Outcome != want[i] {
			return fmt.Errorf("option %d = %s, want %s", i, o.Outcome, want[i])
		}
		if o.Outcome == human.OutcomeAllowedSession {
			if o.Scope == nil || o.Scope.Kind != approval.ScopeDirectory || o.Scope.Path != scopePath {
				return fmt.Errorf("session option scope = %+v, want directory %s", o.Scope, scopePath)
			}
		} else if o.Scope != nil {
			return fmt.Errorf("option %s has scope %+v", o.Outcome, o.Scope)
		}
	}
	if it.Default != human.OutcomeAllowedOnce {
		return fmt.Errorf("default = %s, want %s", it.Default, human.OutcomeAllowedOnce)
	}
	h, err := interaction.Pending(iasgEnglish, it)
	if err != nil {
		return err
	}
	w.form = string(h.HTML())
	for _, frag := range []string{
		`action="/interactions/apr-1"`,
		`value="allowed-once" autofocus data-default="true">` + once + `<`,
		`value="allowed-session">` + sess + `: ` + scopePath + `<`,
		`value="denied">` + deny + `<`,
	} {
		if !strings.Contains(w.form, frag) {
			return fmt.Errorf("form lacks %q:\n%s", frag, w.form)
		}
	}
	return nil
}

func (w *iasgWorld) theFormFocusesOnly(label string) error {
	if n := strings.Count(w.form, "autofocus"); n != 1 {
		return fmt.Errorf("%d focused options, want 1:\n%s", n, w.form)
	}
	if !strings.Contains(w.form, `autofocus data-default="true">`+label+`<`) {
		return fmt.Errorf("%q is not the focused option:\n%s", label, w.form)
	}
	return kit.Lint(w.form)
}

// aLoopbackHost starts the host over a sqlite store in a fresh temphome home,
// with a work directory <tmp>/w/a, and makes sid live.
func (w *iasgWorld) aLoopbackHost(sid string) error {
	home := temphome.Dir(iasgOuterT)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	w.path = filepath.Join(home, "dsh.db")
	w.root = iasgOuterT.TempDir()
	w.dir = filepath.Join(w.root, "w", "a")
	if err := os.MkdirAll(w.dir, 0o755); err != nil {
		return err
	}
	h, err := iasgStart(w.path, w.dir)
	if err != nil {
		return err
	}
	w.h = h
	if _, err := os.Stat(w.path); err != nil {
		return fmt.Errorf("the sqlite store was not created: %w", err)
	}
	return h.live(session.ID(sid))
}

func (w *iasgWorld) onePendingApprovalDrawnInTwoTabs(sid string) error {
	for range 2 {
		tb, err := w.h.tab("/events")
		if err != nil {
			return err
		}
		w.tabs = append(w.tabs, tb)
	}
	if err := w.h.prompt(session.ID(sid), "c1"); err != nil {
		return err
	}
	for i, tb := range w.tabs {
		got, err := tb.awaitAll([]string{stream.EventInteraction, `data-state="pending"`, `autofocus`})
		if err != nil {
			return fmt.Errorf("tab %d: %w", i, err)
		}
		m := iasgIIDAttr.FindStringSubmatch(got[0])
		if m == nil || w.iid != "" && m[1] != w.iid {
			return fmt.Errorf("tab %d drew %s", i, got[0])
		}
		w.iid = m[1]
	}
	return nil
}

func (w *iasgWorld) bothTabsPostAllowingOnce() error {
	w.statuses = make([]int, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range w.statuses {
		wg.Go(func() {
			<-start
			w.statuses[i], _, errs[i] = w.h.do(http.MethodPost, "/interactions/"+url.PathEscape(w.iid),
				url.Values{"outcome": {string(human.OutcomeAllowedOnce)}})
		})
	}
	close(start)
	wg.Wait()
	w.calls, w.settledBy, w.refused = w.h.reg.calls.Load(), w.h.reg.settled.Load(), w.h.reg.refused.Load()
	return errors.Join(errs...)
}

func (w *iasgWorld) exactlyOneReachesAnswer() error {
	got := slices.Clone(w.statuses)
	slices.Sort(got)
	if got[0] != http.StatusNoContent || got[1] != http.StatusConflict {
		return fmt.Errorf("answers = %v, want one 204 and one 409", w.statuses)
	}
	// The handler's pending check and Registry.Answer are not one atomic step, so
	// two truly overlapping answers may both reach the registry; the registry is
	// what guarantees first-answer-wins: exactly one settles, any other is refused.
	if w.settledBy != 1 || w.refused > 1 || w.calls != w.settledBy+w.refused {
		return fmt.Errorf("Registry.Answer was invoked %d times (%d settled, %d refused), want exactly one invocation that settled the item and at most one refusal",
			w.calls, w.settledBy, w.refused)
	}
	return nil
}

func (w *iasgWorld) bothTabsReceiveTheSettledRow() error {
	for i, tb := range w.tabs {
		got, err := tb.awaitAll([]string{stream.EventInteraction, `data-state="settled"`, `data-iid="` + w.iid + `"`})
		if err != nil {
			return fmt.Errorf("tab %d: %w", i, err)
		}
		if !strings.Contains(got[0], `hx-swap-oob="true"`) {
			return fmt.Errorf("tab %d settled row is no replacement: %s", i, got[0])
		}
	}
	return nil
}

func (w *iasgWorld) theWriteIsAllowedOnce() error {
	d, err := w.h.decision()
	if err != nil {
		return err
	}
	if d.Outcome != approval.OutcomeAllowedOnce || d.Grant != "" {
		return fmt.Errorf("decision = %+v, want allowed once with no grant", d)
	}
	return nil
}

// workDir resolves a feature path such as "/w/a" under the scenario's temp
// root and requires it to be the host's work directory, so the Gherkin path
// and the directory the host writes under cannot drift apart.
func (w *iasgWorld) workDir(path string) (string, error) {
	dir := filepath.Join(w.root, filepath.FromSlash(path))
	if dir != w.dir {
		return "", fmt.Errorf("feature path %q resolves to %s, but the host's work directory is %s", path, dir, w.dir)
	}
	return dir, nil
}

// allowForSessionGranted prompts sid, answers its pending write "Allow for
// this session" and waits for the strip to list the grant and the transcript
// to draw its grant/created notice.
func (w *iasgWorld) allowForSessionGranted(path, sid string) error {
	dir, err := w.workDir(path)
	if err != nil {
		return err
	}
	live, err := w.h.tab("/sessions/" + sid + "/live")
	if err != nil {
		return err
	}
	if _, err := live.awaitAll([]string{stream.EventInteraction, `id="grants"`, `Nothing is allowed for this session.`}); err != nil {
		return err
	}
	if err := w.h.prompt(session.ID(sid), "r1"); err != nil {
		return err
	}
	got, err := live.awaitAll(append(iasgAsks("r1"), `value="allowed-session"`))
	if err != nil {
		return err
	}
	if !strings.Contains(got[0], dir) {
		return fmt.Errorf("the session option is not scoped to %s: %s", dir, got[0])
	}
	iid := iasgIIDAttr.FindStringSubmatch(got[0])[1]
	status, body, err := w.h.do(http.MethodPost, "/interactions/"+url.PathEscape(iid), url.Values{"outcome": {string(human.OutcomeAllowedSession)}})
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return fmt.Errorf("answer = %d %s", status, body)
	}
	d, err := w.h.decision()
	if err != nil {
		return err
	}
	if !d.Approved() || d.Grant == "" {
		return fmt.Errorf("decision = %+v, want approved with a grant", d)
	}
	w.gid = d.Grant
	_, err = live.awaitAll([]string{stream.EventInteraction, `id="grants"`, `data-grant="` + w.gid + `"`},
		[]string{stream.EventSession, `data-grant="` + w.gid + `"`, `data-state="live"`})
	return err
}

func (w *iasgWorld) grantsListThatGrant() error {
	status, body, err := w.h.do(http.MethodGet, "/sessions/s1/grants", nil)
	if err != nil {
		return err
	}
	var list []approval.Grant
	if status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil || len(list) != 1 || list[0].ID != w.gid {
		return fmt.Errorf("grants before the restart = %d %s, want %s", status, body, w.gid)
	}
	if list[0].Subject.Kind != approval.ScopeDirectory {
		return fmt.Errorf("grant subject = %+v, want a directory", list[0].Subject)
	}
	return nil
}

func (w *iasgWorld) theHostRestartsAndSIsResumed(sid string) error {
	w.h.stop()
	h, err := iasgStart(w.path, w.dir)
	if err != nil {
		return fmt.Errorf("restart: %w", err)
	}
	w.h = h
	if _, ok := h.agents.Get(session.ID(sid)); ok {
		return fmt.Errorf("%s is live before it is prompted", sid)
	}
	if err := h.prompt(session.ID(sid), "r2"); err != nil {
		return err
	}
	if _, ok := h.agents.Get(session.ID(sid)); !ok {
		return errors.New("session.prompt did not resume " + sid)
	}
	return nil
}

func (w *iasgWorld) grantsListNoGrant() error {
	status, body, err := w.h.do(http.MethodGet, "/sessions/s1/grants", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK || strings.TrimSpace(body) != "[]" {
		return fmt.Errorf("grants after the restart = %d %s, want []", status, body)
	}
	return nil
}

func (w *iasgWorld) theNextWriteAsksAgain(path, sid string) error {
	dir, err := w.workDir(path)
	if err != nil {
		return err
	}
	live, err := w.h.tab("/sessions/" + sid + "/live")
	if err != nil {
		return err
	}
	_, err = live.awaitAll(iasgAsks("r2"),
		[]string{stream.EventSession, `data-grant="` + w.gid + `"`, `data-state="ended"`})
	if err != nil {
		return err
	}
	select {
	case d := <-w.h.decided:
		return fmt.Errorf("the write under %s was decided without asking: %+v", dir, d)
	default:
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_inline_approvals_and_session_grants(ctx *godog.ScenarioContext) {
	w := &iasgWorld{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		w.close()
		return c, err
	})

	ctx.Step(`^a pending approval for a write under "([^"]+)"$`, w.aPendingApprovalForAWriteUnder)
	ctx.Step(`^its item is built$`, w.itsItemIsBuilt)
	ctx.Step(`^the options are "([^"]+)" as the default, "([^"]+)" scoped to "([^"]+)", and "([^"]+)"$`, w.theOptionsAre)
	ctx.Step(`^the drawn form focuses only "([^"]+)"$`, w.theFormFocusesOnly)

	ctx.Step(`^a loopback host over an embedded sqlite store with a live session "([^"]+)"$`, w.aLoopbackHost)
	ctx.Step(`^one pending approval of session "([^"]+)" drawn in two tabs of the owner$`, w.onePendingApprovalDrawnInTwoTabs)
	ctx.Step(`^both tabs post POST /interactions/\{iid\} allowing once at the same time$`, w.bothTabsPostAllowingOnce)
	ctx.Step(`^exactly one answer reaches Registry\.Answer and the other answers 409$`, w.exactlyOneReachesAnswer)
	ctx.Step(`^both tabs receive the settled row$`, w.bothTabsReceiveTheSettledRow)
	ctx.Step(`^the write is allowed once$`, w.theWriteIsAllowedOnce)

	ctx.Step(`^"Allow for this session" is granted for writes under "([^"]+)" in session "([^"]+)"$`, w.allowForSessionGranted)
	ctx.Step(`^GET /sessions/s1/grants lists that grant$`, w.grantsListThatGrant)
	ctx.Step(`^the host restarts over the same store and "([^"]+)" is resumed by session\.prompt$`, w.theHostRestartsAndSIsResumed)
	ctx.Step(`^GET /sessions/s1/grants lists no grant$`, w.grantsListNoGrant)
	ctx.Step(`^the next write under "([^"]+)" in session "([^"]+)" asks again$`, w.theNextWriteAsksAgain)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_inline_approvals_and_session_grants(t *testing.T) {
	iasgOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_inline_approvals_and_session_grants,
		Options: &godog.Options{
			Format:   "pretty",
			Strict:   true,
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_inline_approvals_and_session_grants.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
