package interaction_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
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
