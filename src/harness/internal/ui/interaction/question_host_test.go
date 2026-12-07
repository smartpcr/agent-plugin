package interaction_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
)

// askedOnly is a session sid whose log holds question/asked{q1, c1} and no
// answer, left by a host that stopped; the returned host is a new one on the
// same store.
func askedOnly(t *testing.T, sid session.ID) *host {
	t.Helper()
	path, dir := homeDB(t), workDir(t)
	h := start(t, path, dir)
	ref, s := h.live(t, sid)
	d, err := question.AskedType.Draft(question.Asked{ID: "q1", Agent: ref.String(), Call: "c1", Question: "Ship it?", Timeout: 60_000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(bg, d); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Flush(bg); err != nil {
		t.Fatal(err)
	}
	h.stop()
	return start(t, path, dir)
}

// answers are the question answers queued in sid's live inbox, on any list.
func (h *host) answers(t *testing.T, sid session.ID) []agent.InboxMessage {
	t.Helper()
	a, ok := h.agents.Get(sid)
	if !ok {
		t.Fatalf("no live agent of %s", sid)
	}
	in, ok := agent.InboxOf(a)
	if !ok {
		t.Fatalf("the agent of %s keeps no inbox", sid)
	}
	var out []agent.InboxMessage
	for _, l := range []agent.List{agent.ListNextStep, agent.ListNextTurn} {
		for _, m := range in.Pending(l) {
			if m.Source == agent.SourceQuestion {
				out = append(out, m)
			}
		}
	}
	return out
}

func (h *host) reply(t *testing.T, sid session.ID, call, rid, text string) (int, string) {
	t.Helper()
	return h.do(t, http.MethodPost, "/sessions/"+string(sid)+"/questions/"+call, url.Values{"requestId": {rid}, "text": {text}})
}

// TestLateAnswerAfterRestartBecomesOneMessage is TC-13s (flow F4b): over a
// store whose log holds question/asked{q1, c1} and no answer, a restarted host
// answers POST /sessions/{sid}/questions/c1: the session resumes, Restore
// reopens q1, Reply journals question/answered and the inbox holds exactly one
// message ans-q1 from the question, for call c1.
func TestLateAnswerAfterRestartBecomesOneMessage(t *testing.T) {
	const sid session.ID = "s-late"
	h := askedOnly(t, sid)
	if _, live := h.agents.Get(sid); live {
		t.Fatal("the session is live before the reply")
	}
	if status, body := h.do(t, http.MethodGet, "/sessions/"+string(sid)+"/questions/c1", nil); status != http.StatusOK ||
		!strings.Contains(body, `data-state="pending"`) || !strings.Contains(body, `action="/sessions/s-late/questions/c1"`) {
		t.Fatalf("question.read of a stored question: %d %s", status, body)
	}
	status, body := h.reply(t, sid, "c1", "r1", "yes")
	if status != http.StatusOK || !strings.Contains(body, `data-state="answered"`) {
		t.Fatalf("question.reply: %d %s", status, body)
	}
	got := h.answers(t, sid)
	if len(got) != 1 || got[0].ID != "ans-q1" || got[0].Source != agent.SourceQuestion || got[0].Call != "c1" || got[0].Text != "yes" {
		t.Fatalf("inbox answers = %+v, want one ans-q1 from the question for c1", got)
	}
	s, ok := h.sessions.Get(sid)
	if !ok {
		t.Fatal("the session is not live after the reply")
	}
	evs, err := s.Read(bg, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var answered []question.Answered
	for _, ev := range evs {
		if a, err := question.AnsweredType.As(ev); err == nil && ev.Type() == question.AnsweredType.Name() {
			answered = append(answered, a)
		}
	}
	if len(answered) != 1 || answered[0].ID != "q1" || answered[0].Text != "yes" || answered[0].Message != "ans-q1" || answered[0].By.Channel != "ui" {
		t.Fatalf("question/answered = %+v, want one for q1 by the ui channel", answered)
	}
	if status, body := h.do(t, http.MethodGet, "/sessions/"+string(sid)+"/questions/c1", nil); status != http.StatusOK ||
		!strings.Contains(body, `data-state="answered"`) || strings.Contains(body, "<form") {
		t.Fatalf("question.read of the answered question: %d %s", status, body)
	}
}

// TestSecondAndUnknownAnswers is TC-13s: with q1 answered, question.reply for c1
// again is 409 question/reply-queued and for c9 404 question/unknown, an empty
// text 422 question/invalid, and the inbox gains no message.
func TestSecondAndUnknownAnswers(t *testing.T) {
	const sid session.ID = "s-twice"
	h := askedOnly(t, sid)
	if status, body := h.reply(t, sid, "c1", "r1", "yes"); status != http.StatusOK {
		t.Fatalf("first reply: %d %s", status, body)
	}
	for _, tc := range []struct {
		call, rid, text string
		status          int
		code            string
	}{
		{"c1", "r2", "no", http.StatusConflict, "question/reply-queued"},
		{"c9", "r3", "maybe", http.StatusNotFound, "question/unknown"},
		{"c1", "r4", "", http.StatusUnprocessableEntity, "question/invalid"},
		{"c1", "r5", "   ", http.StatusUnprocessableEntity, "question/invalid"},
	} {
		status, body := h.reply(t, sid, tc.call, tc.rid, tc.text)
		if status != tc.status || !strings.Contains(body, `"code":"`+tc.code+`"`) {
			t.Errorf("reply %s %q: %d %s, want %d %s", tc.call, tc.text, status, body, tc.status, tc.code)
		}
	}
	if got := h.answers(t, sid); len(got) != 1 || got[0].ID != "ans-q1" {
		t.Fatalf("inbox answers = %+v, want only ans-q1", got)
	}
	if status, body := h.do(t, http.MethodGet, "/sessions/"+string(sid)+"/questions/c9", nil); status != http.StatusNotFound ||
		!strings.Contains(body, "question/unknown") {
		t.Errorf("question.read of c9: %d %s", status, body)
	}
}

// questions is the host's question service.
func (h *host) questions(t *testing.T) *question.Service {
	t.Helper()
	var svc *question.Service
	f, err := h.root.Apply("questions", func(ctx *cordis.Context) (err error) {
		svc, err = question.Key.Get(ctx)
		return err
	}, question.Key.Name())
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// htmx posts fields as an htmx form of the page does: no JSON Accept.
func (h *host) htmx(t *testing.T, path string, fields url.Values) (int, string) {
	t.Helper()
	fields.Set(web.TokenField, ownerPeer{}.FormToken())
	req, err := http.NewRequest(http.MethodPost, h.origin+path, strings.NewReader(fields.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", h.origin)
	req.Header.Set("HX-Request", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestRegionDrawsTheQuestionsFold is flow F4b over the interaction stream: a
// restarted host's session stream lists the restored question pending, posting
// to question.reply; a late answer redraws it answered; and a reconnect lists
// it answered, once.
func TestRegionDrawsTheQuestionsFold(t *testing.T) {
	const sid session.ID = "s-fold"
	h := askedOnly(t, sid)
	id := h.hub.NewTab(access.OwnerPrincipal()).ID()
	tb, _ := h.open(t, "/sessions/"+string(sid)+"/live", id)
	tb.await(t, stream.EventInteraction, `<div id="interactions"`, `data-call="c1"`, `data-state="pending"`,
		`action="/sessions/s-fold/questions/c1"`)
	if status, body := h.reply(t, sid, "c1", "r1", "yes"); status != http.StatusOK {
		t.Fatalf("question.reply: %d %s", status, body)
	}
	tb.await(t, stream.EventInteraction, `hx-swap-oob="true"`, `data-call="c1"`, `data-state="answered"`)
	again, _ := h.open(t, "/sessions/"+string(sid)+"/live", id)
	data := again.await(t, stream.EventInteraction, `<div id="interactions"`)
	if strings.Count(data, `data-call="c1"`) != 1 || !strings.Contains(data, `data-state="answered"`) || strings.Contains(data, `data-state="pending"`) {
		t.Fatalf("reconnect baseline = %s, want c1 answered once", data)
	}
}

// TestDuplicateAnswerShowsTheSettledCard: two tabs hold q1's pending card; the
// first answers it, and the second's htmx answer is 409 question/reply-queued
// carrying the settled card out of band in place of its form.
func TestDuplicateAnswerShowsTheSettledCard(t *testing.T) {
	const sid session.ID = "s-tabs"
	h := askedOnly(t, sid)
	if status, body := h.reply(t, sid, "c1", "r1", "yes"); status != http.StatusOK {
		t.Fatalf("first tab: %d %s", status, body)
	}
	status, body := h.htmx(t, "/sessions/"+string(sid)+"/questions/c1", url.Values{"requestId": {"r2"}, "text": {"no"}})
	if status != http.StatusConflict || !containsAll(body, []string{`id="ia-q1" hx-swap-oob="true"`, `data-state="answered"`, "Answered: yes"}) ||
		strings.Contains(body, "<form") {
		t.Fatalf("second tab: %d %s, want 409 with the answered card out of band", status, body)
	}
	if got := h.answers(t, sid); len(got) != 1 {
		t.Fatalf("inbox answers = %+v, want one", got)
	}
}

// timedOut waits until the ui answerer has the interaction of question id
// withdrawn at its deadline (flow F4b step 2), and fails if it settled
// otherwise.
func (h *host) timedOut(t *testing.T, id string) {
	t.Helper()
	var a *interaction.Answerer
	f, err := h.root.Apply("answerer", func(ctx *cordis.Context) (err error) {
		a, err = interaction.AnswererKey.Get(ctx)
		return err
	}, interaction.AnswererKey.Name())
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	limit := time.After(10 * time.Second)
	for {
		changed := a.Changed()
		if _, settled, why, _ := a.Lookup(human.ID(id)); settled {
			if why != human.Reason(human.OutcomeCancelled) {
				t.Fatalf("question %s settled %q, want cancelled at its deadline", id, why)
			}
			return
		}
		select {
		case <-changed:
		case <-limit:
			t.Fatalf("question %s was not withdrawn at its deadline", id)
		}
	}
}

// TestAskedQuestionAnswersAfterDisposeAndResume: a question Ask put to a live
// agent times out, its agent is disposed, and question.reply resumes the
// session: the answer goes to the new incarnation's inbox, and a reconnect
// lists the question answered, not the cancelled interaction pending.
func TestAskedQuestionAnswersAfterDisposeAndResume(t *testing.T) {
	const sid session.ID = "s-ask"
	h := start(t, homeDB(t), workDir(t))
	ref, s := h.live(t, sid)
	a, _ := h.agents.Get(sid)
	in, _ := agent.InboxOf(a)
	res, err := h.questions(t).Ask(bg, s, in, question.Question{Agent: ref, Call: "c1", Text: "Ship it?", Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	id := h.hub.NewTab(access.OwnerPrincipal()).ID()
	tb, drop := h.open(t, "/sessions/"+string(sid)+"/live", id)
	tb.await(t, stream.EventInteraction, `data-call="c1"`, `data-state="pending"`, `action="/sessions/s-ask/questions/c1"`)
	// The card is drawn pending from the fold once question/asked's time plus
	// its timeout has passed, which can be before the service's own timer ends
	// the interaction; disposing the agent first would settle it unavailable
	// (unbound) instead. This test is the timed-out question of flow F4b.
	h.timedOut(t, res.ID)
	drop()
	if err := h.handles[sid].Dispose(bg); err != nil {
		t.Fatal(err)
	}
	if status, body := h.reply(t, sid, "c1", "r1", "yes"); status != http.StatusOK || !strings.Contains(body, `data-state="answered"`) {
		t.Fatalf("question.reply: %d %s", status, body)
	}
	if got := h.answers(t, sid); len(got) != 1 || got[0].ID != "ans-"+res.ID {
		t.Fatalf("new inbox answers = %+v, want one ans-%s", got, res.ID)
	}
	again, _ := h.open(t, "/sessions/"+string(sid)+"/live", id)
	data := again.await(t, stream.EventInteraction, `<div id="interactions"`)
	if !strings.Contains(data, `data-state="answered"`) || strings.Contains(data, `data-state="pending"`) {
		t.Fatalf("reconnect baseline = %s, want the question answered", data)
	}
}

// TestRetryCompletesAnAnswerWhoseFlushFailed: a question.reply whose inbox
// flush fails is 500, and its retry still reaches question.Service.Reply, which
// makes the answer durable: 200, one message, and a restarted host reads the
// question answered.
func TestRetryCompletesAnAnswerWhoseFlushFailed(t *testing.T) {
	const sid session.ID = "s-flush"
	h := askedOnly(t, sid)
	h.flushFails.Store(1)
	if status, body := h.reply(t, sid, "c1", "r1", "yes"); status != http.StatusInternalServerError || !strings.Contains(body, `"code":"web/internal"`) {
		t.Fatalf("reply with a failing flush: %d %s", status, body)
	}
	if status, body := h.reply(t, sid, "c1", "r2", "yes"); status != http.StatusOK || !strings.Contains(body, `data-state="answered"`) {
		t.Fatalf("retry: %d %s", status, body)
	}
	if got := h.answers(t, sid); len(got) != 1 || got[0].ID != "ans-q1" {
		t.Fatalf("inbox answers = %+v, want one ans-q1", got)
	}
	path, dir := h.path, h.dir
	h.stop()
	h = start(t, path, dir)
	if status, body := h.do(t, http.MethodGet, "/sessions/"+string(sid)+"/questions/c1", nil); status != http.StatusOK || !strings.Contains(body, `data-state="answered"`) {
		t.Fatalf("question.read after a restart: %d %s", status, body)
	}
}

// TestStoredReadFailureIsInternal: a failing read of the stored session is 500
// web/internal (and logged), not question/unknown.
func TestStoredReadFailureIsInternal(t *testing.T) {
	const sid session.ID = "s-broken"
	h := askedOnly(t, sid)
	broken := errors.New("disk on fire")
	h.readErr.Store(&broken)
	if status, body := h.do(t, http.MethodGet, "/sessions/"+string(sid)+"/questions/c1", nil); status != http.StatusInternalServerError ||
		!strings.Contains(body, `"code":"web/internal"`) {
		t.Fatalf("question.read over a failing reader: %d %s", status, body)
	}
	h.readErr.Store(nil)
	if status, body := h.do(t, http.MethodGet, "/sessions/"+string(sid)+"/questions/c1", nil); status != http.StatusOK {
		t.Fatalf("question.read once the reader recovers: %d %s", status, body)
	}
}

// TestLiveQuestionCardIsOpenThenPending is flow F4b on a live session: a
// question Ask puts is drawn from the questions fold as its open card, with
// its choices, answered through its interaction; at its deadline it is
// redrawn pending, posting to question.reply, still with its choices.
func TestLiveQuestionCardIsOpenThenPending(t *testing.T) {
	const sid session.ID = "s-live"
	h := start(t, homeDB(t), workDir(t))
	ref, s := h.live(t, sid)
	a, _ := h.agents.Get(sid)
	in, _ := agent.InboxOf(a)
	tb := h.tab(t, "/sessions/"+string(sid)+"/live")
	tb.await(t, stream.EventInteraction, `<div id="interactions"`)
	res, err := h.questions(t).Ask(bg, s, in, question.Question{Agent: ref, Call: "c1", Text: "Ship it?", Choices: []string{"yes", "no"}, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	tb.await(t, stream.EventInteraction, `data-call="c1"`, `data-state="open"`, `action="/interactions/`+res.ID+`"`,
		`<option value="yes">`, `<option value="no">`)
	tb.await(t, stream.EventInteraction, `id="ia-`+res.ID+`"`, `data-state="pending"`, `action="/sessions/s-live/questions/c1"`,
		`<option value="yes">`, `<option value="no">`)
}

// TestBaselineKeepsEveryAnswerableQuestion: a reconnect after more than
// keepBaseline (20) questions timed out unanswered lists every one of them
// pending; the history limit applies only to rows no longer answerable.
func TestBaselineKeepsEveryAnswerableQuestion(t *testing.T) {
	const sid session.ID = "s-many"
	const n = 21
	h := start(t, homeDB(t), workDir(t))
	ref, s := h.live(t, sid)
	a, _ := h.agents.Get(sid)
	in, _ := agent.InboxOf(a)
	svc := h.questions(t)
	for i := 1; i <= n; i++ {
		if _, err := svc.Ask(bg, s, in, question.Question{Agent: ref, Call: fmt.Sprintf("c%d", i), Text: "Ship it?", Timeout: 50 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(10 * time.Second); len(h.reg.PendingAll()) > 0; <-tick.C {
		if time.Now().After(deadline) {
			t.Fatal("the questions did not time out")
		}
	}
	data := h.tab(t, "/sessions/"+string(sid)+"/live").await(t, stream.EventInteraction, `<div id="interactions"`)
	if got := strings.Count(data, `data-state="pending"`); got != n || !strings.Contains(data, `data-call="c1"`) {
		t.Fatalf("baseline lists %d pending questions (c1 %v), want %d: %s", got, strings.Contains(data, `data-call="c1"`), n, data)
	}
}

// TestBaselineFoldFailureIsTold: a stream whose questions fold cannot be read
// tells the tab (a question/unread notice) while still drawing its region, and
// once the log reads again a late answer draws the question answered.
func TestBaselineFoldFailureIsTold(t *testing.T) {
	const sid session.ID = "s-unread"
	h := askedOnly(t, sid)
	broken := errors.New("disk on fire")
	h.readErr.Store(&broken)
	tb := h.tab(t, "/sessions/"+string(sid)+"/live")
	tb.awaitBoth(t, []string{"notice", `data-code="question/unread"`, `role="alert"`}, []string{stream.EventInteraction, `<div id="interactions"`})
	h.readErr.Store(nil)
	if status, body := h.reply(t, sid, "c1", "r1", "yes"); status != http.StatusOK {
		t.Fatalf("question.reply: %d %s", status, body)
	}
	tb.await(t, stream.EventInteraction, `data-call="c1"`, `data-state="answered"`, "Answered: yes")
}

// TestIncrementalFoldFailureIsTold: a live stream whose fold fails to read on
// at a change tells the tab once, keeps what it drew, and reads on from where
// it stopped once the log reads again: the question is redrawn pending, with
// its choices, at its deadline.
func TestIncrementalFoldFailureIsTold(t *testing.T) {
	const sid session.ID = "s-unread-live"
	h := start(t, homeDB(t), workDir(t))
	ref, s := h.live(t, sid)
	a, _ := h.agents.Get(sid)
	in, _ := agent.InboxOf(a)
	tb := h.tab(t, "/sessions/"+string(sid)+"/live")
	tb.await(t, stream.EventInteraction, `<div id="interactions"`)
	broken := errors.New("disk on fire")
	h.readErr.Store(&broken)
	if _, err := h.questions(t).Ask(bg, s, in, question.Question{Agent: ref, Call: "c1", Text: "Ship it?", Choices: []string{"yes"}, Timeout: 500 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	tb.await(t, "notice", `data-code="question/unread"`)
	h.readErr.Store(nil)
	tb.await(t, stream.EventInteraction, `data-call="c1"`, `data-state="pending"`, `action="/sessions/s-unread-live/questions/c1"`, `<option value="yes">`)
}

// TestReplyRefoldFailureInventsNoAnswer: a retried question.reply with a
// different text resyncs the first answer; when the log then cannot be read
// the reply is 500, not a card showing the retry's text, and the question
// reads answered with the first text once the log reads again.
func TestReplyRefoldFailureInventsNoAnswer(t *testing.T) {
	const sid session.ID = "s-refold"
	h := askedOnly(t, sid)
	h.flushFails.Store(1)
	if status, body := h.reply(t, sid, "c1", "r1", "yes"); status != http.StatusInternalServerError {
		t.Fatalf("reply with a failing flush: %d %s", status, body)
	}
	h.armRead.Store(true)
	status, body := h.reply(t, sid, "c1", "r2", "no")
	if status != http.StatusInternalServerError || !strings.Contains(body, `"code":"web/internal"`) || strings.Contains(body, "Answered") {
		t.Fatalf("retry over an unreadable log: %d %s, want 500 and no card", status, body)
	}
	if h.armRead.Load() {
		t.Fatal("the retry did not flush the inbox")
	}
	h.readErr.Store(nil)
	if status, body := h.do(t, http.MethodGet, "/sessions/"+string(sid)+"/questions/c1", nil); status != http.StatusOK ||
		!strings.Contains(body, "Answered: yes") || strings.Contains(body, "Answered: no") {
		t.Fatalf("question.read: %d %s, want answered yes", status, body)
	}
	if got := h.answers(t, sid); len(got) != 1 || got[0].Text != "yes" {
		t.Fatalf("inbox answers = %+v, want one yes", got)
	}
}

// gated holds, once armed, each answer's admission (Inbox) and each close
// (Log) until gate closes, as a slow journal does.
type gated struct {
	question.Inbox
	log   question.Log
	armed *atomic.Bool
	gate  chan struct{}
}

func (g gated) hold() {
	if g.armed.Load() {
		<-g.gate
	}
}

func (g gated) SendWith(ctx context.Context, l agent.List, m agent.InboxMessage, also ...event.Draft) (agent.Receipt, error) {
	g.hold()
	return g.Inbox.SendWith(ctx, l, m, also...)
}

func (g gated) Hand(ctx context.Context, m agent.InboxMessage, cause string, also ...event.Draft) (agent.Receipt, error) {
	g.hold()
	return g.Inbox.Hand(ctx, m, cause, also...)
}

func (g gated) Append(ctx context.Context, d event.Draft) (event.Receipt, error) {
	g.hold()
	return g.log.Append(ctx, d)
}

// TestLiveAnswerAndDenialRedrawFromTheFold is flow F4b on a live session: a
// question answered or denied through interaction.answer, whose settlement
// the log takes only later, is drawn pending (answerable through
// question.reply) until then, and redrawn from the fold, answered with its
// text, once its question/answered is journaled.
func TestLiveAnswerAndDenialRedrawFromTheFold(t *testing.T) {
	for _, tc := range []struct {
		outcome, text, note string
	}{
		{"answered", "yes", "Answered: yes"},
		{"denied", "", "Closed without an answer: declined"},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			sid := session.ID("s-live-" + tc.outcome)
			h := start(t, homeDB(t), workDir(t))
			ref, s := h.live(t, sid)
			a, _ := h.agents.Get(sid)
			in, _ := agent.InboxOf(a)
			tb := h.tab(t, "/sessions/"+string(sid)+"/live")
			tb.await(t, stream.EventInteraction, `<div id="interactions"`)
			g := gated{Inbox: in, log: s, armed: new(atomic.Bool), gate: make(chan struct{})}
			res, err := h.questions(t).Ask(bg, g, g, question.Question{Agent: ref, Call: "c1", Text: "Ship it?", Choices: []string{"yes"}, Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			g.armed.Store(true)
			t.Cleanup(func() {
				select {
				case <-g.gate:
				default:
					close(g.gate)
				}
			})
			region := `id="ia-` + res.ID + `"`
			tb.await(t, stream.EventInteraction, region, `data-state="open"`)
			fields := url.Values{"outcome": {tc.outcome}}
			if tc.text != "" {
				fields.Set("text", tc.text)
			}
			if status, body := h.do(t, http.MethodPost, "/interactions/"+res.ID, fields); status != http.StatusNoContent {
				t.Fatalf("interaction.answer: %d %s", status, body)
			}
			tb.await(t, stream.EventInteraction, region, `data-state="pending"`, `action="/sessions/`+string(sid)+`/questions/c1"`)
			close(g.gate)
			data := tb.await(t, stream.EventInteraction, region, `data-state="answered"`)
			if !containsAll(data, []string{"Ship it?", tc.note}) || strings.Contains(data, "<form") || strings.Contains(data, `data-state="settled"`) {
				t.Fatalf("settled card = %s, want the question answered from the fold (%s)", data, tc.note)
			}
		})
	}
}

// TestPlanReviewCardApprovesAndEndsPlanMode is DH-T-UICONV-22's review half
// (TC-30 gate half): exit_plan_mode's question (intent plan-review) is drawn as
// the plan review card, approve, request changes and dismiss; the approve
// form's fields answer the interaction, and the real exit_plan_mode reads
// them as an approval that ends plan mode by the review.
func TestPlanReviewCardApprovesAndEndsPlanMode(t *testing.T) {
	const sid session.ID = "s-review"
	h := start(t, homeDB(t), workDir(t))
	ref, s := h.live(t, sid)
	a, _ := h.agents.Get(sid)
	in, _ := agent.InboxOf(a)
	pc, err := plan.New(views.New(), h.sessions)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pc.Set(bg, sid, plan.Mode{Active: true, By: plan.ByUI}); err != nil {
		t.Fatal(err)
	}
	qs := h.questions(t)
	exit := plan.NewExit(plan.DefaultConfig(), pc, func() *question.Service { return qs },
		func(agent.Ref) (question.Log, question.Inbox, error) { return s, in, nil })
	tb := h.tab(t, "/sessions/"+string(sid)+"/live")
	tb.await(t, stream.EventInteraction, `<div id="interactions"`)
	type result struct {
		out plan.ExitOut
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := exit.Run(bg, plan.ExitIn{Plan: "# Plan\n\nDraw the docks."}, tools.Run{CallID: "c-exit", Agent: ref})
		done <- result{out, err}
	}()
	card := tb.await(t, stream.EventInteraction, `data-call="c-exit"`, `data-state="open"`)
	m := regexp.MustCompile(`id="ia-([^"]+)" class="ia ia-question"`).FindStringSubmatch(card)
	if m == nil {
		t.Fatalf("no question card: %s", card)
	}
	iid := m[1]
	for _, want := range []string{`id="ia-` + iid + `-approve" name="outcome" value="answered"`, `<input type="hidden" name="text" value="approve">`,
		`id="ia-` + iid + `-changes"`, `name="text" required pattern=`, `id="ia-` + iid + `-dismiss"`, `<input type="hidden" name="text" value="dismiss">`,
		"Approve plan", "Request changes", "Dismiss"} {
		if !strings.Contains(card, want) {
			t.Fatalf("the review card lacks %q: %s", want, card)
		}
	}
	if strings.Contains(card, `-denied"`) {
		t.Fatalf("the review card offers a bare deny: %s", card)
	}
	if status, body := h.do(t, http.MethodPost, "/interactions/"+iid, url.Values{"outcome": {"answered"}, "text": {"approve"}}); status != http.StatusNoContent {
		t.Fatalf("approving: %d %s", status, body)
	}
	select {
	case r := <-done:
		if r.err != nil || !r.out.Approved {
			t.Fatalf("exit_plan_mode = %+v, %v; want approved", r.out, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("exit_plan_mode did not return")
	}
	st, err := pc.State(bg, sid)
	if err != nil || st.Active || st.By != plan.ByReview {
		t.Fatalf("plan state after the approval = %+v, %v; want off by review", st, err)
	}
}
