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
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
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
	return SessionSource(reg, a, grants, nil)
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
// answered late is redrawn answered.
func SessionSource(reg human.Registry, a *Answerer, grants GrantSource, feed QuestionFeed) stream.Source {
	return stream.Source{Topic: stream.EventInteraction, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" {
				return nil
			}
			d := &drawer{reg: reg, a: a, sub: sub, drawn: map[human.ID]*slot{}, shown: map[human.ID]QuestionState{}}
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
	// reads, what it folded and the offset it reads on from. shown is the state
	// each question was last drawn in.
	feed  QuestionFeed
	fold  *Questions
	next  event.Offset
	shown map[human.ID]QuestionState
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
	if r, ok := d.reg.(rooter); ok {
		if ref, ok := r.Root(ref); ok {
			return ref.Session
		}
	}
	return own
}

// baseline replaces the whole interaction region with what the session may
// show now: the settled items the answerer remembers (at most keepBaseline,
// the latest) and every pending item, each drawn once. Every attachment sends
// it, so a reconnected tab whose page kept its region loses a row drawn twice
// and the form of an item settled while it was away. Every item read is
// marked drawn, listed or not, so a later items appends none of them again.
func (d *drawer) baseline() {
	pending, settled := d.fresh()
	qs := d.questions(true)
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
	if len(settled) > keepBaseline {
		settled = settled[len(settled)-keepBaseline:]
	}
	rows := d.withQuestions(append(settled, pending...), qs)
	d.sub.Replace("#"+Container, func() (ui.SafeHTML, error) { return List(d.sub.Env(), rows) })
}

// questions is the session's questions as of now, folded on from where the
// drawer last read: stored reads a session that is not live (a baseline), else
// only a live one is read. nil without a feed or anything to read.
func (d *drawer) questions(stored bool) []QuestionItem {
	if d.feed == nil {
		return nil
	}
	ctx := d.sub.Context()
	rs, release, err := d.feed(ctx, d.sub.Session(), stored)
	if err != nil || rs == nil {
		return nil
	}
	if release != nil {
		defer release()
	}
	if d.fold == nil {
		d.fold = NewQuestions(d.sub.Session())
	}
	for n := rs.Len(); d.next < n; {
		evs, err := rs.Read(ctx, d.next, 256)
		if err != nil || len(evs) == 0 {
			break
		}
		for _, ev := range evs {
			d.fold.Apply(ev)
		}
		d.next += event.Offset(len(evs))
	}
	return d.fold.Items(time.Now(), pendingIn(d.reg))
}

// withQuestions lays the questions fold over a baseline's rows: a question the
// log has answered is drawn answered whatever the answerer remembers, and each
// question the registry no longer holds and rows lack (restored after a
// restart) is listed first, pending or answered (at most keepBaseline of
// those answered, the latest).
func (d *drawer) withQuestions(rows []Row, qs []QuestionItem) []Row {
	if qs == nil {
		return rows
	}
	byID := map[human.ID]QuestionItem{}
	for _, q := range qs {
		byID[human.ID(q.ID)] = q
	}
	for i, r := range rows {
		q, ok := byID[r.Item.ID]
		if !ok {
			continue
		}
		switch _, late := lateQuestion(r.Item, r.Why); {
		case q.State == QuestionAnswered:
			rows[i] = Row{Item: r.Item, Settled: true, Question: &q}
		case r.Settled && late:
			q.State = QuestionPending
			rows[i].Question = &q
		}
		d.shown[r.Item.ID] = rowState(rows[i])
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
// drew: a question answered (late) is redrawn answered, and one past its
// deadline the drawer never drew is appended pending (answered, when it is).
// An open one, or a pending one before its deadline, is the registry's to draw.
func (d *drawer) syncQuestions(qs []QuestionItem) {
	now := time.Now()
	for _, q := range qs {
		id, q := human.ID(q.ID), q
		s, drawn := d.drawn[id]
		switch {
		case !drawn && (q.State == QuestionAnswered ||
			(q.State == QuestionPending && !q.Deadline.IsZero() && !now.Before(q.Deadline))):
			s = &slot{settled: true}
			d.drawn[id] = s
		case drawn && q.State == QuestionAnswered && d.shown[id] != QuestionAnswered:
			s.settled = true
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
// and each drawn item that settled redrawn settled.
func (d *drawer) items() {
	pending, settled := d.fresh()
	for _, r := range pending {
		b, s := r.Item, &slot{}
		d.drawn[b.ID] = s
		d.mark(r)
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
		if q, ok := lateQuestion(r.Item, why); ok {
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
			if q, ok := lateQuestion(it, why); ok {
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
	d.syncQuestions(d.questions(false))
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

// Component is ui.interaction: it registers a fresh Answerer as the human
// registry's "ui" answerer and its Source with the stream hub, reading grants
// from the approval service and the live agents when they are loaded.
// Unloading it settles the items it holds unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := human.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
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
	return hub.Register(ctx, SessionSource(reg, a, func() (*approval.Grants, agent.Registry, bool) {
		svc, ok := approval.Key.Lookup(ctx)
		if !ok || svc == nil || svc.Grants() == nil {
			return nil, nil, false
		}
		agents, ok := agent.Agents.Lookup(ctx)
		return svc.Grants(), agents, ok && agents != nil
	}, feed))
}, cordis.WithInject(human.Key.Name(), stream.Key.Name()))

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
