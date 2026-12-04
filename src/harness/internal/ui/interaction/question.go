package interaction

import (
	"context"
	"net/url"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// QuestionState is where a question of the model stands (flow F4b).
type QuestionState string

// The question states.
const (
	// QuestionOpen: asked, before its deadline; answered through the live
	// interaction (interaction.answer).
	QuestionOpen QuestionState = "open"
	// QuestionPending: the deadline passed (or no live interaction carries it),
	// still answerable through question.reply.
	QuestionPending QuestionState = "pending"
	// QuestionAnswered: settled, by an answer or a close with none.
	QuestionAnswered QuestionState = "answered"
)

// QuestionItem is one question of a session as the questions fold keeps it.
type QuestionItem struct {
	Call    string
	ID      string
	Session session.ID
	Text    string
	Choices []string
	Intent  string
	State   QuestionState
	// Deadline is when the asking call stops waiting: the asked event's time
	// plus its timeout; zero when the log gives neither.
	Deadline time.Time
	// Outcome and Answer are the settlement of an answered question.
	Outcome question.Outcome
	Answer  string
}

// Questions is the questions fold of one session over question/asked and
// question/answered, in the order the questions were asked.
type Questions struct {
	sid   session.ID
	items []QuestionItem
	byID  map[string]int
}

// NewQuestions is the empty fold of session sid.
func NewQuestions(sid session.ID) *Questions {
	return &Questions{sid: sid, byID: map[string]int{}}
}

// Apply folds ev; other events change nothing.
func (q *Questions) Apply(ev event.Event) {
	switch ev.Type() {
	case question.AskedType.Name():
		a, err := question.AskedType.As(ev)
		if err != nil {
			return
		}
		it := QuestionItem{Call: a.Call, ID: a.ID, Session: q.sid, Text: a.Question, Choices: a.Choices, Intent: a.Intent, State: QuestionOpen}
		if ev.Time() > 0 && a.Timeout > 0 {
			it.Deadline = time.UnixMilli(ev.Time() + a.Timeout)
		}
		if i, ok := q.byID[a.ID]; ok {
			q.items[i] = it
			return
		}
		q.byID[a.ID] = len(q.items)
		q.items = append(q.items, it)
	case question.AnsweredType.Name():
		a, err := question.AnsweredType.As(ev)
		if err != nil {
			return
		}
		if i, ok := q.byID[a.ID]; ok {
			q.items[i].State, q.items[i].Outcome, q.items[i].Answer = QuestionAnswered, a.Outcome, a.Text
		}
	}
}

// Items are the questions as of now. An unanswered question is open before
// its deadline while live reports its interaction pending (nil: always), and
// pending otherwise.
func (q *Questions) Items(now time.Time, live func(id string) bool) []QuestionItem {
	out := make([]QuestionItem, len(q.items))
	for i, it := range q.items {
		out[i] = stateAt(it, now, live)
	}
	return out
}

// ByCall is the latest question the call asked, as of now.
func (q *Questions) ByCall(call string, now time.Time, live func(id string) bool) (QuestionItem, bool) {
	for i := len(q.items) - 1; i >= 0; i-- {
		if q.items[i].Call == call {
			return stateAt(q.items[i], now, live), true
		}
	}
	return QuestionItem{}, false
}

func stateAt(it QuestionItem, now time.Time, live func(string) bool) QuestionItem {
	if it.State == QuestionAnswered {
		return it
	}
	it.State = QuestionOpen
	if (!it.Deadline.IsZero() && !now.Before(it.Deadline)) || (live != nil && !live(it.ID)) {
		it.State = QuestionPending
	}
	return it
}

// ReadQuestions folds every event of rs.
func ReadQuestions(ctx context.Context, rs session.ReadSession) (*Questions, error) {
	q := NewQuestions(rs.ID())
	const page = 256
	for from, n := event.Offset(0), rs.Len(); from < n; from += page {
		evs, err := rs.Read(ctx, from, page)
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			q.Apply(ev)
		}
	}
	return q, nil
}

type questionData struct {
	Region    string
	ID        string
	Call      string
	State     QuestionState
	Outcome   string
	Title     kit.Text
	Note      kit.Text
	HasNote   bool
	Action    string
	Live      bool
	Token     string
	RequestID string
	Choices   []string
	// Review draws an open plan review (plan.IntentReview) as its three
	// answers: approve, request changes with what to change, and dismiss.
	Review bool
	OOB    bool
	Append bool
}

var questionView = ui.Register[questionData]("question/late", views)

// QuestionCard is it drawn as its card in region Region(it.ID): an open
// question's form answers the live interaction (/interactions/{iid}); a pending
// one's posts to question.reply (/sessions/{sid}/questions/{call}) and is
// replaced by the answer's card; an answered one shows its settlement. oob
// draws it as a stream replacement of the region.
func QuestionCard(env ui.Req, it QuestionItem, oob bool) (ui.SafeHTML, error) {
	return questionView.HTML(env, questionOf(env, it, oob))
}

// lateCard is a question's card drawn by a stream, pending (its interaction
// ended at its deadline) or answered (late): a replacement of its region, or,
// when the region never reached the tab (appendRow), appended to #interactions
// in its place.
func lateCard(env ui.Req, it QuestionItem, appendRow bool) (ui.SafeHTML, error) {
	d := questionOf(env, it, !appendRow)
	d.Append = appendRow
	return questionView.HTML(env, d)
}

func questionOf(env ui.Req, it QuestionItem, oob bool) questionData {
	d := questionData{Region: Region(human.ID(it.ID)), ID: it.ID, Call: it.Call, State: it.State, Title: kit.Verbatim(it.Text),
		Token: env.FormToken, Choices: it.Choices, OOB: oob}
	switch it.State {
	case QuestionOpen:
		d.Action, d.Live = "/interactions/"+url.PathEscape(it.ID), true
		d.Review = it.Intent == plan.IntentReview
	case QuestionPending:
		d.Action = QuestionPath(it.Session, it.Call)
		d.RequestID = "qr-" + it.ID
		d.Note, d.HasNote = kit.Msg(msg.QuestionPending), true
	case QuestionAnswered:
		d.Outcome = string(it.Outcome)
		if it.Outcome == question.OutcomeAnswered {
			d.Note = kit.Msg(msg.QuestionAnsweredAs, it.Answer)
		} else {
			d.Note = kit.Msg(msg.QuestionClosed, string(it.Outcome))
		}
		d.HasNote = true
	}
	return d
}

// QuestionPath is question.read's and question.reply's path for call of sid.
func QuestionPath(sid session.ID, call string) string {
	return "/sessions/" + url.PathEscape(string(sid)) + "/questions/" + url.PathEscape(call)
}

// lateQuestion is the question card a question item settled for why is drawn
// as instead of its settled row: a question whose interaction ended at its
// deadline (cancelled) is still answerable, through question.reply.
func lateQuestion(it Item, why human.Reason) (QuestionItem, bool) {
	if it.Kind != human.KindQuestion || why != human.Reason(human.OutcomeCancelled) || it.Call == "" {
		return QuestionItem{}, false
	}
	return questionItem(it, QuestionPending), true
}

// questionItem is the question item it carries, in state.
func questionItem(it Item, state QuestionState) QuestionItem {
	return QuestionItem{Call: it.Call, ID: string(it.ID), Session: it.Session, Text: it.Text, Choices: it.Choices, Intent: it.Intent, State: state}
}
