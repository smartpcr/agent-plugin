//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_late_question_card_and_reply.feature:
// Stage 4.8, the late question card and question.reply (TC-13s, TC-12g, flow
// F4b). The two loopback scenarios assemble the host as the browser sees it:
// host.listen on 127.0.0.1:0 admitting every request as the owner,
// host.access, host.web, host.stream with ui.transcript, the conversation
// commands with the session routes, the workspaces routes, the human registry,
// the approval service with its grant table, ui.interaction,
// ui.interaction.grants and ui.interaction.questions, over a sqlite store in a
// testkit/temphome home. A first host journals question/asked{q1, c1} and
// stops; a second host on the same store answers question.reply. The card
// scenario renders the fold's card and compares it byte for byte with the
// goldens committed in internal/ui/interaction/testdata. Nothing is skipped.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// lqcrOuterT is the suite's *testing.T: testkit/temphome needs a testing.TB,
// which godog's step context does not provide. Its homes are removed, and
// checked gone, when the suite ends, after each scenario closed its store.
var lqcrOuterT *testing.T

var (
	lqcrBg      = context.Background()
	lqcrEnglish = ui.Req{Lang: "en", Dir: "ltr", FormToken: "form-p1"}
	// lqcrGoldens is internal/ui/interaction/testdata, relative to this package.
	lqcrGoldens = filepath.Join("..", "..", "..", "internal", "ui", "interaction", "testdata")
)

type lqcrPeer struct{}

func (lqcrPeer) ID() string                  { return "p1" }
func (lqcrPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (lqcrPeer) Context() context.Context    { return lqcrBg }
func (lqcrPeer) FormToken() string           { return "form-p1" }

// lqcrAgent is a live agent over the real session of its id, keeping the inbox
// a late answer is queued in.
type lqcrAgent struct {
	ref agent.Ref
	h   session.Handle
	sc  *scope.Scope
	in  *agent.Inbox
}

func (a *lqcrAgent) Ref() agent.Ref               { return a.ref }
func (a *lqcrAgent) Session() session.ReadSession { return a.h }
func (a *lqcrAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *lqcrAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *lqcrAgent) OwnScope() *scope.Scope       { return a.sc }
func (a *lqcrAgent) Status() agent.Status         { return agent.StatusIdle }
func (a *lqcrAgent) State() agent.State           { return agent.StateLive }
func (a *lqcrAgent) Inbox() *agent.Inbox          { return a.in }
func (a *lqcrAgent) Close(ctx context.Context) error {
	_ = a.sc.Close()
	return a.h.Close(ctx)
}

func (a *lqcrAgent) Send(_ context.Context, _ agent.List, m agent.InboxMessage) (agent.Receipt, error) {
	return agent.Receipt{MessageID: m.ID}, nil
}

// lqcrHost is one assembled host incarnation over the sqlite store at its path.
type lqcrHost struct {
	root     *cordis.Context
	st       *sqlite.Store
	origin   string
	sessions session.Service
	agents   agent.Registry
}

func lqcrStart(path string) (_ *lqcrHost, err error) {
	st, err := sqlite.Open(lqcrBg, path, sqlite.WithFollowInterval(5*time.Millisecond))
	if err != nil {
		return nil, err
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	h := &lqcrHost{root: r, st: st}
	defer func() {
		if err != nil {
			h.stop()
		}
	}()
	reg := human.New()
	grants := approval.NewGrants()
	h.sessions = session.NewService(r, st, session.Config{})
	appr := approval.New(approval.Config{Registry: reg, Grants: grants})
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
		s, err := open(lqcrBg, owner, session.CreateOptions{Header: session.Header{ID: string(o.Session)}})
		if err != nil {
			return nil, err
		}
		sc, err := tab.New(owner, ref.String())
		if err != nil {
			return nil, err
		}
		if _, err := reg.Bind(sc.Ctx(), ref, human.Binding{Channel: interaction.Channel}); err != nil {
			return nil, err
		}
		in, err := agent.OpenInbox(lqcrBg, s)
		if err != nil {
			return nil, err
		}
		return &lqcrAgent{ref: ref, h: s, sc: sc, in: in}, nil
	})); err != nil {
		return nil, err
	}
	if _, err := grants.Bind(r, h.sessions); err != nil {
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
			func() error { _, err := human.Key.Provide(ctx, human.Registry(reg)); return err },
			func() error { _, err := approval.Key.Provide(ctx, appr); return err },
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
			return lqcrPeer{}, true, nil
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
		{interaction.QuestionsComponent, cordis.None{}},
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
		return nil
	}, listen.Key.Name()); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(h.origin, "http://127.0.0.1:") {
		return nil, fmt.Errorf("host origin %q is not loopback", h.origin)
	}
	return h, nil
}

func (h *lqcrHost) stop() {
	if h == nil || h.root == nil {
		return
	}
	h.root.Dispose()
	_ = h.st.Close(lqcrBg)
	h.root = nil
}

func (h *lqcrHost) do(method, path string, fields url.Values) (int, string, error) {
	var body io.Reader
	if method != http.MethodGet {
		if fields == nil {
			fields = url.Values{}
		}
		fields.Set(web.TokenField, lqcrPeer{}.FormToken())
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

// answers are the question answers queued in sid's live inbox, on any list.
func (h *lqcrHost) answers(sid session.ID) ([]agent.InboxMessage, error) {
	a, ok := h.agents.Get(sid)
	if !ok {
		return nil, fmt.Errorf("no live agent of %s", sid)
	}
	in, ok := agent.InboxOf(a)
	if !ok {
		return nil, fmt.Errorf("the agent of %s keeps no inbox", sid)
	}
	var out []agent.InboxMessage
	for _, l := range []agent.List{agent.ListNextStep, agent.ListNextTurn} {
		for _, m := range in.Pending(l) {
			if m.Source == agent.SourceQuestion {
				out = append(out, m)
			}
		}
	}
	return out, nil
}

// lqcrWorld is one scenario's state.
type lqcrWorld struct {
	path, sid string
	h         *lqcrHost
	reqs      int
	status    int
	body      string
	// pendingCard is question.read's body right after the restart, before
	// any reply.
	pendingCard string

	fold  *interaction.Questions
	asked time.Time
	card  string
	item  interaction.QuestionItem
}

func (w *lqcrWorld) close() {
	w.h.stop()
	w.h = nil
}

func (w *lqcrWorld) aSessionWhoseLogHoldsAsked(sid, call string) error {
	home := temphome.Dir(lqcrOuterT)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	w.path, w.sid = filepath.Join(home, "dsh.db"), sid
	h, err := lqcrStart(w.path)
	if err != nil {
		return err
	}
	defer h.stop()
	if _, err := h.agents.Create(h.root, agent.CreateOptions{Session: session.ID(sid)}); err != nil {
		return err
	}
	a, ok := h.agents.Get(session.ID(sid))
	if !ok {
		return fmt.Errorf("no live agent of %s", sid)
	}
	s, ok := h.sessions.Get(session.ID(sid))
	if !ok {
		return fmt.Errorf("no live session %s", sid)
	}
	d, err := question.AskedType.Draft(question.Asked{ID: "q1", Agent: a.Ref().String(), Call: call, Question: "Ship it?", Timeout: 60_000})
	if err != nil {
		return err
	}
	if _, err := s.Append(lqcrBg, d); err != nil {
		return err
	}
	_, err = s.Flush(lqcrBg)
	return err
}

func (w *lqcrWorld) aHostRestartedOnThatStore() error {
	h, err := lqcrStart(w.path)
	if err != nil {
		return fmt.Errorf("restart: %w", err)
	}
	w.h = h
	if _, live := h.agents.Get(session.ID(w.sid)); live {
		return fmt.Errorf("%s is live before any reply", w.sid)
	}
	status, body, err := h.do(http.MethodGet, "/sessions/"+w.sid+"/questions/c1", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK || !strings.Contains(body, `data-state="pending"`) {
		return fmt.Errorf("question.read of the stored question after the restart: %d %s", status, body)
	}
	w.pendingCard = body
	return nil
}

func (w *lqcrWorld) reply(call, text string) error {
	w.reqs++
	status, body, err := w.h.do(http.MethodPost, "/sessions/"+w.sid+"/questions/"+call,
		url.Values{"requestId": {fmt.Sprintf("r%d", w.reqs)}, "text": {text}})
	w.status, w.body = status, body
	return err
}

func (w *lqcrWorld) postIsSentWithText(sid, call, text string) error {
	if sid != w.sid {
		return fmt.Errorf("posting to %s, the scenario's session is %s", sid, w.sid)
	}
	if err := w.reply(call, text); err != nil {
		return err
	}
	if w.status != http.StatusOK || !strings.Contains(w.body, `data-state="answered"`) {
		return fmt.Errorf("question.reply: %d %s, want 200 with the answered card", w.status, w.body)
	}
	return nil
}

func (w *lqcrWorld) theSessionResumes(sid string) error {
	if _, ok := w.h.agents.Get(session.ID(sid)); !ok {
		return fmt.Errorf("no live agent of %s after the reply", sid)
	}
	if _, ok := w.h.sessions.Get(session.ID(sid)); !ok {
		return fmt.Errorf("session %s is not live after the reply", sid)
	}
	return nil
}

// restoreReopened: the restored pending card (read after the restart, before
// any reply) was q1's and its form posted to question.reply, not to the
// /interactions route; the reply resolved q1 from the restored fold (it would
// be 404 question/unknown otherwise); the card it now reads is answered and
// has no form.
func (w *lqcrWorld) restoreReopened(action string) error {
	p := w.pendingCard
	if !strings.Contains(p, `data-state="pending"`) || !strings.Contains(p, `data-call="c1"`) || !strings.Contains(p, `id="ia-q1"`) {
		return fmt.Errorf("the restored pending card is not q1's: %s", p)
	}
	if !strings.Contains(p, `action="`+action+`"`) || !strings.Contains(p, `hx-post="`+action+`"`) || strings.Contains(p, "/interactions/q1") {
		return fmt.Errorf("the restored pending card does not post to %s: %s", action, p)
	}
	if !strings.Contains(w.body, `data-call="c1"`) || !strings.Contains(w.body, `id="ia-q1"`) {
		return fmt.Errorf("the reply's card is not q1's: %s", w.body)
	}
	status, body, err := w.h.do(http.MethodGet, "/sessions/"+w.sid+"/questions/c1", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK || !strings.Contains(body, `data-state="answered"`) || strings.Contains(body, "<form") {
		return fmt.Errorf("question.read after the answer: %d %s", status, body)
	}
	return nil
}

func (w *lqcrWorld) replyJournaled(text, channel string) error {
	s, ok := w.h.sessions.Get(session.ID(w.sid))
	if !ok {
		return fmt.Errorf("session %s is not live", w.sid)
	}
	evs, err := s.Read(lqcrBg, 0, 0)
	if err != nil {
		return err
	}
	var answered []question.Answered
	for _, ev := range evs {
		if ev.Type() != question.AnsweredType.Name() {
			continue
		}
		a, err := question.AnsweredType.As(ev)
		if err != nil {
			return err
		}
		answered = append(answered, a)
	}
	if len(answered) != 1 || answered[0].ID != "q1" || answered[0].Text != text || answered[0].Message != "ans-q1" || answered[0].By.Channel != channel {
		return fmt.Errorf("question/answered = %+v, want one for q1 %q by %q as ans-q1", answered, text, channel)
	}
	return nil
}

func (w *lqcrWorld) inboxHoldsExactlyOne(sid, id, call string) error {
	got, err := w.h.answers(session.ID(sid))
	if err != nil {
		return err
	}
	if len(got) != 1 || got[0].ID != id || got[0].Source != agent.SourceQuestion || got[0].Call != call {
		return fmt.Errorf("inbox answers = %+v, want exactly one %s from the question for %s", got, id, call)
	}
	return nil
}

func (w *lqcrWorld) alreadyAnswered(text string) error {
	return w.postIsSentWithText(w.sid, "c1", text)
}

func (w *lqcrWorld) replyIsPosted(call, text string) error {
	return w.reply(call, text)
}

func (w *lqcrWorld) itAnswers(status int, code string) error {
	if w.status != status || !strings.Contains(w.body, `"code":"`+code+`"`) {
		return fmt.Errorf("question.reply: %d %s, want %d %s", w.status, w.body, status, code)
	}
	return nil
}

// lqcrStamped is the draft of p as the event at seq committed at ms.
func lqcrStamped[T any](typ *event.Type[T], p T, seq event.Seq, ms int64) (event.Event, error) {
	d, err := typ.Draft(p)
	if err != nil {
		return event.Event{}, err
	}
	r, err := d.Stamp(seq, ms)
	if err != nil {
		return event.Event{}, err
	}
	return event.Of(r), nil
}

func (w *lqcrWorld) anOpenQuestionCard(call, sid string, secs int) error {
	w.asked = time.UnixMilli(1_700_000_000_000)
	w.fold = interaction.NewQuestions(session.ID(sid))
	ev, err := lqcrStamped(question.AskedType, question.Asked{ID: "q1", Agent: sid + "#1", Call: call,
		Question: "Deploy to prod?", Choices: []string{"yes", "no"}, Timeout: int64(secs) * 1000}, 1, w.asked.UnixMilli())
	if err != nil {
		return err
	}
	w.fold.Apply(ev)
	return nil
}

func (w *lqcrWorld) render(now time.Time) error {
	it, ok := w.fold.ByCall("c1", now, func(string) bool { return true })
	if !ok {
		return errors.New("c1 is not in the fold")
	}
	html, err := interaction.QuestionCard(lqcrEnglish, it, false)
	if err != nil {
		return err
	}
	w.item, w.card = it, html.String()
	return nil
}

func (w *lqcrWorld) matchesGolden(name string) error {
	file := filepath.Join(lqcrGoldens, name+".golden")
	want, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("committed golden: %w", err)
	}
	if got := []byte(w.card + "\n"); !bytes.Equal(want, got) {
		return fmt.Errorf("golden %s differs\n%s", filepath.ToSlash(file), golden.Diff(string(want), string(got)))
	}
	return nil
}

func (w *lqcrWorld) beforeTheDeadline(action, name string) error {
	if err := w.render(w.asked.Add(30 * time.Second)); err != nil {
		return err
	}
	if w.item.State != interaction.QuestionOpen {
		return fmt.Errorf("before the deadline: state %q, want open", w.item.State)
	}
	if !strings.Contains(w.card, `action="`+action+`"`) || strings.Contains(w.card, "/questions/") {
		return fmt.Errorf("an open card answers the live interaction:\n%s", w.card)
	}
	return w.matchesGolden(name)
}

func (w *lqcrWorld) theDeadlinePasses() error {
	return w.render(w.asked.Add(60 * time.Second))
}

func (w *lqcrWorld) itsStateReads(state string) error {
	if string(w.item.State) != state || !strings.Contains(w.card, `data-state="`+state+`"`) {
		return fmt.Errorf("state %q, card %s, want %q", w.item.State, w.card, state)
	}
	return nil
}

func (w *lqcrWorld) itsFormPostsTo(action, not string) error {
	if !strings.Contains(w.card, `action="`+action+`"`) || !strings.Contains(w.card, `hx-post="`+action+`"`) || strings.Contains(w.card, not) {
		return fmt.Errorf("a pending card posts to %s, not %s:\n%s", action, not, w.card)
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_late_question_card_and_reply(ctx *godog.ScenarioContext) {
	w := &lqcrWorld{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		w.close()
		return c, err
	})

	ctx.Step(`^a session "([^"]+)" over an embedded sqlite store whose log holds question/asked q1 for call "([^"]+)" and no answer$`, w.aSessionWhoseLogHoldsAsked)
	ctx.Step(`^a host restarted on that store$`, w.aHostRestartedOnThatStore)
	ctx.Step(`^POST /sessions/([^/]+)/questions/([^ ]+) is sent with text "([^"]*)"$`, w.postIsSentWithText)
	ctx.Step(`^the session "([^"]+)" resumes$`, w.theSessionResumes)
	ctx.Step(`^Restore reopened q1 as a pending card posting to "([^"]+)"$`, w.restoreReopened)
	ctx.Step(`^Reply journaled one question/answered for q1 with text "([^"]*)" by the "([^"]+)" channel$`, w.replyJournaled)
	ctx.Step(`^the inbox of "([^"]+)" holds exactly one message "([^"]+)" with Source question for call "([^"]+)"$`, w.inboxHoldsExactlyOne)

	ctx.Step(`^q1 is already answered with text "([^"]*)"$`, w.alreadyAnswered)
	ctx.Step(`^question\.reply is posted (?:again )?for "([^"]+)" with text "([^"]*)"$`, w.replyIsPosted)
	ctx.Step(`^it answers (\d+) "([^"]+)"$`, w.itAnswers)

	ctx.Step(`^an open question card q1 for call "([^"]+)" of session "([^"]+)" asked with a (\d+)s deadline$`, w.anOpenQuestionCard)
	ctx.Step(`^before the deadline its card posts to "([^"]+)" and matches the committed golden "([^"]+)"$`, w.beforeTheDeadline)
	ctx.Step(`^the deadline passes and the card re-renders from the fold$`, w.theDeadlinePasses)
	ctx.Step(`^its state reads "([^"]+)"$`, w.itsStateReads)
	ctx.Step(`^its form posts to "([^"]+)", not "([^"]+)"$`, w.itsFormPostsTo)
	ctx.Step(`^the card matches the committed golden "([^"]+)"$`, w.matchesGolden)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_late_question_card_and_reply(t *testing.T) {
	lqcrOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_late_question_card_and_reply,
		Options: &godog.Options{
			Format:   "pretty",
			Strict:   true,
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_late_question_card_and_reply.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
