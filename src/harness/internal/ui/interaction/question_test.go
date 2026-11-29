package interaction_test

import (
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
)

// stamped is the draft of p as the event at seq committed at ms.
func stamped[T any](t *testing.T, typ *event.Type[T], p T, seq event.Seq, ms int64) event.Event {
	t.Helper()
	d, err := typ.Draft(p)
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.Stamp(seq, ms)
	if err != nil {
		t.Fatal(err)
	}
	return event.Of(r)
}

// TestQuestionCardRetargetsAtDeadline is TC-12g: an open question card answers
// the live interaction; once its deadline passes the card re-rendered from the
// fold reads pending and posts to question.reply, not /interactions/{iid}; an
// answered one shows its answer and no form. Each is pinned in
// testdata/question-*.golden.
func TestQuestionCardRetargetsAtDeadline(t *testing.T) {
	asked := time.UnixMilli(1_700_000_000_000)
	q := interaction.NewQuestions("s1")
	q.Apply(stamped(t, question.AskedType, question.Asked{ID: "q1", Agent: "s1#1", Call: "c1",
		Question: "Deploy to prod?", Choices: []string{"yes", "no"}, Timeout: 60_000}, 1, asked.UnixMilli()))

	render := func(now time.Time, live func(string) bool) (interaction.QuestionItem, string) {
		t.Helper()
		it, ok := q.ByCall("c1", now, live)
		if !ok {
			t.Fatal("c1 not in the fold")
		}
		html, err := interaction.QuestionCard(en, it, false)
		if err != nil {
			t.Fatal(err)
		}
		return it, html.String()
	}
	always := func(string) bool { return true }

	it, open := render(asked.Add(30*time.Second), always)
	if it.State != interaction.QuestionOpen || it.ID != "q1" || it.Session != "s1" || it.Text != "Deploy to prod?" {
		t.Fatalf("before the deadline: %+v", it)
	}
	if !strings.Contains(open, `action="/interactions/q1"`) || strings.Contains(open, "/questions/") {
		t.Errorf("an open card answers the live interaction:\n%s", open)
	}
	golden.Assert(t, "question-open", open+"\n")

	it, pending := render(asked.Add(60*time.Second), always)
	if it.State != interaction.QuestionPending {
		t.Fatalf("at the deadline: state %q, want pending", it.State)
	}
	if !strings.Contains(pending, `action="/sessions/s1/questions/c1"`) || strings.Contains(pending, "/interactions/") ||
		!strings.Contains(pending, `data-state="pending"`) {
		t.Errorf("a pending card posts to question.reply:\n%s", pending)
	}
	golden.Assert(t, "question-pending", pending+"\n")

	// A question no live interaction carries (the host restarted) is pending
	// before its deadline too: /interactions/{iid} could not answer it.
	if it, _ := render(asked.Add(time.Second), func(string) bool { return false }); it.State != interaction.QuestionPending {
		t.Errorf("with no live interaction: state %q, want pending", it.State)
	}

	q.Apply(stamped(t, question.AnsweredType, question.Answered{ID: "q1", Call: "c1", Outcome: question.OutcomeAnswered,
		Text: "yes", By: question.By{Principal: "owner", Channel: "ui"}, Message: "ans-q1"}, 2, asked.Add(2*time.Minute).UnixMilli()))
	it, answered := render(asked.Add(3*time.Minute), always)
	if it.State != interaction.QuestionAnswered || it.Answer != "yes" {
		t.Fatalf("after the answer: %+v", it)
	}
	if strings.Contains(answered, "<form") {
		t.Errorf("an answered card has no form:\n%s", answered)
	}
	golden.Assert(t, "question-answered", answered+"\n")
}

// TestLateQuestionDrawnPendingInList: a question item whose interaction ended at
// its deadline (cancelled) is drawn in the region as its pending card, posting
// to question.reply, instead of a settled row.
func TestLateQuestionDrawnPendingInList(t *testing.T) {
	it := interaction.Build(human.Item{ID: "q1", Kind: human.KindQuestion, Session: "s1", Call: "c1",
		Payload: question.Prompt{Question: "Deploy?", Call: "c1"}})
	html, err := interaction.List(en, []interaction.Row{{Item: it, Settled: true, Why: human.Reason(human.OutcomeCancelled)}})
	if err != nil {
		t.Fatal(err)
	}
	s := html.String()
	if !strings.Contains(s, `data-state="pending"`) || !strings.Contains(s, `action="/sessions/s1/questions/c1"`) {
		t.Errorf("a timed-out question is not drawn as its pending card:\n%s", s)
	}
}
