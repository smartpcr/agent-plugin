package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// View is d's state of session id at its head, at Exact freshness: d's stored
// row, caught up from the log within the bound of WithMaxCatchUp, else
// view/behind. A session the caller may not see is session/not-found, as a
// missing one.
func View[S any](ctx context.Context, s *Service, id session.ID, d views.Definition[S]) (S, error) {
	var zero S
	sum, err := s.check(ctx, id)
	if err != nil {
		return zero, err
	}
	r, err := s.st.OpenRead(ctx, string(id))
	if err != nil {
		return zero, err
	}
	defer func() { _ = r.Close(ctx) }()
	c, err := readCut(ctx, r, sum.NextSeq)
	if err != nil {
		return zero, err
	}
	state, from := start(c, d)
	if n := int(c.head) - int(from); n > s.maxCatchUp {
		return zero, &views.Error{Code: views.CodeBehind, AsOfSeq: from, HeadSeq: c.head,
			Msg: fmt.Sprintf("session %s: the stored %s view reaches %d, the log %d; catching up is over the %d events allowed", id, d.Key, from, c.head, s.maxCatchUp)}
	}
	if err := c.load(ctx, r, from); err != nil {
		return zero, err
	}
	return finish(c, d, state, from), nil
}

// Index is the event index of session id: each event's surface class, what
// replaced it and what it cites.
func (s *Service) Index(ctx context.Context, id session.ID) (views.EventIndex, error) {
	return View(ctx, s, id, views.EventIndexView())
}

// EventRead is one event and its neighbours in log order.
type EventRead struct {
	Event         store.Record
	Before, After []store.Record
}

// Event reads the hot part of event seq of session id with up to before and
// after neighbours, each clamped to ReadWindowMax. A session the caller may
// not see, and a seq its log does not hold, are session/not-found.
func (s *Service) Event(ctx context.Context, id session.ID, seq event.Seq, before, after int) (EventRead, error) {
	sum, err := s.check(ctx, id)
	if err != nil {
		return EventRead{}, err
	}
	if seq >= sum.NextSeq {
		return EventRead{}, store.Errorf(store.CodeNotFound, "session %s has no event %d", id, seq)
	}
	before, after = min(max(before, 0), ReadWindowMax), min(max(after, 0), ReadWindowMax)
	from := seq - min(seq, event.Seq(before))
	r, err := s.st.OpenRead(ctx, string(id))
	if err != nil {
		return EventRead{}, err
	}
	defer func() { _ = r.Close(ctx) }()
	recs, err := r.Read(ctx, from, int(seq-from)+after+1, store.ReadOptions{})
	if err != nil {
		return EventRead{}, err
	}
	var out EventRead
	found := false
	for _, rec := range recs {
		switch {
		case rec.Seq < seq:
			out.Before = append(out.Before, rec)
		case rec.Seq > seq:
			out.After = append(out.After, rec)
		default:
			out.Event, found = rec, true
		}
	}
	if !found {
		return EventRead{}, store.Errorf(store.CodeNotFound, "session %s has no event %d", id, seq)
	}
	return out, nil
}

// Last is the newest event of type typ in session id's log; ok is false when
// there is none.
func (s *Service) Last(ctx context.Context, id session.ID, typ string) (seq event.Seq, ok bool, err error) {
	sum, err := s.check(ctx, id)
	if err != nil {
		return 0, false, err
	}
	r, err := s.st.OpenRead(ctx, string(id))
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = r.Close(ctx) }()
	for end := sum.NextSeq; end > 0; {
		from := end - min(end, MaxWindow)
		recs, err := r.Read(ctx, from, int(end-from), store.ReadOptions{})
		if err != nil {
			return 0, false, err
		}
		for i := len(recs) - 1; i >= 0; i-- {
			if recs[i].Type == typ {
				return recs[i].Seq, true, nil
			}
		}
		end = from
	}
	return 0, false, nil
}

// Descendant is one session forked, directly or not, from another.
type Descendant struct {
	ID session.ID
	// Parent is the session it was forked from and Through the last position
	// it inherited from it.
	Parent  session.ID
	Through event.Seq
}

// Descendants are the forks of session id and theirs that the caller may see,
// parents before their forks, at most LineageMaxNodes. A fork the caller may
// not see is left out with everything below it, as a deleted one is; truncated
// says a bound (this one or the candidate bound of Lineage) cut the walk.
func (s *Service) Descendants(ctx context.Context, id session.ID) (out []Descendant, truncated bool, err error) {
	if _, err := s.check(ctx, id); err != nil {
		return nil, false, err
	}
	forks := map[string][]store.Header{}
	q := store.Query{Order: store.OrderPrompt}
	for examined := 0; ; {
		if q.Limit = min(listPage, s.maxListed-examined); q.Limit == 0 {
			truncated = true
			break
		}
		p, err := s.st.List(ctx, q)
		if err != nil {
			return nil, false, err
		}
		examined += len(p.Summaries)
		for _, c := range p.Summaries {
			if src := c.Header.ForkSource; src != "" {
				forks[src] = append(forks[src], c.Header)
			}
		}
		if p.Next == "" || len(p.Summaries) == 0 {
			break
		}
		q.Cursor = p.Next
	}
	for next := []session.ID{id}; len(next) > 0; next = next[1:] {
		for _, h := range forks[string(next[0])] {
			child := session.ID(h.ID)
			switch _, err := s.check(ctx, child); {
			case errors.Is(err, store.ErrNotFound):
				continue
			case err != nil:
				return nil, false, err
			}
			if len(out) == LineageMaxNodes {
				return out, true, nil
			}
			out = append(out, Descendant{ID: child, Parent: next[0], Through: h.ForkThrough})
			next = append(next, child)
		}
	}
	return out, truncated, nil
}
