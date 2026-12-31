package query

import (
	"context"
	"errors"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// searchCatchUps is how many times the catch-up bound of WithMaxCatchUp one
// Search folds, over all the sessions whose stored event index is further
// behind than that bound.
const searchCatchUps = 10

// Search is a full-text search (DH-D-VIEW-6) within what the caller may see:
// the store ranks only documents of sessions the caller sees, so a hidden or
// out-of-scope session never appears in a page, never moves its cursor and
// cannot be told from one that does not exist. q.Visible is the caller's rule
// and replaces any rule q carried. A store without a search index (the memory
// store) fails with search/unsupported.
// q.Filter.Surfaces is applied here, from each session's event index, which
// Search sets as q.Admit. An index too far behind its log for an Exact read (an
// imported session has no stored one) is folded for this search alone, within
// searchCatchUps; the matches of a session past that budget are left out and
// the page is Truncated. A session deleted or hidden meanwhile matches nothing.
func (s *Service) Search(ctx context.Context, q search.Query) (search.Page, error) {
	st, ok := s.st.(search.Searcher)
	if !ok {
		return search.Page{}, store.Errorf(search.CodeUnsupported, "this session store has no search index")
	}
	q.Visible = func(id string) (bool, error) {
		a, err := s.access(ctx, session.ID(id))
		return err == nil && s.sees(a), err
	}
	q.Admit = nil
	incomplete := false
	if len(q.Filter.Surfaces) > 0 {
		index := map[string]views.EventIndex{}
		budget := searchCatchUps * s.maxCatchUp
		q.Admit = func(id string, seq store.Seq) (bool, error) {
			x, ok := index[id]
			if !ok {
				var err error
				x, err = s.Index(ctx, session.ID(id))
				var behind *views.Error
				if errors.As(err, &behind) && behind.Code == views.CodeBehind {
					wide := *s
					wide.maxCatchUp = budget
					if x, err = wide.Index(ctx, session.ID(id)); err == nil {
						budget -= int(behind.HeadSeq - behind.AsOfSeq)
					}
				}
				switch {
				case errors.Is(err, views.ErrBehind):
					incomplete = true
				case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrDeleted):
				case err != nil:
					return false, err
				}
				// The zero index of a session left out admits none of its events.
				index[id] = x
			}
			e, ok := x.Entry(seq)
			return ok && slices.Contains(q.Filter.Surfaces, e.Class), nil
		}
	}
	p, err := st.Search(ctx, q)
	p.Truncated = p.Truncated || incomplete
	return p, err
}
