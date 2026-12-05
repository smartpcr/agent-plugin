package interaction

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// GrantSource is where the strip reads a session's live grants: the grant
// table and the live agent of a session. Either may be missing (nil, false),
// and the strip is then not drawn.
type GrantSource func() (*approval.Grants, agent.Registry, bool)

// QuestionFeed opens the log a session stream folds its questions from: the
// live session's, or with stored the stored one when it is not live. nil (and
// no error) when there is none to read; release ends a stored read.
type QuestionFeed func(ctx context.Context, sid session.ID, stored bool) (rs session.ReadSession, release func(), err error)

// Source is SessionSource with no questions fold.
func Source(reg human.Registry, a *Answerer, grants GrantSource) stream.Source {
	return SessionSource(reg, a, grants, nil, nil)
}

// SessionSource is the "interaction" topic (stream.EventInteraction, a State class).
// Each stream's always-on subscription sends as its baseline the whole
// #interactions region (List): the settled items the answerer remembers and
// every pending item of the "ui" channel in reg (on a session stream only
// those listed in that session's region: its own agent's and its subagents',
// by their root). It then appends each item that arrives and redraws an item
// it drew as the settled row once it settles, whichever tab answered. A
// reconnect attaches again and so replaces the region whole. A session stream
// also draws the grant strip of the session's live incarnation and redraws it
// on each change of the grant table. With a feed, a session stream draws its
// questions from the questions fold over its log (flow F4b): the baseline
// lists each one the registry no longer holds (a question restored after a
// restart, pending, or answered) in the state the log gives it, and a question
// answered late is redrawn answered. Every question is drawn as its card from
// the fold: open, with its choices, while its interaction is live, and pending,
// posting to question.reply, once its deadline passes. A fold that cannot be
// read is told to log (nil: not logged) and to the tab as a question/unread
// notice; the region keeps what it last drew, and the next change reads again
// from where the fold stopped.
func SessionSource(reg human.Registry, a *Answerer, grants GrantSource, feed QuestionFeed, log func(format string, args ...any)) stream.Source {
	return stream.Source{Topic: stream.EventInteraction, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" || stream.Attention(sub) {
				return nil
			}
			d := &drawer{reg: reg, a: a, sub: sub, drawn: map[human.ID]*slot{}, shown: map[human.ID]QuestionState{}, log: log}
			if sub.Session() != "" {
				d.feed = feed
			}
			changed := a.Changed()
			var grantChanged chan struct{}
			if sub.Session() != "" && grants != nil {
				if g, agents, ok := grants(); ok && g != nil {
					grantChanged = make(chan struct{}, 1)
					cancel := g.Subscribe(func() {
						select {
						case grantChanged <- struct{}{}:
						default:
						}
					})
					d.strip = func() { d.drawStrip(g, agents) }
					go func() { <-sub.Context().Done(); cancel() }()
				}
			}
			d.baseline()
			if d.strip != nil {
				d.strip()
			}
			go func() {
				for {
					select {
					case <-sub.Context().Done():
						return
					case <-changed:
						changed = a.Changed()
						d.items()
					case <-grantChanged:
						d.strip()
					}
				}
			}()
			return nil
		}}
}

// drawer is one subscription's drawing; only its goroutine changes drawn.
// drawn holds a slot for every item it drew, so an item is drawn pending once.
type drawer struct {
	reg   human.Registry
	a     *Answerer
	sub   stream.Subscription
	drawn map[human.ID]*slot
	strip func()
	// feed, fold and next are a session stream's questions fold: the log it
	// reads, what it folded and the offset it reads on from; qs is the fold as
	// last read. shown is the state each question was last drawn in. unread
	// is set while the fold fails to read (told once), and stale while the
	// questions of a stored log are not yet drawn.
	feed   QuestionFeed
	fold   *Questions
	next   event.Offset
	qs     map[human.ID]QuestionItem
	shown  map[human.ID]QuestionState
	log    func(format string, args ...any)
	unread bool
	stale  bool
}

// slot is one drawn item's region. sent is set by the render that writes the
// pending form to the tab; the stream coalesces a region to its latest value,
// so an item settled before its form went out is appended settled instead of
// replacing an element the tab never had.
type slot struct {
	settled bool
	sent    atomic.Bool
}

// rooter is the human registry's Root (registry.go): the agent at the end of
// a Via chain.
type rooter interface {
	Root(agent.Ref) (agent.Ref, bool)
}

// root is the session whose region lists an item of the agent ref asking in
// session own: its root's, so a subagent's request is listed in the root
// session's region; own when the chain has no root.
func (d *drawer) root(ref agent.Ref, own session.ID) session.ID {
	return rootOf(d.reg, ref, own)
}

func rootOf(reg human.Registry, ref agent.Ref, own session.ID) session.ID {
	if r, ok := reg.(rooter); ok {
		if ref, ok := r.Root(ref); ok {
			return ref.Session
		}
	}
	return own
}

// baseline replaces the whole interaction region with what the session may
// show now: the settled items the answerer remembers (every question still
// answerable, and at most keepBaseline others, the latest) and every pending
// item, each drawn once, laid over with the questions fold. Every attachment
// sends it, so a reconnected tab whose page kept its region loses a row drawn
// twice and the form of an item settled while it was away. Every item read is
// marked drawn, listed or not, so a later items appends none of them again.
func (d *drawer) baseline() {
	pending, settled := d.fresh()
	qs, ok := d.questions(true)
	d.stale = !ok
	for _, r := range settled {
		s := &slot{settled: true}
		s.sent.Store(true)
		d.drawn[r.Item.ID] = s
	}
	for _, r := range pending {
		s := &slot{}
		s.sent.Store(true)
		d.drawn[r.Item.ID] = s
	}
	rows := d.withQuestions(append(d.trim(settled), pending...), qs)
	d.sub.Replace("#"+Container, func() (ui.SafeHTML, error) { return List(d.sub.Env(), rows) })
}

// trim keeps of settled, in order, every question still answerable (timed
// out, and not answered in the fold) and the latest keepBaseline others.
func (d *drawer) trim(settled []Row) []Row {
	var out []Row
	others := 0
	for i := len(settled) - 1; i >= 0; i-- {
		r := settled[i]
		if _, late := lateQuestion(r.Item, r.Why); !late || d.qs[r.Item.ID].State == QuestionAnswered {
			if others++; others > keepBaseline {
				continue
			}
		}
		out = append(out, r)
	}
	slices.Reverse(out)
	return out
}

// questions is the session's questions as of now, folded on from where the
// drawer last read: stored reads a session that is not live (a baseline), else
// only a live one is read and the fold is kept as last read. ok is false when
// the fold could not be read on; that is reported, and the items are the fold
// as far as it read. nil without a feed or anything ever read.
func (d *drawer) questions(stored bool) (qs []QuestionItem, ok bool) {
	if d.feed == nil {
		return nil, true
	}
	ctx := d.sub.Context()
	rs, release, err := d.feed(ctx, d.sub.Session(), stored)
	if release != nil {
		defer release()
	}
	if err == nil && rs != nil {
		if d.fold == nil {
			d.fold = NewQuestions(d.sub.Session())
		}
		err = d.readOn(ctx, rs)
	}
	switch {
	case err != nil:
		d.report(err)
	case rs != nil:
		d.unread = false
	}
	if d.fold == nil {
		return nil, err == nil
	}
	qs = d.fold.Items(time.Now(), pendingIn(d.reg))
	d.qs = make(map[human.ID]QuestionItem, len(qs))
	for _, q := range qs {
		d.qs[human.ID(q.ID)] = q
	}
	return qs, err == nil
}

// readOn folds rs from d.next to its end; what it read stays folded on a
// failure, and the next read goes on from there.
func (d *drawer) readOn(ctx context.Context, rs session.ReadSession) error {
	for n := rs.Len(); d.next < n; {
		evs, err := rs.Read(ctx, d.next, 256)
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			return nil
		}
		for _, ev := range evs {
			d.fold.Apply(ev)
		}
		d.next += event.Offset(len(evs))
	}
	return nil
}

// report tells a failure to read the questions fold to log, and, once until
// the fold reads again, to the tab as a question/unread notice.
func (d *drawer) report(err error) {
	if d.log != nil {
		d.log("ui.interaction: questions of session %s: %v", d.sub.Session(), err)
	}
	if d.unread {
		return
	}
	d.unread = true
	if html, herr := unreadView.HTML(d.sub.Env(), struct{}{}); herr == nil {
		d.sub.Notify(stream.Event{Data: html})
	}
}

// card is the question item it as the fold has it (its choices and its
// settlement), drawn in state unless the fold has it pending or answered;
// the item itself when the fold lacks it.
func (d *drawer) card(it Item, state QuestionState) QuestionItem {
	q, ok := d.qs[it.ID]
	if !ok {
		return questionItem(it, state)
	}
	if q.State == QuestionOpen {
		q.State = state
	}
	return q
}

// questionSettling is the state a question's card is drawn in while its
// interaction settled answered or denied but the log lacks its settlement:
// the question service is still settling it from the registry's answer, so
// the card offers no form (a question.reply now would take the question from
// that answer) until the fold has it answered and redraws it.
const questionSettling QuestionState = "settling"

// unsettled is the state a question the fold has unanswered is drawn in once
// its interaction settled for why: pending (answerable through question.reply)
// when it ended at its deadline (cancelled, lateQuestion's rule), else settling.
func unsettled(why human.Reason) QuestionState {
	if why == human.Reason(human.OutcomeCancelled) {
		return QuestionPending
	}
	return questionSettling
}

// settledCard is the card a question item whose interaction settled for why
// is drawn as: the fold's, answered once the log holds its settlement and
// until then pending or settling (unsettled); without the fold, a timed-out
// question pending (lateQuestion). false: drawn as a settled row.
func (d *drawer) settledCard(it Item, why human.Reason) (QuestionItem, bool) {
	if it.Kind != human.KindQuestion {
		return QuestionItem{}, false
	}
	if q, ok := d.qs[it.ID]; ok && it.Call != "" {
		if q.State != QuestionAnswered {
			q.State = unsettled(why)
		}
		return q, true
	}
	return lateQuestion(it, why)
}

// withQuestions lays the questions fold over a baseline's rows: each question
// row is drawn as its card from the fold (answered whatever the answerer
// remembers), and each question the registry no longer holds and rows lack
// (restored after a restart) is listed first, pending or answered (at most
// keepBaseline of those answered, the latest).
func (d *drawer) withQuestions(rows []Row, qs []QuestionItem) []Row {
	for i, r := range rows {
		if r.Item.Kind != human.KindQuestion {
			continue
		}
		if q, ok := d.qs[r.Item.ID]; ok {
			switch {
			case q.State == QuestionAnswered:
				rows[i] = Row{Item: r.Item, Settled: true, Question: &q}
			case r.Settled:
				// Timed out: answerable through question.reply. Answered or
				// denied through its interaction but not yet journaled:
				// settling, with no form, until the log has its settlement.
				q.State = unsettled(r.Why)
				rows[i].Question = &q
			default:
				rows[i].Question = &q
			}
		}
		d.mark(rows[i])
	}
	var early []Row
	answered := 0
	for i := len(qs) - 1; i >= 0; i-- {
		q, id := qs[i], human.ID(qs[i].ID)
		if _, drawn := d.drawn[id]; drawn || q.State == QuestionOpen {
			continue
		}
		if q.State == QuestionAnswered {
			if answered++; answered > keepBaseline {
				continue
			}
		}
		s := &slot{settled: true}
		s.sent.Store(true)
		d.drawn[id], d.shown[id] = s, q.State
		early = append(early, Row{Item: Item{ID: id, Kind: human.KindQuestion, Call: q.Call, Session: q.Session, Text: q.Text}, Settled: true, Question: &q})
	}
	slices.Reverse(early)
	return append(early, rows...)
}

// rowState is the state a question's row is drawn in.
func rowState(r Row) QuestionState {
	switch _, late := lateQuestion(r.Item, r.Why); {
	case r.Question != nil:
		return r.Question.State
	case r.Settled && late:
		return QuestionPending
	case r.Settled:
		return QuestionAnswered
	}
	return QuestionOpen
}

// syncQuestions draws what the questions fold changed since the drawer last
// drew: a drawn question whose state moved on (past its deadline, or answered)
// is redrawn as its card in the new state, and one the drawer never drew is
// appended once it is answered or past its deadline (with all, once it is not
// open: the questions a baseline that could not read the fold lacks). An open
// one, or a pending one before its deadline, is otherwise the registry's to
// draw.
func (d *drawer) syncQuestions(qs []QuestionItem, all bool) {
	now := time.Now()
	for _, q := range qs {
		id, q := human.ID(q.ID), q
		s, drawn := d.drawn[id]
		switch {
		case !drawn && (q.State == QuestionAnswered ||
			(q.State == QuestionPending && (all || !q.Deadline.IsZero() && !now.Before(q.Deadline)))):
			s = &slot{settled: true}
			d.drawn[id] = s
		case drawn && d.shown[id] == questionSettling && q.State != QuestionAnswered:
			// The registry settled it answered or denied: only the fold's
			// settlement redraws it, never as pending.
			continue
		case drawn && q.State != QuestionOpen && d.shown[id] != q.State:
			if q.State == QuestionAnswered {
				s.settled = true
			}
		default:
			continue
		}
		d.shown[id] = q.State
		d.sub.Replace("#"+Region(id), func() (ui.SafeHTML, error) { return lateCard(d.sub.Env(), q, !s.sent.Swap(true)) })
	}
}

// keepBaseline is the most settled rows a baseline lists.
const keepBaseline = 20

// fresh is every item of the region the drawer has not drawn yet, as drawn by
// the answerer: those reg holds pending, and the settled ones the answerer
// remembers. Pending is read first and the remembered settlements after, so
// an item that settles meanwhile is either found settled when it is looked up
// or among the settlements; none is missed. An item settled after its lookup
// is drawn pending and redrawn at the change its settlement signals.
func (d *drawer) fresh() (pending, settled []Row) {
	sid := d.sub.Session()
	read := map[human.ID]bool{}
	for _, it := range d.reg.PendingAll() {
		if _, drawn := d.drawn[it.ID]; drawn {
			continue
		}
		root := d.root(it.To.Agent, it.Session)
		if sid != "" && root != sid {
			continue
		}
		b, done, why, ok := d.a.rooted(it.ID, root)
		if !ok {
			continue
		}
		read[it.ID] = true
		if done {
			settled = append(settled, Row{Item: b, Settled: true, Why: why})
		} else {
			pending = append(pending, Row{Item: b})
		}
	}
	for _, r := range d.a.Recent() {
		if _, drawn := d.drawn[r.Item.ID]; drawn || read[r.Item.ID] {
			continue
		}
		if sid != "" && d.root(r.Item.Agent, r.Item.Root) != sid {
			continue
		}
		settled = append(settled, r)
	}
	return pending, settled
}

// items draws what changed since the drawer last drew: each new pending item
// appended, each new settlement of an item it never drew appended settled,
// each drawn item that settled redrawn settled, and what the questions fold
// changed (syncQuestions). A question is drawn as its card from the fold.
func (d *drawer) items() {
	stale := d.stale
	qs, ok := d.questions(stale)
	d.stale = stale && !ok
	pending, settled := d.fresh()
	for _, r := range pending {
		b, s := r.Item, &slot{}
		d.drawn[b.ID] = s
		if b.Kind == human.KindQuestion {
			q := d.card(b, QuestionOpen)
			d.shown[b.ID] = q.State
			d.sub.Replace("#"+Region(b.ID), func() (ui.SafeHTML, error) {
				s.sent.Store(true)
				return lateCard(d.sub.Env(), q, true)
			})
			continue
		}
		d.sub.Replace("#"+Region(b.ID), func() (ui.SafeHTML, error) {
			s.sent.Store(true)
			return Pending(d.sub.Env(), b)
		})
	}
	for _, r := range settled {
		id, why, s := r.Item.ID, r.Why, &slot{settled: true}
		s.sent.Store(true)
		d.drawn[id] = s
		d.mark(r)
		if q, ok := d.settledCard(r.Item, why); ok {
			d.shown[id] = q.State
			d.sub.Replace("#"+Region(id), func() (ui.SafeHTML, error) { return lateCard(d.sub.Env(), q, true) })
			continue
		}
		d.sub.Replace("#"+Region(id), func() (ui.SafeHTML, error) { return Settled(d.sub.Env(), id, why, true) })
	}
	for id, s := range d.drawn {
		if s.settled {
			continue
		}
		if it, settled, why, _ := d.a.Lookup(id); settled {
			s.settled = true
			d.mark(Row{Item: it, Settled: true, Why: why})
			if q, ok := d.settledCard(it, why); ok {
				d.shown[id] = q.State
				d.sub.Replace("#"+Region(id), func() (ui.SafeHTML, error) {
					return lateCard(d.sub.Env(), q, !s.sent.Swap(true))
				})
				continue
			}
			d.sub.Replace("#"+Region(id), func() (ui.SafeHTML, error) {
				return Settled(d.sub.Env(), id, why, !s.sent.Swap(true))
			})
		}
	}
	d.syncQuestions(qs, stale && ok)
}

// mark notes the state a question's row r was drawn in.
func (d *drawer) mark(r Row) {
	if r.Item.Kind == human.KindQuestion {
		d.shown[r.Item.ID] = rowState(r)
	}
}

func (d *drawer) drawStrip(g *approval.Grants, agents agent.Registry) {
	sid := d.sub.Session()
	var list []approval.Grant
	if ag, ok := agents.Get(sid); ok {
		list = g.List(ag.Ref())
	}
	d.sub.Replace("#"+StripID, func() (ui.SafeHTML, error) { return Strip(d.sub.Env(), sid, list) })
}

// Name is the component's catalogue name; GrantsName the grant notices'.
const (
	Name       = "ui.interaction"
	GrantsName = "ui.interaction.grants"
)

// Seat is the interaction region's place beneath every page's view
// (shell.RegionMain), before a session's composer: the empty #interactions,
// which each stream's baseline replaces whole, and on a session page the grant
// strip's place, which its session stream fills.
func Seat() shell.Contribution {
	return shell.Contribution{Region: shell.RegionMain, ID: Name, Order: 10,
		Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return seatView.HTML(rq, sc.Session != "")
		}}
}

// Component is ui.interaction: it registers a fresh Answerer as the human
// registry's "ui" answerer and its Source with the stream hub, reading grants
// from the approval service and the live agents when they are loaded, and its
// Seat on ui.shell, and its AttentionSource, titled by session.title when it is loaded. Unloading it settles the items it holds unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := human.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := sh.Contribute(ctx, Seat()); err != nil {
		return err
	}
	a := NewAnswerer()
	if _, err := reg.RegisterAnswerer(ctx, Channel, a); err != nil {
		return err
	}
	if _, err := AnswererKey.Provide(ctx, a); err != nil {
		return err
	}
	feed := func(rctx context.Context, sid session.ID, stored bool) (session.ReadSession, func(), error) {
		svc, ok := session.Key.Lookup(ctx)
		if !ok || svc == nil {
			return nil, nil, nil
		}
		if s, ok := svc.Get(sid); ok {
			return s, nil, nil
		}
		if !stored {
			return nil, nil, nil
		}
		return svc.OpenRead(rctx, sid)
	}
	if err := hub.Register(ctx, SessionSource(reg, a, func() (*approval.Grants, agent.Registry, bool) {
		svc, ok := approval.Key.Lookup(ctx)
		if !ok || svc == nil || svc.Grants() == nil {
			return nil, nil, false
		}
		agents, ok := agent.Agents.Lookup(ctx)
		return svc.Grants(), agents, ok && agents != nil
	}, feed, ctx.Logger().Errorf)); err != nil {
		return err
	}
	att := NewAttention(reg, a, func(rctx context.Context, sid session.ID) string {
		svc, ok := title.Key.Lookup(ctx)
		if !ok || svc == nil {
			return ""
		}
		t, err := svc.Get(rctx, sid)
		if err != nil {
			return ""
		}
		return t.Text
	})
	// A root session's turn/end is a finished turn the browser may be told of;
	// a subagent's turns are part of its root's, and the closer written when a
	// log the host died in is reopened finished nothing now.
	if _, err := session.Committed.On(ctx, func(_ *cordis.Context, ca session.CommittedArgs) error {
		if ca.Event.Type() != event.TurnEndType.Name() || ca.Session.Header().Origin != "" {
			return nil
		}
		end, err := event.TurnEndType.As(ca.Event)
		if err != nil || end.Reason.Kind == event.ReasonInterrupted {
			return nil
		}
		go att.TurnEnded(ca.Session.ID(), end.Turn)
		return nil
	}); err != nil {
		return err
	}
	return hub.Register(ctx, att.Source())
}, cordis.WithInject(human.Key.Name(), stream.Key.Name(), shell.Key.Name()))

// AnswererKey is the "ui" answerer ui.interaction registers, so question.reply
// can signal a late answer to its streams (Touch).
var AnswererKey = cordis.NewServiceKey[*Answerer]("ui.interaction.answerer")

// GrantsComponent is ui.interaction.grants: it registers GrantDef with the
// tree's transcript service (C79), so each grant/created and grant/ended is
// drawn in the transcript.
var GrantsComponent = cordis.Define(GrantsName, func(ctx *cordis.Context, _ cordis.None) error {
	svc, err := transcript.Key.Get(ctx)
	if err != nil {
		return err
	}
	return svc.Register(ctx, GrantDef())
}, cordis.WithInject(transcript.Key.Name()))
