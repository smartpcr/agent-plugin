package interaction

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// QuestionDeps are what question.read and question.reply call, looked up on
// each request: the question service, the sessions (live ones are answered
// into, stored ones read), the registry that tells a live interaction, and the
// clock (nil is time.Now). Changed, when set, is called once a late answer is
// journaled, so the interaction streams redraw its card; Log, when set, is told
// every internal failure.
type QuestionDeps struct {
	Questions    func() (*question.Service, bool)
	Sessions     func() (session.Service, bool)
	Interactions func() (human.Registry, bool)
	Now          func() time.Time
	Changed      func()
	Log          func(format string, args ...any)
}

// replyForm is a late answer: its text and the request id of the post.
type replyForm struct {
	Text      string `json:"text,omitempty"`
	RequestID string `json:"requestId" dsh:"min=1"`
}

// QuestionRoutes are question.read and question.reply (architecture.md §5.3):
// GET draws the card of an open, pending or settled question of the session;
// POST answers it late through question.Service.Reply, resuming the session
// first (MayResume) so the answer becomes one message of its inbox. The
// registry route (interaction.answer) is never used for a restored question.
func QuestionRoutes(d QuestionDeps) []web.Route {
	call := access.On(access.Session("sid"), access.Opaque("call"))
	pattern := "/sessions/{sid}/questions/{call}"
	return []web.Route{
		{Name: "question.read", Method: http.MethodGet, Pattern: pattern, Kind: web.Fragment, Access: call, Handle: d.read},
		{Name: "question.reply", Method: http.MethodPost, Pattern: pattern, Kind: web.Action, Access: call, Activation: web.MayResume,
			Form: &replyForm{}, Handle: d.reply},
	}
}

func (d QuestionDeps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// live reports whether the registry holds question id pending.
func (d QuestionDeps) live() func(string) bool {
	var reg human.Registry
	if d.Interactions != nil {
		reg, _ = d.Interactions()
	}
	return pendingIn(reg)
}

// pendingIn reports whether reg (nil: none) holds the item id pending, as read
// now.
func pendingIn(reg human.Registry) func(string) bool {
	var pending []human.Item
	if reg != nil {
		pending = reg.PendingAll()
	}
	return func(id string) bool {
		return slices.ContainsFunc(pending, func(it human.Item) bool { return string(it.ID) == id })
	}
}

// find folds the session's log and finds the question its call asked: a live
// session's own log, else the stored one.
func (d QuestionDeps) find(rq *web.Request) (QuestionItem, session.Session, web.Response) {
	if d.Sessions == nil {
		return QuestionItem{}, nil, noQuestions()
	}
	svc, ok := d.Sessions()
	if !ok || svc == nil {
		return QuestionItem{}, nil, noQuestions()
	}
	sid := session.ID(rq.Session("sid"))
	var rs session.ReadSession
	live, ok := svc.Get(sid)
	if ok {
		rs = live
	} else {
		r, release, err := svc.OpenRead(rq.Context(), sid)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return QuestionItem{}, nil, unknownQuestion()
		case err != nil:
			return QuestionItem{}, nil, d.internal(rq, "read the session", err)
		}
		defer release()
		rs = r
	}
	q, err := ReadQuestions(rq.Context(), rs)
	if err != nil {
		return QuestionItem{}, nil, d.internal(rq, "fold the questions", err)
	}
	it, ok := q.ByCall(rq.Param("call"), d.now(), d.live())
	if !ok {
		return QuestionItem{}, nil, unknownQuestion()
	}
	return it, live, nil
}

func (d QuestionDeps) read(rq *web.Request) web.Response {
	it, _, bad := d.find(rq)
	if bad != nil {
		return bad
	}
	return web.View(questionView, questionOf(rq.Env(), it, false))
}

// reply answers the question late as the request's peer on the ui channel. An
// empty answer is question/invalid (422), a call the session never asked
// question/unknown (404), a settled question question/reply-queued (409),
// whose htmx answer carries the settled card out of band so the losing tab
// shows the answer that won. Every other answer goes to question.Service.Reply,
// so a retry of an answer whose flush failed completes it there. The answer's
// card, folded from the log, is the reply.
func (d QuestionDeps) reply(rq *web.Request) web.Response {
	f, fbad := web.FormAs[*replyForm](rq)
	if fbad != nil {
		return fbad
	}
	if strings.TrimSpace(f.Text) == "" {
		return questionProblem(question.ErrInvalid)
	}
	if d.Questions == nil {
		return noQuestions()
	}
	svc, ok := d.Questions()
	if !ok || svc == nil {
		return noQuestions()
	}
	it, live, bad := d.find(rq)
	switch {
	case bad != nil:
		return bad
	case live == nil:
		return &web.Problem{Status: http.StatusServiceUnavailable, Key: msg.QuestionNoService, RetryAfter: 1}
	}
	by := human.Actor{Channel: human.Channel(Channel), Name: rq.Principal().Kind, Peer: human.PeerRef(rq.Peer().ID())}
	_, err := svc.Reply(rq.Context(), it.ID, by, f.Text)
	if errors.Is(err, question.ErrUnknown) && it.State == QuestionAnswered {
		err = question.ErrReplyQueued // settled in the log, unknown to the service
	}
	switch {
	case errors.Is(err, question.ErrReplyQueued):
		p := questionProblem(err)
		if now, _, bad := d.find(rq); bad == nil && now.State == QuestionAnswered {
			if card, cerr := QuestionCard(rq.Env(), now, true); cerr == nil {
				p.OOB = card
			}
		}
		return p
	case err != nil:
		p := questionProblem(err)
		if p.Status == http.StatusInternalServerError {
			d.log(rq, "reply", err)
		}
		return p
	}
	if d.Changed != nil {
		d.Changed()
	}
	// The card is the answer the log holds: Reply may have resynced an earlier
	// answer rather than f.Text, so a log that cannot be read is its failure.
	now, _, bad := d.find(rq)
	if bad != nil {
		return bad
	}
	return web.View(questionView, questionOf(rq.Env(), now, false))
}

// internal is the 500 of a failure the request cannot name, told to Log.
func (d QuestionDeps) internal(rq *web.Request, what string, err error) *web.Problem {
	d.log(rq, what, err)
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func (d QuestionDeps) log(rq *web.Request, what string, err error) {
	if d.Log != nil {
		d.Log("%s %s: %s: %v", rq.Route(), rq.RequestID(), what, err)
	}
}

// questionProblem maps the question service's errors (architecture.md §5.3).
func questionProblem(err error) *web.Problem {
	switch {
	case errors.Is(err, question.ErrReplyQueued):
		return &web.Problem{Status: http.StatusConflict, Code: web.CodeReplyQueued, Key: msg.QuestionReplyQueued}
	case errors.Is(err, question.ErrUnknown):
		return unknownQuestion()
	case errors.Is(err, question.ErrInvalid):
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeQuestionInvalid, Key: msg.QuestionInvalid}
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func unknownQuestion() *web.Problem {
	return &web.Problem{Status: http.StatusNotFound, Code: web.CodeQuestionUnknown, Key: msg.QuestionUnknown}
}

func noQuestions() *web.Problem {
	return &web.Problem{Status: http.StatusServiceUnavailable, Key: msg.QuestionNoService, RetryAfter: 1}
}

// QuestionsName is the catalogue name of QuestionsComponent.
const QuestionsName = "ui.interaction.questions"

// QuestionsComponent is ui.interaction.questions: it uses the tree's question
// service (question.Key), or provides one over the human registry, binds it to
// the agent lifecycle (question.Service.Bind: a resumed session's unanswered
// questions are restored over its inbox) and registers question.read and
// question.reply on host.web.
var QuestionsComponent = cordis.Define(QuestionsName, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, ok := question.Key.Lookup(ctx)
	if !ok || svc == nil {
		reg, _ := human.Key.Lookup(ctx)
		svc = question.New(question.Config{Registry: reg, Owner: ctx})
		if _, err := ctx.Effect("question service", func() (cordis.Disposer, error) {
			return func() error { svc.Close(); return nil }, nil
		}); err != nil {
			return err
		}
		if _, err := question.Key.Provide(ctx, svc); err != nil {
			return err
		}
	}
	if _, err := svc.Bind(ctx, sessions); err != nil {
		return err
	}
	changed := func() {
		if a, ok := AnswererKey.Lookup(ctx); ok && a != nil {
			a.Touch()
		}
	}
	// A question answered or denied through interaction.answer is journaled
	// after its interaction settles: the streams read the fold again then.
	if _, err := ctx.Effect("question settlements", func() (cordis.Disposer, error) {
		stop := svc.OnSettled(func(string) { changed() })
		return func() error { stop(); return nil }, nil
	}); err != nil {
		return err
	}
	d := QuestionDeps{
		Questions:    func() (*question.Service, bool) { return svc, true },
		Sessions:     func() (session.Service, bool) { return sessions, true },
		Interactions: func() (human.Registry, bool) { return human.Key.Lookup(ctx) },
		Changed:      changed,
		Log:          ctx.Logger().Errorf,
	}
	_, err = routes.Handle(ctx, QuestionRoutes(d)...)
	return err
}, cordis.WithInject(web.Key.Name(), session.Key.Name()))
