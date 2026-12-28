package forgeui_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/github"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/gitlab"
)

const (
	bindings = "/sessions/s1/forge/bindings"
	mr4      = "https://gitlab.com/g/p/-/merge_requests/4"
)

// stubs are the two real providers over stubforge's gh and glab.
func stubs(t *testing.T) (*stubforge.Stub, []forge.Provider) {
	t.Helper()
	stub := stubforge.Install(t)
	stub.Script(stubforge.GH, stubforge.Reply{Verb: "auth status"}, stubforge.Reply{Verb: "pr view",
		Stdout: `{"title":"Add x","state":"OPEN","isDraft":false,"reviewDecision":"","mergeable":"MERGEABLE","additions":1,"deletions":1,"statusCheckRollup":[],"closingIssuesReferences":[]}`})
	stub.UsePath(t)
	eg := egress.New(egress.Config{})
	return stub, []forge.Provider{must(github.New(cli.Config{}, eg, nil)), must(gitlab.New(cli.Config{}, eg, nil))}
}

// readsOnly fails on a logged call outside x/forge's read list.
func readsOnly(t *testing.T, stub *stubforge.Stub) {
	t.Helper()
	for _, c := range stub.Calls() {
		if c.Refused {
			t.Errorf("the panel ran %s %v: not on x/forge's read list", c.Program, c.Args)
		}
	}
}

func (a *app) events(id string) []event.Event {
	a.t.Helper()
	s, done, err := a.sessions.OpenRead(bg, session.ID(id))
	if err != nil {
		a.t.Fatal(err)
	}
	defer done()
	return must(s.Read(bg, 0, 0))
}

// bound is id's forge/binding events, "<action> <address>".
func (a *app) bound(id string) string {
	a.t.Helper()
	var out []string
	for _, ev := range a.events(id) {
		if ev.Type() == bind.Type.Name() {
			p := must(bind.Type.As(ev))
			out = append(out, string(p.Action)+" "+p.URL)
		}
	}
	return strings.Join(out, "; ")
}

// binding sends a binding control's request and checks its answer and what the
// session's log then holds.
func (a *app) binding(method, address string, want int, reason, log string) {
	a.t.Helper()
	a.accept = "application/json" // the machine reason is in the JSON answer
	defer func() { a.accept = "" }()
	rec := a.do(method, bindings, false, url.Values{"url": {address}})
	if rec.Code != want || !strings.Contains(rec.Body.String(), reason) {
		a.t.Errorf("%s of %s answered %d, want %d %s: %s", method, address, rec.Code, want, reason, rec.Body)
	}
	if got := a.bound("s1"); got != log {
		a.t.Errorf("after %s of %s the log holds %q, want %q", method, address, got, log)
	}
}

func (a *app) shows(card, undo bool) {
	a.t.Helper()
	body := a.draw(a.who, "s1")
	if got := strings.Contains(body, `<a class="fg-link" href="`+pr7+`"`); got != card {
		a.t.Errorf("the card is drawn: %v, want %v:\n%s", got, card, body)
	}
	if got := regexp.MustCompile(`<form class="fg-undo".*name="url" value="` + regexp.QuoteMeta(pr7) + `"`).MatchString(body); got != undo {
		a.t.Errorf("the undo is drawn: %v, want %v:\n%s", got, undo, body)
	}
}

// TestBindingControls: adding, removing and undoing a card append to the session's
// own log and to nothing else (P-259 (2) and (3)).
func TestBindingControls(t *testing.T) {
	stub, providers := stubs(t)
	a := mountWith(t, setup{providers: providers})
	a.session("s1")
	must(a.sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s2", Origin: "subagent", Creator: "s1"}}))
	a.track("s2", mr4)

	const one = "tracked " + pr7
	const two = one + "; dismissed " + pr7
	const three = two + "; tracked " + pr7
	for _, method := range []string{"POST", "DELETE"} {
		a.refused(method, bindings, url.Values{"url": {pr7}})
	}
	a.binding("POST", pr7, http.StatusSeeOther, "", one)
	a.shows(true, false)
	a.binding("POST", pr7, http.StatusSeeOther, "", one)
	a.binding("DELETE", pr7, http.StatusSeeOther, "", two)
	a.shows(false, true)
	a.binding("DELETE", pr7, http.StatusSeeOther, "", two)
	a.binding("POST", pr7, http.StatusSeeOther, "", three)
	a.shows(true, false)
	a.binding("POST", "https://example.com/o/r/pull/7", http.StatusUnprocessableEntity, "forge/address-unknown", three)
	a.binding("POST", "", http.StatusUnprocessableEntity, "forge/address-unknown", three)
	a.binding("DELETE", mr4, http.StatusNotFound, "forge/not-bound", three)
	for _, method := range []string{"POST", "DELETE"} {
		a.refused(method, bindings, url.Values{"url": {pr7}})
	}
	// The address is bind's to judge, however long its query is.
	a.binding("POST", pr7+"?q="+strings.Repeat("x", 4096), http.StatusSeeOther, "", three)
	if got := a.bound("s1"); got != three {
		t.Errorf("a refused request changed the log to %q", got)
	}

	body := a.draw(a.who, "s1")
	has(t, body, `href="`+mr4+`"`)
	remove := regexp.MustCompile(`hx-delete="([^"]+)"`).FindAllStringSubmatch(body, -1)
	if len(remove) != 1 {
		t.Fatalf("%d cards offer Remove, want only the session's own:\n%s", len(remove), body)
	}
	// htmx sends a DELETE's fields in the URL and the token in a header.
	if rec := a.do("DELETE", remove[0][1], true, nil); rec.Code != http.StatusNoContent {
		t.Errorf("the page's Remove answered %d: %s", rec.Code, rec.Body)
	}
	a.shows(false, true)
	if rec := a.do("POST", bindings, true, url.Values{"url": {pr7}}); rec.Code != http.StatusOK {
		t.Errorf("the page's add answered %d: %s", rec.Code, rec.Body)
	} else {
		has(t, rec.Body.String(), `id="forge-add"`, `name="_token" value="form-`)
	}

	// The log of calls is not empty: a refresh runs the real provider's read.
	a.do("POST", "/sessions/s1/forge/refresh", true, nil)
	procwait.Until(bg, t, func() bool {
		return slices.ContainsFunc(stub.Calls(), func(c stubforge.Call) bool { return strings.HasPrefix(strings.Join(c.Args, " "), "pr view") })
	})
	readsOnly(t, stub)
}

// TestBindingControlsWithoutAProvider: a listed address is removed and restored
// as it is written, with no provider to resolve it (P-259 (3)).
func TestBindingControlsWithoutAProvider(t *testing.T) {
	a := mountWith(t, setup{providers: []forge.Provider{}})
	h := a.session("s1")
	d, err := bind.Type.Draft(bind.Payload{Action: bind.Referenced, URL: pr7, CallID: "c-1"})
	a.add(h, d, err)

	const listed = "referenced " + pr7
	const removed = listed + "; dismissed " + pr7
	const restored = removed + "; tracked " + pr7
	unknown := func(log string) {
		t.Helper()
		for _, address := range []string{"https://github.com/o/r/pull/8", pr7 + "/files"} {
			a.binding("POST", address, http.StatusUnprocessableEntity, "forge/address-unknown", log)
			a.binding("DELETE", address, http.StatusUnprocessableEntity, "forge/address-unknown", log)
		}
	}
	unknown(listed)
	a.binding("DELETE", pr7, http.StatusSeeOther, "", removed)
	a.binding("DELETE", pr7, http.StatusSeeOther, "", removed)
	a.shows(false, true)
	unknown(removed)
	a.binding("POST", pr7, http.StatusSeeOther, "", restored)
	a.binding("POST", pr7, http.StatusSeeOther, "", restored)
	a.shows(true, false)

	// A session no process holds open is drawn from the store.
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	a.shows(true, false)
}

type stubPrompt struct{}

func (stubPrompt) Assemble(context.Context, prompt.Input) (prompt.Assembly, error) {
	fp, err := vocab.Digest([]vocab.ToolSchema(nil))
	return prompt.Assembly{Fingerprint: fp, Sections: []prompt.RenderedSection{{Name: "test", Order: prompt.OrderHarness, Owner: "forge-ui-test", Text: "You are the test agent."}}}, err
}

func (stubPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// awake is an activator to which every session is live.
type awake struct{}

func (awake) Defers(*web.Request) bool             { return false }
func (awake) Live(context.Context, string) bool    { return true }
func (awake) Resume(context.Context, string) error { return nil }

const route vocab.RouteID = "r/a"

// live is the panel with real agents over the scripted model tr.
type live struct {
	*app
	agents agent.Registry
	cmds   conversation.Commands
}

func mountLive(t *testing.T, with setup, tr *model.Transport) *live {
	t.Helper()
	l := &live{}
	with.commands = func(a *app) conversation.Commands {
		a.use(scope.Component, cordis.None{})
		a.use(core.Component, cordis.None{})
		rt := llm.New()
		model.Register(t, rt, route, tr)
		scopes := must(scope.TableKey.Get(a.root))
		l.agents = agent.NewRegistry(a.root)
		must(agent.Agents.Provide(a.root, l.agents))
		o := driver.FactoryOptions{Context: a.root, Sessions: a.sessions,
			Scopes: scopes, Models: rt, Tools: must(tools.Key.Get(a.root)), Prompt: stubPrompt{}}
		if wd, ok := workdir.ServiceKey.Lookup(a.root); ok {
			o.Workdir = wd
		}
		must(l.agents.SetFactory(a.root, must(driver.NewFactory(o))))
		cat := must(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
		presets := must(agentpreset.New(a.root, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "test"}))
		if err := presets.Load(agentpreset.Config{Default: "p"}, []agentpreset.Declaration{{ID: "p"}}); err != nil {
			t.Fatal(err)
		}
		l.cmds = must(conversation.New(conversation.Options{Owner: a.root, Agents: l.agents, Sessions: a.sessions, Store: must(session.StoreKey.Get(a.root)),
			Presets: presets, Views: a.views, Config: conversation.Config{Route: route, Models: []string{model.ModelName}}}))
		return l.cmds
	}
	l.app = mountWith(t, with)
	l.routes.SetActivator(sessions.Activator(sessions.Deps{
		Commands: func() (conversation.Commands, bool) { return l.cmds, true },
		Agents:   func() (agent.Registry, bool) { return l.agents, true },
	}))
	return l
}

// start is a new conversation in dir.
func (l *live) start(dir string) string {
	l.t.Helper()
	return string(must(l.cmds.Create(bg, conversation.CreateRequest{Workspace: dir, Preset: "p",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}})).Session)
}

func (l *live) idle(id string) {
	l.t.Helper()
	a, ok := l.agents.Get(session.ID(id))
	if !ok {
		l.t.Fatal("the agent is not live")
	}
	if err := agent.WaitIdle(l.t.Context(), a); err != nil {
		l.t.Fatal(err)
	}
}

// TestAskCreate: the control queues the catalogue's one message to the agent of a
// root session, once per request id (P-259 (2) and (4)).
func TestAskCreate(t *testing.T) {
	stub, providers := stubs(t)
	tr := model.NewTransport(t, model.Reply("done"))
	a := mountLive(t, setup{providers: providers}, tr)
	root := a.start(t.TempDir())
	must(a.sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "sub", Origin: "subagent", Creator: root}}))
	path := "/sessions/" + root + "/forge/ask-create"
	messages := func(id string) (queued []string) {
		t.Helper()
		for _, ev := range a.events(id) {
			if ev.Type() == agent.SplicedType.Name() {
				s := must(agent.SplicedType.As(ev))
				for _, m := range s.Inserted {
					queued = append(queued, string(s.List)+" "+string(must(json.Marshal(m))))
				}
			}
		}
		return queued
	}

	a.refused("POST", path, url.Values{"requestId": {"r0"}})
	for _, form := range []url.Values{nil, {"requestId": {"r0"}, "text": {"merge it"}}} {
		if rec := a.do("POST", path, true, form); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("a request with fields %v answered %d", form, rec.Code)
		}
	}
	if rec := a.do("POST", "/sessions/sub/forge/ask-create", true, url.Values{"requestId": {"r0"}}); rec.Code != http.StatusConflict {
		t.Errorf("a subagent's session answered %d: %s", rec.Code, rec.Body)
	}
	if n := len(messages(root)) + len(messages("sub")); n != 0 {
		t.Fatalf("the refused requests queued %d messages", n)
	}
	if s := a.changes("sub"); s != "" {
		t.Errorf("a subagent's session offers the control: %s", s)
	}

	row := a.changes(root)
	id := regexp.MustCompile(`action="` + path + `".*name="requestId" value="([0-9a-f]{32})"`).FindStringSubmatch(row)
	if id == nil {
		t.Fatalf("the local-changes row holds no form to ask with:\n%s", row)
	}
	for range 2 {
		if rec := a.do("POST", path, true, url.Values{"requestId": {id[1]}}); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), id[1]) {
			t.Fatalf("ask answered %d, want a row with a new request id: %s", rec.Code, rec.Body)
		}
	}
	if err := tr.WaitRequests(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	a.idle(root)
	text := string(must(json.Marshal(msg.T(env(a.who), msg.ForgeAskText))))
	if got := messages(root); len(got) != 1 || !strings.HasPrefix(got[0], string(agent.ListNextTurn)+" ") || !strings.Contains(got[0], text) {
		t.Errorf("queued %q, want the catalogue's text once, as a follow-up", got)
	}
	var prompts int
	for _, ev := range a.events(root) {
		if store.IsPrompt(ev.Type(), ev.Op().Kind) {
			prompts++
		}
	}
	if prompts != 1 {
		t.Errorf("the session holds %d user messages, want 1", prompts)
	}
	readsOnly(t, stub)
}

func TestAskCreateWithoutAConversation(t *testing.T) {
	a := mount(t, false)
	a.session("s1")
	a.routes.SetActivator(awake{})
	if s := a.changes("s1"); s != "" {
		t.Errorf("the control is drawn with no conversation: %s", s)
	}
	if rec := a.do("POST", "/sessions/s1/forge/ask-create", true, url.Values{"requestId": {"r1"}}); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a request answered %d: %s", rec.Code, rec.Body)
	}
}
